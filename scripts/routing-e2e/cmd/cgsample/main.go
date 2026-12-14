// Command cgsample samples a container's cgroup v2 memory and CPU counters on
// the host until interrupted, then prints a JSON summary.
//
//	cgsample -container cch-re-base-app-1 -interval 1s -out samples.jsonl -summary summary.json
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/cgstat"
)

// Keep the original directory open to prevent inode reuse during sampling.
func sameGroup(group *os.File) bool {
	initial, err := group.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(group.Name())
	return err == nil && os.SameFile(initial, current)
}

func main() {
	container := flag.String("container", "", "container name or id")
	interval := flag.Duration("interval", time.Second, "sampling interval")
	check := flag.Bool("check", false, "validate cgroup counters and exit")
	out := flag.String("out", "", "append samples as JSON lines to this file")
	summaryPath := flag.String("summary", "", "write the summary JSON to this file")
	flag.Parse()
	if *container == "" {
		log.Fatal("-container is required")
	}
	pid, err := exec.Command("docker", "inspect", "--type", "container", "-f", "{{.State.Pid}}", "--", *container).Output()
	if err != nil {
		log.Fatalf("docker inspect %s: %v", *container, err)
	}
	dir, err := cgstat.Dir(strings.TrimSpace(string(pid)))
	if err != nil {
		log.Fatal(err)
	}
	group, err := os.Open(dir)
	if err != nil {
		log.Fatal(err)
	}
	defer group.Close()
	for _, name := range []string{"memory.current", "memory.stat", "cpu.stat", "pids.current", "memory.events", "memory.max", "cgroup.procs"} {
		if _, err := os.ReadFile(filepath.Join(dir, name)); err != nil {
			log.Fatalf("bench requires readable local cgroup v2 counters: %v", err)
		}
	}
	if *check {
		return
	}
	var sink *json.Encoder
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		sink = json.NewEncoder(f)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	var samples []cgstat.Sample
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		s := cgstat.Read(dir)
		if !sameGroup(group) || s.OOMKills < 0 {
			log.Fatal("incomplete measurement: container cgroup changed or counters unavailable")
		}
		samples = append(samples, s)
		if sink != nil {
			if err := sink.Encode(s); err != nil {
				log.Fatal(err)
			}
		}
		select {
		case <-ctx.Done():
			summary := cgstat.Summarize(dir, samples)
			if !sameGroup(group) {
				log.Fatal("incomplete measurement: container cgroup changed")
			}
			data, err := json.MarshalIndent(summary, "", "  ")
			if err != nil {
				log.Fatal(err)
			}
			if *summaryPath != "" {
				if err := os.WriteFile(*summaryPath, data, 0o644); err != nil {
					log.Fatal(err)
				}
			}
			if _, err := os.Stdout.Write(append(data, '\n')); err != nil {
				log.Fatal(err)
			}
			return
		case <-ticker.C:
		}
	}
}
