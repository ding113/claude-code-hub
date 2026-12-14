package ingress

import (
	"bytes"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestPrefixPreservesChunksAcrossSpill(t *testing.T) {
	t.Setenv("STREAM_GATE_GLOBAL_PREBUFFER_BYTE_CAP", "")
	if FromEnv().Prebuffer != 256<<20 {
		t.Fatal("unexpected default prefix budget")
	}
	t.Setenv("STREAM_GATE_GLOBAL_PREBUFFER_BYTE_CAP", "131072")
	s := &Storage{Limits: FromEnv()}
	s.Spill = 1 << 20
	s.Directory = t.TempDir()
	if s.Prebuffer != 128<<10 {
		t.Fatal(s.Prebuffer)
	}
	prefix := s.NewPrefix()
	defer prefix.Close()
	var want [][]byte
	for i := range 100 {
		input := bytes.Repeat([]byte{byte(i)}, 4096-i)
		immutable, err := prefix.Append(input)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, bytes.Clone(input))
		clear(input)
		if !bytes.Equal(immutable, want[i]) {
			t.Fatalf("gate read %d mutated", i)
		}
	}
	if s.buffered.Load() <= 0 || s.buffered.Load() > s.Prebuffer || s.used.Load() == 0 {
		t.Fatal("wrong allocation", s.buffered.Load(), s.used.Load())
	}
	if files, err := os.ReadDir(s.Directory); err != nil || len(files) > 0 {
		t.Fatalf("visible files: %v, %v", files, err)
	}
	err := prefix.Replay(make([]byte, 4096), func(chunk []byte) error {
		if len(want) == 0 || !bytes.Equal(chunk, want[0]) {
			t.Fatal("changed frame boundary or data")
		}
		want = want[1:]
		return nil
	})
	if err != nil || len(want) != 0 || s.buffered.Load() != 0 || s.used.Load() != 0 {
		t.Fatal("replay", err, len(want), s.buffered.Load(), s.used.Load())
	}
}

func TestPrefixesShareMemoryAndRequestSpool(t *testing.T) {
	const requestBytes = 2 * heapThreshold
	s := &Storage{Limits: Limits{Directory: t.TempDir(), Spill: requestBytes, Prebuffer: 128 << 10}}
	input := make([]byte, 4096)
	const streams = 64
	prefixes := make([]*Prefix, streams)
	var wg sync.WaitGroup
	for i := range prefixes {
		wg.Go(func() {
			prefixes[i] = s.NewPrefix()
			if _, err := prefixes[i].Append(input); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	memory, disk := s.buffered.Load(), s.used.Load()
	if memory > s.Prebuffer || disk > s.Spill || memory+disk < streams*int64(len(input)) || disk == 0 {
		t.Fatal(memory, disk)
	}
	request := func() *Bytes {
		body, _, err := s.Load(httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("x", requestBytes))))
		if err != nil && !errors.Is(err, ErrStorage) {
			t.Fatal(err)
		}
		return body
	}
	if request() != nil {
		t.Fatal("pending streams did not count against shared disk budget")
	}
	for _, prefix := range prefixes {
		wg.Go(func() {
			prefix.Close()
			prefix.Close()
		})
	}
	wg.Wait()
	if s.buffered.Load() != 0 || s.used.Load() != 0 {
		t.Fatal("unreleased prefix", s.buffered.Load(), s.used.Load())
	}
	body := request()
	if body == nil {
		t.Fatal("request could not reclaim space")
	}
	defer body.Close()
	p := s.NewPrefix()
	defer p.Close()
	if _, err := p.Append(input); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Append(make([]byte, s.Prebuffer)); !errors.Is(err, ErrStorage) {
		t.Fatalf("expected local capacity error, got %v", err)
	}
}

func TestPrefixReleaseOnError(t *testing.T) {
	for _, memory := range []int64{0, 1000} {
		s := &Storage{Limits: Limits{Directory: t.TempDir(), Spill: 100, Prebuffer: memory}}
		p := s.NewPrefix()
		if _, err := p.Append([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		if err := p.Replay(make([]byte, 16), func([]byte) error { return io.ErrClosedPipe }); err != io.ErrClosedPipe {
			t.Fatalf("failed write: %v", err)
		}
		if s.used.Load() != 0 || s.buffered.Load() != 0 {
			t.Fatal("reservation held after failed replay")
		}
	}
}
