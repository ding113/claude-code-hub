// Package ingress owns immutable request bytes and pending stream prefixes.
package ingress

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

const (
	heapThreshold = 128 << 10
	// Routing core offsets use signed 32-bit integers.
	maxDocument = math.MaxInt32
)

type Limits struct {
	Directory  string
	Compressed int64
	Decoded    int64
	Spill      int64
	Prebuffer  int64
}

func FromEnv() Limits {
	decoded := byteLimit("MAX_DECOMPRESSED_REQUEST_BYTES", 100<<20)
	directory := os.Getenv("CCH_MEMORY_SPILL_DIR")
	if directory == "" {
		directory = defaultSpoolRoot(os.TempDir(), "/var/tmp")
	}
	return Limits{
		Directory:  directory,
		Compressed: byteLimit("MAX_COMPRESSED_REQUEST_BYTES", decoded),
		Decoded:    decoded,
		Spill:      byteLimit("CCH_MEMORY_SPILL_MAX_BYTES", 8<<30),
		Prebuffer:  byteLimit("STREAM_GATE_GLOBAL_PREBUFFER_BYTE_CAP", 256<<20),
	}
}

func byteLimit(name string, fallback int64) int64 {
	n, err := strconv.ParseInt(os.Getenv(name), 10, 64)
	if err != nil || n < 1 {
		return fallback
	}
	return n
}

type Storage struct {
	Limits
	used     atomic.Int64
	buffered atomic.Int64
}

type Bytes struct {
	Raw     []byte
	storage *Storage
}

func (b *Bytes) Close() {
	if b.storage != nil {
		_ = syscall.Munmap(b.Raw)
		b.storage.used.Add(-int64(len(b.Raw)))
		b.storage = nil
	}
	b.Raw = nil
}

var (
	ErrSize     = errors.New("request body exceeds configured size limit")
	ErrStorage  = errors.New("local request storage exhausted")
	ErrEncoding = errors.New("failed to decode request body")
)

// Read small messages in memory. Spill directly from the connection (or
// streaming decoder) to an unlinked file. The mapping never needs a second
// private copy, even for concurrent retries. A crash closes the last fd.
func (s *Storage) read(r io.Reader, limit int64) (*Bytes, error) {
	limited := &io.LimitedReader{R: r, N: min(limit, int64(maxDocument)) + 1}
	var prefix bytes.Buffer
	_, err := io.CopyN(&prefix, limited, heapThreshold+1)
	if limited.N == 0 {
		return nil, ErrSize
	}
	if errors.Is(err, io.EOF) {
		return &Bytes{Raw: prefix.Bytes()}, nil
	}
	if err != nil {
		return nil, err
	}
	dst, err := s.newSpill()
	if err != nil {
		return nil, err
	}
	defer dst.close()
	if _, err := io.Copy(dst, io.MultiReader(&prefix, limited)); err != nil {
		return nil, err
	}
	if limited.N == 0 {
		return nil, ErrSize
	}
	raw, err := syscall.Mmap(int(dst.file.Fd()), 0, int(dst.reserved), syscall.PROT_READ, syscall.MAP_PRIVATE)
	if err != nil {
		return nil, ErrStorage
	}
	dst.reserved = 0 // ownership transferred to Bytes
	return &Bytes{Raw: raw, storage: s}, nil
}

type spillWriter struct {
	file     *os.File
	storage  *Storage
	reserved int64
	capacity int64
}

func (s *Storage) newSpill() (*spillWriter, error) {
	capacity, err := s.capacity()
	if err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(s.Directory, "cch-body-*")
	if err != nil {
		return nil, ErrStorage
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		return nil, ErrStorage
	}
	return &spillWriter{file: file, storage: s, capacity: capacity}, nil
}

func (w *spillWriter) close() {
	_ = w.file.Close()
	w.storage.used.Add(-w.reserved)
}

func (w *spillWriter) Write(p []byte) (int, error) {
	n := int64(len(p))
	if !w.storage.reserve(n, w.capacity) {
		return 0, ErrStorage
	}
	w.reserved += n
	written, err := w.file.Write(p)
	if err != nil {
		return written, ErrStorage
	}
	return written, nil
}

// Load returns the wire byte count separately for truncation diagnostics.
// v0.9.8's decompression cap applies only to compressed inputs.
func (s *Storage) Load(r *http.Request) (*Bytes, int64, error) {
	var encoding string
	for part := range strings.SplitSeq(strings.ToLower(strings.Join(r.Header.Values("Content-Encoding"), ",")), ",") {
		name := strings.TrimSpace(part)
		if name == "" || name == "identity" {
			continue
		}
		if encoding != "" {
			return nil, 0, ErrEncoding
		}
		encoding = name
	}
	if encoding == "" {
		b, err := s.read(r.Body, maxDocument)
		if err != nil {
			return nil, 0, err
		}
		return b, int64(len(b.Raw)), nil
	}
	if r.ContentLength > s.Compressed {
		return nil, 0, ErrSize
	}
	src := &io.LimitedReader{R: r.Body, N: s.Compressed + 1}
	var reader io.Reader
	switch encoding {
	case "gzip", "x-gzip":
		gz, err := gzip.NewReader(src)
		if err != nil {
			return nil, 0, decodeError(err, src)
		}
		defer gz.Close()
		reader = gz
	case "br":
		reader = brotli.NewReader(src)
	case "zstd":
		// Standard zstd writers may declare an 8 MiB window even for a tiny
		// decoded body. Enforce the configured output limit in read.
		z, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxMemory(uint64(max(s.Decoded, 8<<20))))
		if err != nil {
			return nil, 0, decodeError(err, src)
		}
		defer z.Close()
		reader = z
	case "deflate":
		// Deflate can be zlib-wrapped or bare. Keep the compressed source
		// rewindable for the latter, including chunked uploads.
		compressed, err := s.read(src, s.Compressed)
		if err != nil {
			return nil, 0, err
		}
		defer compressed.Close()
		z, err := zlib.NewReader(bytes.NewReader(compressed.Raw))
		if err != nil {
			z = flate.NewReader(bytes.NewReader(compressed.Raw))
		}
		defer z.Close()
		reader = z
	default:
		return nil, 0, fmt.Errorf("%w: unsupported content encoding", ErrEncoding)
	}
	data, err := s.read(reader, s.Decoded)
	if err == nil {
		// A decoder can stop at a member boundary with unread trailing input.
		_, err = io.Copy(io.Discard, src)
	}
	if err != nil || src.N == 0 {
		if data != nil {
			data.Close()
		}
		return nil, 0, decodeError(err, src)
	}
	return data, s.Compressed + 1 - src.N, nil
}

func decodeError(err error, src *io.LimitedReader) error {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return os.ErrDeadlineExceeded
	}
	if src.N == 0 || errors.Is(err, ErrSize) {
		return ErrSize
	}
	if errors.Is(err, ErrStorage) {
		return ErrStorage
	}
	return ErrEncoding
}
