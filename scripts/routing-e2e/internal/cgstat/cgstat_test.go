package cgstat

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadAndSummarize(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "memory.current", "104857600\n")
	writeFile(t, dir, "memory.stat", "anon 52428800\nfile 1048576\nbogus\n")
	writeFile(t, dir, "cpu.stat", "usage_usec 1000000\nuser_usec 1\n")
	writeFile(t, dir, "pids.current", "42\n")
	writeFile(t, dir, "memory.peak", "209715200\n")
	writeFile(t, dir, "memory.events", "low 0\noom_kill 1\n")
	writeFile(t, dir, "memory.max", "max\n")

	first := Read(dir)
	if first.MemoryBytes != 100<<20 || first.AnonBytes != 50<<20 || first.FileBytes != 1<<20 || first.PIDs != 42 {
		t.Fatalf("first sample %+v", first)
	}
	second := first
	writeFile(t, dir, "memory.events", "oom_kill 2\n")
	second.Time = first.Time.Add(2 * time.Second)
	second.CPUUsageUsec = first.CPUUsageUsec + 4_000_000
	second.MemoryBytes = 150 << 20

	s := Summarize(dir, []Sample{first, second})
	if s.PeakMemoryMiB != 150 || s.EndMemoryMiB != 150 || s.CgroupPeakMiB != 200 {
		t.Errorf("memory summary %+v", s)
	}
	if s.AvgCPUCores != 2 || s.PeakCPUCores != 2 || s.OOMKillEvents != 1 || s.MemoryMaxBytes != -1 || s.PeakPIDs != 42 {
		t.Errorf("cpu/oom summary %+v", s)
	}
	if got := Summarize(dir, []Sample{{OOMKills: 4}, {OOMKills: 6}, {OOMKills: -1}, {OOMKills: 1}}).OOMKillEvents; got != 4 {
		t.Fatal(got)
	}
	if empty := Summarize(dir, nil); empty.Samples != 0 {
		t.Errorf("empty summary %+v", empty)
	}
	if missing := Read(filepath.Join(dir, "absent")); missing.MemoryBytes != 0 {
		t.Errorf("missing dir sample %+v", missing)
	}
	// Per-process RSS by command name from a fake /proc.
	proc := t.TempDir()
	procRoot = proc
	t.Cleanup(func() { procRoot = "/proc" })
	for pid, spec := range map[string][2]string{"10": {"node", "4096"}, "11": {"node", "1024"}, "12": {"cch-gateway", "2048"}} {
		_ = os.MkdirAll(filepath.Join(proc, pid), 0o755)
		writeFile(t, filepath.Join(proc, pid), "comm", spec[0]+"\n")
		writeFile(t, filepath.Join(proc, pid), "status", "Name:\t"+spec[0]+"\nVmRSS:\t   "+spec[1]+" kB\n")
	}
	writeFile(t, dir, "cgroup.procs", "10\n11\n12\n99\n")
	sample := Read(dir)
	if sample.RSSByComm["node"] != 5120*1024 || sample.RSSByComm["cch-gateway"] != 2048*1024 {
		t.Errorf("rss by comm %v", sample.RSSByComm)
	}
	sum := Summarize(dir, []Sample{sample})
	if sum.PeakRSSMiBByComm["node"] != 5 || sum.PeakRSSMiBByComm["cch-gateway"] != 2 {
		t.Errorf("peak rss by comm %v", sum.PeakRSSMiBByComm)
	}
	writeFile(t, dir, "cgroup.procs", "99\n")
	if Read(dir).RSSByComm != nil {
		t.Errorf("expected nil rss map when no process readable")
	}

	writeFile(t, filepath.Join(proc, "10"), "cgroup", "0::/custom/docker-abc.scope\n")
	if dir, err := Dir("10"); err != nil || dir != "/sys/fs/cgroup/custom/docker-abc.scope" {
		t.Fatal(dir, err)
	}
	for _, line := range []string{"0::/\n", "1:memory:/container", "0::/../other"} {
		writeFile(t, filepath.Join(proc, "10"), "cgroup", line)
		if _, err := Dir("10"); err == nil {
			t.Fatal(line)
		}
	}
}
