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
	"strings"
	"syscall"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/cgstat"
)

func main() {
	container := flag.String("container", "", "container name or id")
	interval := flag.Duration("interval", time.Second, "sampling interval")
	out := flag.String("out", "", "append samples as JSON lines to this file")
	summaryPath := flag.String("summary", "", "write the summary JSON to this file")
	flag.Parse()
	if *container == "" {
		log.Fatal("-container is required")
	}
	id, err := exec.Command("docker", "inspect", "-f", "{{.Id}}", *container).Output()
	if err != nil {
		log.Fatalf("docker inspect %s: %v", *container, err)
	}
	dir := cgstat.Dir(strings.TrimSpace(string(id)))
	if _, err := os.Stat(dir); err != nil {
		log.Fatalf("cgroup dir: %v", err)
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
		samples = append(samples, s)
		if sink != nil {
			if err := sink.Encode(s); err != nil {
				log.Fatal(err)
			}
		}
		select {
		case <-ctx.Done():
			summary := cgstat.Summarize(dir, samples)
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
