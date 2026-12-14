// Command loadgen seeds a load world in a CCH stack and drives sustained proxy
// traffic. It normally runs inside the stack network (run.sh load), so it
// reaches the app directly at http://app:3000 without host port forwarding.
//
//	loadgen seed -admin-token T [-providers 4] -out /e2e/results/load-world.json
//	loadgen run -world /e2e/results/load-world.json -name streams-1k -c 1000 -d 2m -stream \
//	    -chunks 30 -interval 1000 [-ttfb 200] [-body-bytes 0] [-ramp 30s]
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/cchapi"
	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/load"
	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

// World is the seeded state a load run uses.
type World struct {
	BaseURL     string `json:"baseUrl"`
	Group       string `json:"group"`
	Key         string `json:"key"`
	KeyID       int    `json:"keyId"`
	UserID      int    `json:"userId"`
	ProviderIDs []int  `json:"providerIds"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: loadgen seed|run [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "seed":
		seed(os.Args[2:])
	case "run":
		run(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
}

func seed(args []string) {
	fs := flag.NewFlagSet("seed", flag.ExitOnError)
	base := fs.String("base", "http://app:3000", "CCH base URL")
	token := fs.String("admin-token", os.Getenv("CCH_E2E_ADMIN_TOKEN"), "ADMIN_TOKEN")
	upstream := fs.String("upstream", "http://mock:8080", "mock upstream URL as seen from the app")
	providers := fs.Int("providers", 4, "number of claude providers (equal priority and weight)")
	out := fs.String("out", "/e2e/results/load-world.json", "world file to write")
	_ = fs.Parse(args)
	if *token == "" {
		log.Fatal("seed: -admin-token or CCH_E2E_ADMIN_TOKEN is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	api := cchapi.New(*base, *token)
	suffix := time.Now().UTC().Format("20060102T150405")
	w := World{BaseURL: *base, Group: "load-" + suffix}
	for i := 0; i < *providers; i++ {
		name := fmt.Sprintf("load-%s-p%d", suffix, i)
		p, err := api.CreateProvider(ctx, map[string]any{
			"name": name, "url": *upstream, "key": "mock-" + name, "provider_type": "claude",
			"priority": 0, "weight": 1, "cost_multiplier": 1, "group_tag": w.Group,
		})
		if err != nil {
			log.Fatalf("seed provider: %v", err)
		}
		w.ProviderIDs = append(w.ProviderIDs, p.ID)
	}
	uid, err := api.CreateUser(ctx, map[string]any{"name": "load-" + suffix, "rpm": 0, "providerGroup": w.Group})
	if err != nil {
		log.Fatalf("seed user: %v", err)
	}
	k, err := api.CreateKey(ctx, uid, map[string]any{"name": "load-" + suffix, "providerGroup": w.Group})
	if err != nil {
		log.Fatalf("seed key: %v", err)
	}
	w.UserID, w.Key, w.KeyID = uid, k.Secret, k.ID
	if err := writeWorld(*out, w); err != nil {
		log.Fatalf("write load world: %v", err)
	}
	log.Printf("seeded load world %s (%d providers) -> %s", w.Group, len(w.ProviderIDs), *out)
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	worldPath := fs.String("world", "/e2e/results/load-world.json", "world file from seed")
	name := fs.String("name", "run", "scenario name (used in the result file name)")
	outDir := fs.String("out-dir", "/e2e/results", "directory for result JSON")
	concurrency := fs.Int("c", 100, "closed-loop workers")
	duration := fs.Duration("d", time.Minute, "run duration")
	ramp := fs.Duration("ramp", 0, "spread worker start over this period")
	maxPer := fs.Int("max-per-worker", 0, "requests per worker (0 = until duration)")
	stream := fs.Bool("stream", false, "streaming requests")
	bodyBytes := fs.Int("body-bytes", 0, "pad request body to about this many bytes")
	ttfb := fs.Int("ttfb", 0, "upstream time to first byte (ms)")
	chunks := fs.Int("chunks", 3, "upstream text chunks")
	chunkBytes := fs.Int("chunk-bytes", 64, "bytes per upstream chunk")
	interval := fs.Int("interval", 0, "upstream ms between chunks")
	inTok := fs.Int("in", 1000, "upstream input tokens reported")
	outTok := fs.Int("out", 200, "upstream output tokens reported")
	timeout := fs.Duration("timeout", 10*time.Minute, "per-request timeout")
	tag := fs.String("tag", "", "User-Agent tag prefix (default: <name>-<start time>)")
	_ = fs.Parse(args)

	var w World
	data, err := os.ReadFile(*worldPath)
	if err != nil {
		log.Fatalf("read world: %v", err)
	}
	if err := json.Unmarshal(data, &w); err != nil {
		log.Fatalf("parse world: %v", err)
	}
	cfg := load.Config{
		BaseURL: w.BaseURL, Key: w.Key, Concurrency: *concurrency, Duration: *duration,
		RampUp: *ramp, MaxRequestsPerWorker: *maxPer, Stream: *stream, BodyBytes: *bodyBytes,
		RequestTimeout: *timeout,
		Upstream: mock.Behavior{
			TTFBMillis: *ttfb, Chunks: *chunks, ChunkBytes: *chunkBytes, IntervalMillis: *interval,
			InputTokens: *inTok, OutputTokens: *outTok,
		},
	}
	started := time.Now().UTC()
	if *tag == "" {
		*tag = *name + "-" + started.Format("20060102T150405")
	}
	cfg.RunTag = uniqueRunTag(*tag)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	log.Printf("load %s: c=%d d=%s stream=%v body=%dB upstream=%s", *name, cfg.Concurrency, cfg.Duration, cfg.Stream, cfg.BodyBytes, mock.FormatDirective(cfg.Upstream))
	summary := load.Run(ctx, cfg)
	result := map[string]any{
		"name": *name, "keyId": w.KeyID, "userAgent": load.UserAgent(cfg.RunTag), "startedAt": started.Format(time.RFC3339), "endedAt": time.Now().UTC().Format(time.RFC3339),
		"summary": summary,
	}
	file := filepath.Join(*outDir, fmt.Sprintf("load-%s-%s.json", sanitize(*name), started.Format("20060102T150405")))
	out, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(file, out, 0o644); err != nil {
		log.Fatalf("write %s: %v", file, err)
	}
	fmt.Println(string(out))
	log.Printf("result -> %s", file)
}

// The same test key and tag can be reused across benchmark runs. Accounting
// matches the full User-Agent, so each run needs its own suffix.
func uniqueRunTag(prefix string) string {
	return prefix + "-" + rand.Text()
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r == '.' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, s)
}

// A world contains the test API key. Replace old files atomically so an
// existing permissive mode cannot survive a reseed.
func writeWorld(path string, world World) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".load-world-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(world); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
