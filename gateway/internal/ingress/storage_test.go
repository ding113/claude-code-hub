package ingress

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func compressed(t *testing.T, encoding string, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	var enc io.WriteCloser
	switch encoding {
	case "gzip", "x-gzip":
		enc = gzip.NewWriter(&out)
	case "br":
		enc = brotli.NewWriterLevel(&out, 1)
	case "deflate":
		enc = zlib.NewWriter(&out)
	case "raw":
		enc, _ = flate.NewWriter(&out, 1)
	case "zstd":
		enc, _ = zstd.NewWriter(&out, zstd.WithEncoderConcurrency(1))
	}
	if _, err := enc.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestSpill(t *testing.T) {
	dir := t.TempDir()
	s := Storage{Limits: Limits{Directory: dir, Spill: heapThreshold * 2}}
	for _, size := range []int{0, 1, heapThreshold, heapThreshold + 1, heapThreshold * 2, heapThreshold*2 + 1} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("a", size)))
		b, n, err := s.Load(req)
		if size > int(s.Spill) {
			if !errors.Is(err, ErrStorage) || s.used.Load() != 0 {
				t.Fatalf("spill budget: %v used=%d", err, s.used.Load())
			}
			continue
		}
		if err != nil || n != int64(size) || len(b.Raw) != size {
			t.Fatalf("size=%d n=%d err=%v", size, n, err)
		}
		if (s.used.Load() != 0) != (size > heapThreshold) {
			t.Fatal("wrong tier")
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) > 0 {
			t.Fatal("spill file visible", err)
		}
		b.Close()
		b.Close()
		if s.used.Load() != 0 || s.uploads.Load() != 0 {
			t.Fatal("unreleased reservation")
		}
	}
}

func TestCompressedLimits(t *testing.T) {
	raw := bytes.Repeat([]byte("abcde"), 30000)
	for _, encoding := range []string{"gzip", "x-gzip", "deflate", "raw", "br", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			packed := compressed(t, encoding, raw)
			if encoding == "raw" {
				encoding = "deflate"
			}
			s := Storage{Limits: Limits{Directory: t.TempDir(), Compressed: int64(len(packed)), Decoded: int64(len(raw)), Spill: int64(len(raw)) * 2}}
			request := func(chunked bool) (*Bytes, int64, error) {
				req := httptest.NewRequest("POST", "/", bytes.NewReader(packed))
				req.Header.Set("Content-Encoding", "identity, "+encoding)
				if chunked {
					req.ContentLength = -1
				}
				return s.Load(req)
			}
			b, n, err := request(false)
			if err != nil || n != int64(len(packed)) || !bytes.Equal(b.Raw, raw) {
				t.Fatal(err, n)
			}
			b.Close()
			s.Decoded--
			if _, _, err = request(false); !errors.Is(err, ErrSize) {
				t.Fatal("decoded overflow", err)
			}
			s.Decoded++
			s.Compressed--
			for _, chunked := range []bool{true, false} {
				if _, _, err = request(chunked); !errors.Is(err, ErrSize) {
					t.Fatal("wire overflow", err)
				}
			}
			if s.used.Load() != 0 {
				t.Fatal("leaked spill")
			}
		})
	}
}

func TestEnvironmentAndErrors(t *testing.T) {
	t.Setenv("MAX_COMPRESSED_REQUEST_BYTES", "500000")
	t.Setenv("MAX_DECOMPRESSED_REQUEST_BYTES", "450000")
	t.Setenv("CCH_MEMORY_SPILL_MAX_BYTES", "0")
	t.Setenv("CCH_MEMORY_SPILL_DIR", filepath.Join(t.TempDir(), "file"))
	s := Storage{Limits: FromEnv()}
	if s.Decoded != 450000 || s.Compressed != 500000 || s.Spill != 8<<30 {
		t.Fatal(s.Limits)
	}
	if err := os.WriteFile(s.Directory, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, encoding := range []string{"gzip", "gzip, br", "unknown", "deflate", "br", "zstd", ""} {
		raw := []byte{0xff, 0xff, 0xff}
		want := ErrEncoding
		if encoding == "" {
			raw = make([]byte, heapThreshold+50)
			want = ErrStorage
		}
		req := httptest.NewRequest("POST", "/", bytes.NewReader(raw))
		req.Header.Set("Content-Encoding", encoding)
		if _, _, err := s.Load(req); !errors.Is(err, want) {
			t.Errorf("encoding=%q err=%v", encoding, err)
		}
	}
	if _, err := s.read(errReader{}, 500, -1); err == nil {
		t.Fatal("read failure ignored")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestConcurrentReservations(t *testing.T) {
	data := bytes.Repeat([]byte("x"), heapThreshold+1)
	s := Storage{Limits: Limits{Directory: t.TempDir(), Spill: 4 * int64(len(data))}}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			b, err := s.read(bytes.NewReader(data), int64(len(data)), -1)
			if errors.Is(err, ErrStorage) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			defer b.Close()
			if !bytes.Equal(b.Raw, data) {
				t.Error("mapping changed")
			}
		})
	}
	wg.Wait()
	if s.used.Load() != 0 {
		t.Fatalf("%d reserved", s.used.Load())
	}
}

