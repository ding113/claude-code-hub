package ingress

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestWorkersShareSpillBudget(t *testing.T) {
	const part = 1 << 20
	s := Storage{Limits: Limits{Spill: 2 * part, Directory: t.TempDir()}}
	file, _, err := s.Load(httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("a", part))))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	server := httptest.NewServer(http.HandlerFunc(s.ReserveSpill))
	defer server.Close()
	reader, writer := io.Pipe()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", server.URL, reader)
	go func() { _, _ = fmt.Fprintln(writer, part) }()
	reply, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Body.Close()
	defer writer.Close()
	stream := bufio.NewReader(reply.Body)
	for i, want := range []int{part, 0, 2 * part} {
		if i > 0 {
			if _, err := fmt.Fprintln(writer, part+1); err != nil {
				t.Fatal(err)
			}
		}
		var got int
		if _, err := fmt.Fscanln(stream, &got); err != nil || got != want {
			t.Fatalf("grant %d: got %d, want %d err=%v", i, got, want, err)
		}
		if i == 1 {
			file.Close()
		}
	}
	if _, err := s.read(strings.NewReader(strings.Repeat("x", part)), maxDocument, -1); err != ErrStorage {
		t.Fatalf("overcommitted: %v", err)
	}
	// Worker exit. An incomplete request must not leak its reservation.
	_ = writer.CloseWithError(io.ErrUnexpectedEOF)
	for start := time.Now(); s.used.Load() != 0; {
		if time.Since(start) > time.Second {
			t.Fatalf("leaked %d bytes", s.used.Load())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAtomicSpillLimit(t *testing.T) {
	var s Storage
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if s.reserve(100, 999) {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 9 || s.used.Load() != 900 {
		t.Fatal(accepted.Load(), s.used.Load())
	}
}

func TestSmallRemainingQuota(t *testing.T) {
	s := Storage{Limits: Limits{Spill: 100, Directory: t.TempDir()}}
	server := httptest.NewServer(http.HandlerFunc(s.ReserveSpill))
	defer server.Close()
	res, err := server.Client().Post(server.URL, "application/x-ndjson", strings.NewReader("60\n100\n101\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	grant, err := io.ReadAll(res.Body)
	if err != nil || string(grant) != "60\n100\n0\n" || s.used.Load() != 0 {
		t.Fatalf("%s %v", grant, err)
	}
}

func TestMemoryBackedTempDir(t *testing.T) {
	temp, err := os.MkdirTemp("/dev/shm", "cch-spool-")
	if err != nil {
		t.Skip("requires a mounted /dev/shm")
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	dir := t.TempDir()
	if root := defaultSpoolRoot(temp, dir); root != filepath.Join(dir, "cch-spool") && root != filepath.Join(temp, "cch-spool") {
		t.Fatal(root)
	}
	t.Setenv("CCH_MEMORY_SPILL_DIR", temp)
	t.Setenv("CCH_MEMORY_SPILL_MAX_BYTES", "262144")
	s := Storage{Limits: FromEnv()}
	if s.Directory != temp {
		t.Fatal("explicit root changed")
	}
	body := strings.Repeat("b", heapThreshold+1)
	req := func() *http.Request { return httptest.NewRequest("POST", "/", strings.NewReader(body)) }
	b, _, err := s.Load(req())
	if err != nil {
		t.Fatal(err)
	}
	if string(b.Raw) != body {
		t.Error("missing request")
	}
	if _, _, err := s.Load(req()); err != ErrStorage {
		t.Errorf("wanted shared cap, got %v", err)
	}
	b.Close()
	if s.used.Load() != 0 {
		t.Error("reservation leaked")
	}
}

func TestUncreatedDefaultSpoolRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-created-yet", "cch-spool")
	s := Storage{Limits: Limits{Directory: root, Spill: 1 << 20}}
	b, _, err := s.Load(httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("x", heapThreshold+1))))
	if err != nil {
		t.Fatal(err)
	}
	if b.storage != &s || s.used.Load() == 0 {
		t.Fatal("unaccounted mapped file")
	}
	b.Close()
	if s.used.Load() != 0 {
		t.Fatal("spool budget leaked")
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatalf("temporary files remain: %v %v", files, err)
	}
}

func TestDefaultSpoolRootForTmpfs(t *testing.T) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs("/dev/shm", &fs); err != nil || !memoryBacked(fs) {
		t.Skip("requires Linux tmpfs /dev/shm")
	}
	alternative := t.TempDir()
	root := defaultSpoolRoot("/dev/shm", alternative)
	if err := syscall.Statfs(alternative, &fs); err != nil {
		t.Fatal(err)
	}
	if memoryBacked(fs) {
		if root != filepath.Join("/dev/shm", "cch-spool") {
			t.Fatal("unexpected fallback to another tmpfs", root)
		}
		return
	}
	want := filepath.Join(alternative, "cch-spool")
	if root != want {
		t.Fatal(root, want)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		t.Fatalf("%v %v", info, err)
	}
}
