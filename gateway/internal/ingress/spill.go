package ingress

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
)

func memoryBacked(fs syscall.Statfs_t) bool {
	return runtime.GOOS == "linux" && (uint64(fs.Type) == 0x01021994 || uint64(fs.Type) == 0x858458f6)
}

func defaultSpoolRoot(tempDir, alternative string) string {
	var tempFS, alternativeFS syscall.Statfs_t
	if syscall.Statfs(tempDir, &tempFS) == nil && memoryBacked(tempFS) {
		root := filepath.Join(alternative, "cch-spool")
		if os.MkdirAll(root, 0700) == nil && syscall.Statfs(root, &alternativeFS) == nil && !memoryBacked(alternativeFS) {
			return root
		}
	}
	return filepath.Join(tempDir, "cch-spool")
}

var warnMemorySpool sync.Once

// Both processes spill on the same filesystem. Match the Node byte store's
// free-space ceiling at file creation, and reject memory-backed mounts.
func (s *Storage) capacity() (int64, error) {
	root := s.Directory
	if root == "" {
		root = os.TempDir()
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return 0, ErrStorage
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(root, &fs); err != nil {
		return 0, ErrStorage
	}
	if memoryBacked(fs) {
		warnMemorySpool.Do(func() {
			slog.Warn("Request spill requires a disk-backed directory. Set CCH_MEMORY_SPILL_DIR to a disk-backed directory.", "root", root)
		})
		return 0, ErrStorage
	}
	free := int64(fs.Bavail) * int64(fs.Bsize)
	return min(s.Spill, free/10), nil
}

func (s *Storage) reserve(n, capacity int64) bool {
	return reserveBytes(&s.used, n, capacity)
}

func reserveBytes(counter *atomic.Int64, n, capacity int64) bool {
	for {
		used := counter.Load()
		if n <= 0 || n > capacity-used {
			return false
		}
		if counter.CompareAndSwap(used, used+n) {
			return true
		}
	}
}

// A compatibility-path spool holds one duplex control request for the
// lifetime of its unlinked file. On worker exit the kernel closes both.
// Each request reports the required total size, each reply grants a new
// total or zero. Near capacity grant exactly what was requested.
func (s *Storage) ReserveSpill(w http.ResponseWriter, r *http.Request) {
	capacity, err := s.capacity()
	rc := http.NewResponseController(w)
	if err != nil || rc.EnableFullDuplex() != nil {
		http.Error(w, "spill unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	decode := json.NewDecoder(r.Body)
	encode := json.NewEncoder(w)
	var held int64
	defer func() { s.used.Add(-held) }()
	const step = 1 << 20
	for {
		var target int64
		if decode.Decode(&target) != nil || target <= held {
			return
		}
		grow := target - held
		if grow < step && s.reserve(step, capacity) {
			held += step
		} else if s.reserve(grow, capacity) {
			held = target
		} else {
			if encode.Encode(0) != nil || rc.Flush() != nil {
				return
			}
			// Keep the old allocation until the caller disposes the file.
			continue
		}
		if encode.Encode(held) != nil || rc.Flush() != nil {
			return
		}
	}
}