func TestUploadMemoryBudget(t *testing.T) {
	s := Storage{Limits: Limits{Directory: t.TempDir(), UploadBuffer: heapThreshold, Spill: 4 * heapThreshold}}
	data := bytes.Repeat([]byte("a"), heapThreshold)
	held, err := s.read(bytes.NewReader(data), maxDocument, heapThreshold)
	if err != nil || s.uploads.Load() != heapThreshold {
		t.Fatal(err, s.uploads.Load())
	}
	unread := bytes.NewReader(data)
	if _, err := s.read(unread, maxDocument, -1); !errors.Is(err, ErrStorage) || unread.Len() != len(data) {
		t.Fatalf("read without capacity: %v, left %d", err, unread.Len())
	}
	held.Close()
	held.Close()
	if s.uploads.Load() != 0 {
		t.Fatal("inline reservation retained")
	}
	if _, err := s.read(bytes.NewReader(data), maxDocument, -1); !errors.Is(err, ErrStorage) || s.uploads.Load() != 0 {
		t.Fatalf("growth: %v, held=%d", err, s.uploads.Load())
	}
	s.UploadBuffer = 2 * heapThreshold
	for _, length := range []int64{-1, heapThreshold + 1} {
		spilled, err := s.read(bytes.NewReader(append(data, 'b')), maxDocument, length)
		if err != nil {
			t.Fatal(err)
		}
		if s.uploads.Load() != 0 || len(spilled.Raw) != heapThreshold+1 || spilled.Raw[heapThreshold] != 'b' {
			t.Fatalf("spill retained upload memory or lost data: %d", s.uploads.Load())
		}
		spilled.Close()
	}
	for _, r := range []io.Reader{errReader{}, bytes.NewReader(data)} {
		if _, err := s.read(r, 1024, -1); err == nil || s.uploads.Load() != 0 {
			t.Fatalf("failed upload: %v, held=%d", err, s.uploads.Load())
		}
	}
}

func TestCompressedLimitDoesNotOverflow(t *testing.T) {
	raw := []byte("{}")
	data := compressed(t, "gzip", raw)
	s := Storage{Limits: Limits{Compressed: math.MaxInt64, Decoded: 64}}
	r := httptest.NewRequest("POST", "/", bytes.NewReader(data))
	r.Header.Set("Content-Encoding", "gzip")
	body, n, err := s.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if n != int64(len(data)) || !bytes.Equal(body.Raw, raw) {
		t.Fatal(n)
	}
}

func TestDecoderReservationBeforeRead(t *testing.T) {
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd"} {
		s := Storage{Limits: Limits{Compressed: 1 << 20, Decoded: 1 << 20, UploadBuffer: heapThreshold}}
		src := strings.NewReader("invalid")
		r := httptest.NewRequest("POST", "/", src)
		r.Header.Set("Content-Encoding", encoding)
		if _, _, err := s.Load(r); err != ErrStorage || src.Len() != 7 || s.uploads.Load() != 0 {
			t.Fatal(encoding, err)
		}
		s.UploadBuffer = defaultUploadBudget
		if _, _, err := s.Load(r); err == nil || s.uploads.Load() != 0 {
			t.Fatal(encoding, err)
		}
	}
}

func TestZstdOutputLimitAboveUploadBudget(t *testing.T) {
	s := Storage{Limits: Limits{Compressed: 1 << 20, Decoded: 256 << 20, UploadBuffer: 128 << 20}}
	s.uploads.Store(100 << 20) // An unrelated upload must not block a small frame.
	packed := compressed(t, "zstd", []byte("small"))
	req := httptest.NewRequest("POST", "/", bytes.NewReader(packed))
	req.Header.Set("Content-Encoding", "zstd")
	b, _, err := s.Load(req)
	if err != nil {
		t.Fatal(err)
	}
	if string(b.Raw) != "small" {
		t.Error("incorrect zstd output")
	}
	b.Close()
	if s.uploads.Load() != 100<<20 {
		t.Error("leaked workspace")
	}
}

func TestConcatenatedZstdWindows(t *testing.T) {
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 0, 9, 0, 0, '{'}
	data := append([]byte(nil), frame...)
	frame[5], frame[9] = 0x70, '}'
	data = append(data, frame...)
	s := Storage{Limits: Limits{Compressed: 100, Decoded: 100 << 20}}
	load := func() error {
		r := httptest.NewRequest("POST", "/", bytes.NewReader(data))
		r.Header.Set("Content-Encoding", "zstd")
		b, _, err := s.Load(r)
		if b != nil {
			defer b.Close()
			if string(b.Raw) != "{}" {
				t.Fatal("wrong response")
			}
		}
		return err
	}
	if err := load(); err != nil {
		t.Fatal(err)
	}
	s.UploadBuffer = 32 << 20
	data[5], data[15] = 0x70, 0x74 // Growing from 16 to 24 MiB needs both rings.
	if err := load(); err != ErrStorage {
		t.Fatal(err)
	}
	data[5], data[15] = 0x74, 0x70
	if err := load(); err != nil {
		t.Fatal(err)
	}
	s.UploadBuffer = 16 << 20
	if err := load(); err != ErrStorage {
		t.Fatal(err)
	}
}
