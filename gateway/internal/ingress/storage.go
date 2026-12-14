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
	heapThreshold       = 128 << 10
	defaultUploadBudget = 128 << 20
	// Routing core offsets use signed 32-bit integers.
	maxDocument = math.MaxInt32
)

type Limits struct {
	Directory    string
	Compressed   int64
	Decoded      int64
	Spill        int64
	Prebuffer    int64
	UploadBuffer int64
}

func FromEnv() Limits {
	decoded := byteLimit("MAX_DECOMPRESSED_REQUEST_BYTES", 100<<20)
	directory := os.Getenv("CCH_MEMORY_SPILL_DIR")
	if directory == "" {
		directory = defaultSpoolRoot(os.TempDir(), "/var/tmp")
	}
	return Limits{
		Directory:    directory,
		Compressed:   byteLimit("MAX_COMPRESSED_REQUEST_BYTES", decoded),
		Decoded:      decoded,
		Spill:        byteLimit("CCH_MEMORY_SPILL_MAX_BYTES", 8<<30),
		UploadBuffer: min(defaultUploadBudget, byteLimit("CCH_MEMORY_BUDGET_BYTES", defaultUploadBudget)),
		Prebuffer:    byteLimit("STREAM_GATE_GLOBAL_PREBUFFER_BYTE_CAP", 256<<20),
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
	uploads  atomic.Int64
}

type Bytes struct {
	Raw        []byte
	storage    *Storage
	heapBytes  int64
	indexBytes int64
}

func (s *Storage) uploadBudget() int64 {
	if s.UploadBuffer == 0 {
		return defaultUploadBudget
	}
	return s.UploadBuffer
}

// ReserveIndex ties the scan budget to the last reference to this mapped body.
func (b *Bytes) ReserveIndex(size int64) bool {
	if b.storage == nil || b.indexBytes != 0 || !reserveBytes(&b.storage.uploads, size, b.storage.uploadBudget()) {
		return false
	}
	b.indexBytes = size
	return true
}

func (b *Bytes) Close() {
	if b.storage != nil {
		b.storage.uploads.Add(-b.indexBytes)
		if b.heapBytes > 0 {
			b.storage.uploads.Add(-b.heapBytes)
		} else {
			_ = syscall.Munmap(b.Raw)
			b.storage.used.Add(-int64(len(b.Raw)))
		}
		b.storage = nil
	}
	b.Raw = nil
}

var (
	ErrSize     = errors.New("request body exceeds configured size limit")
	ErrStorage  = errors.New("local request storage exhausted")
	ErrEncoding = errors.New("failed to decode request body")
)

// Reserve actual buffer capacity before reading, including the scratch used
// for disk writes. A slow upload holds only its current allocation. An inline
// body transfers the reservation to the Node upload until transport Close.
func (s *Storage) read(r io.Reader, limit, length int64) (*Bytes, error) {
	limited := &io.LimitedReader{R: r, N: min(limit, int64(maxDocument)) + 1}
	budget := s.uploadBudget()
	size := int64(4096)
	if length > heapThreshold {
		size = 32 << 10
	} else if length > 0 {
		size = length
	}
	if !reserveBytes(&s.uploads, size, budget) {
		return nil, ErrStorage
	}
	defer func() { s.uploads.Add(-size) }()
	buf := make([]byte, 0, size)

	if length <= heapThreshold {
		for {
			if len(buf) == cap(buf) {
				if len(buf) == heapThreshold || int64(len(buf)) == length {
					// Read once more to consume the real EOF or a decoder error.
					var next [1]byte
					n, err := limited.Read(next[:])
					if limited.N == 0 {
						return nil, ErrSize
					}
					if n != 0 {
						if err != nil && err != io.EOF {
							return nil, err
						}
						return s.spill(limited, buf, next[:])
					}
					if err == io.EOF {
						break
					}
					if err != nil {
						return nil, err
					}
					continue
				}
				larger := min(size*2, heapThreshold)
				if !reserveBytes(&s.uploads, larger, budget) {
					return nil, ErrStorage
				}
				grown := make([]byte, len(buf), larger)
				copy(grown, buf)
				s.uploads.Add(-size)
				size, buf = larger, grown
			}
			n, err := limited.Read(buf[len(buf):cap(buf)])
			buf = buf[:len(buf)+n]
			if limited.N == 0 {
				return nil, ErrSize
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
		}
		b := &Bytes{Raw: buf, storage: s, heapBytes: size}
		size = 0
		return b, nil
	}
	return s.spill(limited, buf, nil)
}

func (s *Storage) spill(limited *io.LimitedReader, buf, next []byte) (*Bytes, error) {
	dst, err := s.newSpill()
	if err != nil {
		return nil, err
	}
	defer dst.close()
	if len(buf) != 0 {
		if _, err := dst.Write(buf); err != nil {
			return nil, err
		}
		if _, err := dst.Write(next); err != nil {
			return nil, err
		}
	}
	if _, err := io.CopyBuffer(dst, limited, buf[:cap(buf)]); err != nil {
		return nil, err
	}
	if limited.N == 0 {
		return nil, ErrSize
	}
	if dst.reserved == 0 {
		return &Bytes{}, nil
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
		b, err := s.read(r.Body, maxDocument, r.ContentLength)
		if err != nil {
			return nil, 0, err
		}
		return b, int64(len(b.Raw)), nil
	}
	compressedLimit := min(s.Compressed, int64(math.MaxInt64-1))
	if r.ContentLength > compressedLimit {
		return nil, 0, ErrSize
	}
	// Charge history windows and scratch before even a header read can block.
	// The decoded length is an output cap. A larger configured cap must
	// not consume the entire pool before we can read a small zstd frame.
	const zstdScratch = 4 << 20
	zstdBudget := s.uploadBudget() - zstdScratch - 2*heapThreshold
	var workspace int64
	switch encoding {
	case "gzip", "x-gzip", "deflate":
		workspace = 256 << 10
	case "br":
		// Up to 16 MiB of history plus the old ring during resize and tables.
		workspace = 32 << 20
	case "zstd":
		if zstdBudget < zstd.MinWindowSize {
			return nil, 0, ErrStorage
		}
		workspace = zstdScratch
	default:
		return nil, 0, fmt.Errorf("%w: unsupported content encoding", ErrEncoding)
	}
	if !reserveBytes(&s.uploads, workspace, s.uploadBudget()) {
		return nil, 0, ErrStorage
	}
	defer s.uploads.Add(-workspace)
	src := &io.LimitedReader{R: r.Body, N: compressedLimit + 1}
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
		// Inspect all frame headers before building one streaming decoder.
		// Keep the compressed representation under the normal spool quota.
		compressed, err := s.read(src, compressedLimit, r.ContentLength)
		if err != nil {
			return nil, 0, err
		}
		defer compressed.Close()
		window, peak, err := zstdHistory(compressed.Raw)
		if err != nil {
			return nil, 0, err
		}
		if window > uint64(max(s.Decoded, 8<<20)) {
			return nil, 0, ErrSize
		}
		if peak > uint64(zstdBudget) || !reserveBytes(&s.uploads, int64(peak), s.uploadBudget()) {
			return nil, 0, ErrStorage
		}
		defer s.uploads.Add(-int64(peak))
		z, err := zstd.NewReader(bytes.NewReader(compressed.Raw), zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxMemory(window))
		if err != nil {
			return nil, 0, decodeError(err, src)
		}
		defer z.Close()
		reader = z
	case "deflate":
		// Deflate can be zlib-wrapped or bare. Keep the compressed source
		// rewindable for the latter, including chunked uploads.
		compressed, err := s.read(src, compressedLimit, r.ContentLength)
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
	}
	data, err := s.read(reader, s.Decoded, -1)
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
	return data, compressedLimit + 1 - src.N, nil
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

// zstdHistory skips block payloads without decompressing them. A decoder
// retains its largest history window across concatenated frames.
func zstdHistory(raw []byte) (window, peak uint64, err error) {
	window, peak = 0, zstd.MinWindowSize
	for len(raw) > 0 {
		var h zstd.Header
		if h.Decode(raw) != nil {
			return 0, 0, ErrEncoding
		}
		raw = raw[h.HeaderSize:]
		if h.Skippable {
			if uint64(h.SkippableSize) > uint64(len(raw)) {
				return 0, 0, ErrEncoding
			}
			raw = raw[h.SkippableSize:]
			continue
		}
		next := h.WindowSize
		if h.SingleSegment {
			next = h.FrameContentSize
		}
		next = max(next, zstd.MinWindowSize)
		if next > math.MaxInt32 {
			return 0, 0, ErrSize
		}
		// ensureBlockRing allocates the new history before releasing the old one.
		if next > window {
			peak = max(peak, window+next)
			window = next
		}
		for {
			if len(raw) < 3 {
				return 0, 0, ErrEncoding
			}
			block := int(raw[0]) | int(raw[1])<<8 | int(raw[2])<<16
			raw = raw[3:]
			size := block >> 3
			switch (block >> 1) & 3 {
			case 1:
				size = 1 // RLE stores one byte.
			case 3:
				return 0, 0, ErrEncoding
			}
			if size > len(raw) {
				return 0, 0, ErrEncoding
			}
			raw = raw[size:]
			if block&1 != 0 {
				break
			}
		}
		if h.HasCheckSum {
			if len(raw) < 4 {
				return 0, 0, ErrEncoding
			}
			raw = raw[4:]
		}
	}
	return max(window, zstd.MinWindowSize), peak, nil
}
