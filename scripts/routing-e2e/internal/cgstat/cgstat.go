// Package cgstat samples cgroup v2 memory and CPU counters of a container so
// load runs can report the gateway's resource use without instrumenting it.
package cgstat

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Sample is one reading.
type Sample struct {
	OOMKills     int64     `json:"oomKills"`
	Time         time.Time `json:"time"`
	MemoryBytes  int64     `json:"memoryBytes"`
	AnonBytes    int64     `json:"anonBytes"`
	FileBytes    int64     `json:"fileBytes"`
	CPUUsageUsec int64     `json:"cpuUsageUsec"`
	PIDs         int64     `json:"pids"`
	// RSSByComm sums resident memory of the cgroup's processes by command
	// name (for example "node" vs the Go gateway binary).
	RSSByComm map[string]int64 `json:"rssByComm,omitempty"`
}

// Summary aggregates samples of one run.
type Summary struct {
	Samples       int     `json:"samples"`
	PeakMemoryMiB float64 `json:"peakMemoryMiB"`
	PeakAnonMiB   float64 `json:"peakAnonMiB"`
	EndMemoryMiB  float64 `json:"endMemoryMiB"`
	CgroupPeakMiB float64 `json:"cgroupPeakMiB"`
	AvgCPUCores   float64 `json:"avgCpuCores"`
	PeakCPUCores  float64 `json:"peakCpuCores"`
	PeakPIDs      int64   `json:"peakPids"`
	// PeakRSSMiBByComm is the peak summed RSS per command name.
	PeakRSSMiBByComm map[string]float64 `json:"peakRssMiBByComm,omitempty"`
	DurationSec      float64            `json:"durationSec"`
	OOMKillEvents    int64              `json:"oomKillEvents"`
	MemoryMaxBytes   int64              `json:"memoryMaxBytes"`
}

// Dir requires the local Docker host's PID and cgroup namespaces.
func Dir(pid string) (string, error) {
	n, err := strconv.Atoi(pid)
	if err != nil || n <= 0 {
		return "", fmt.Errorf("invalid container PID %q", pid)
	}
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(n), "cgroup"))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		path, ok := strings.CutPrefix(line, "0::")
		if ok && filepath.IsAbs(path) && path != "/" && filepath.Clean(path) == path {
			return filepath.Join("/sys/fs/cgroup", path), nil
		}
	}
	return "", fmt.Errorf("no visible container cgroup v2 for PID %d", n)
}

func readInt(path string) int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	s := strings.TrimSpace(string(data))
	if s == "max" {
		return -1
	}
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// readKeyed parses "key value" lines.
func readKeyed(path string) map[string]int64 {
	out := map[string]int64{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err == nil {
			out[k] = n
		}
	}
	return out
}

// procRoot is where per-process files are read; tests override it.
var procRoot = "/proc"

// rssByComm sums VmRSS of the cgroup's processes grouped by command name.
// Processes that exit between listing and reading are skipped.
func rssByComm(dir string) map[string]int64 {
	data, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return nil
	}
	out := map[string]int64{}
	for _, pid := range strings.Fields(string(data)) {
		comm, err := os.ReadFile(filepath.Join(procRoot, pid, "comm"))
		if err != nil {
			continue
		}
		status, err := os.ReadFile(filepath.Join(procRoot, pid, "status"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(status), "\n") {
			if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
				fields := strings.Fields(rest)
				if len(fields) > 0 {
					kb, _ := strconv.ParseInt(fields[0], 10, 64)
					out[strings.TrimSpace(string(comm))] += kb * 1024
				}
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Read takes one sample from dir.
func Read(dir string) Sample {
	stat := readKeyed(filepath.Join(dir, "memory.stat"))
	cpu := readKeyed(filepath.Join(dir, "cpu.stat"))
	kills, ok := readKeyed(filepath.Join(dir, "memory.events"))["oom_kill"]
	if !ok {
		kills = -1
	}
	return Sample{
		Time:         time.Now(),
		OOMKills:     kills,
		MemoryBytes:  readInt(filepath.Join(dir, "memory.current")),
		AnonBytes:    stat["anon"],
		FileBytes:    stat["file"],
		CPUUsageUsec: cpu["usage_usec"],
		PIDs:         readInt(filepath.Join(dir, "pids.current")),
		RSSByComm:    rssByComm(dir),
	}
}

const mib = 1 << 20

// Summarize aggregates samples and the cgroup's own peak/OOM counters.
func Summarize(dir string, samples []Sample) Summary {
	s := Summary{Samples: len(samples)}
	if len(samples) == 0 {
		return s
	}
	var peakMem, peakAnon int64
	var peakCPU float64
	peakRSS := map[string]int64{}
	// Counters restart at zero when Docker recreates the cgroup.
	previous := samples[0].OOMKills
	addKills := func(current int64) {
		if current < 0 {
			return
		}
		if previous < 0 {
			previous = current
		}
		if current < previous {
			previous = 0
		}
		s.OOMKillEvents += current - previous
		previous = current
	}
	for i, sm := range samples {
		addKills(sm.OOMKills)
		for comm, rss := range sm.RSSByComm {
			peakRSS[comm] = max(peakRSS[comm], rss)
		}
		peakMem = max(peakMem, sm.MemoryBytes)
		peakAnon = max(peakAnon, sm.AnonBytes)
		s.PeakPIDs = max(s.PeakPIDs, sm.PIDs)
		if i > 0 {
			dt := sm.Time.Sub(samples[i-1].Time).Seconds()
			if dt > 0 {
				peakCPU = max(peakCPU, float64(sm.CPUUsageUsec-samples[i-1].CPUUsageUsec)/1e6/dt)
			}
		}
	}
	first, last := samples[0], samples[len(samples)-1]
	s.DurationSec = last.Time.Sub(first.Time).Seconds()
	if s.DurationSec > 0 {
		s.AvgCPUCores = float64(last.CPUUsageUsec-first.CPUUsageUsec) / 1e6 / s.DurationSec
	}
	s.PeakCPUCores = peakCPU
	s.PeakMemoryMiB = float64(peakMem) / mib
	s.PeakAnonMiB = float64(peakAnon) / mib
	s.EndMemoryMiB = float64(last.MemoryBytes) / mib
	s.CgroupPeakMiB = float64(readInt(filepath.Join(dir, "memory.peak"))) / mib
	if current, ok := readKeyed(filepath.Join(dir, "memory.events"))["oom_kill"]; ok {
		addKills(current)
	}
	s.MemoryMaxBytes = readInt(filepath.Join(dir, "memory.max"))
	if len(peakRSS) > 0 {
		s.PeakRSSMiBByComm = map[string]float64{}
		for comm, rss := range peakRSS {
			s.PeakRSSMiBByComm[comm] = float64(rss) / mib
		}
	}
	return s
}
