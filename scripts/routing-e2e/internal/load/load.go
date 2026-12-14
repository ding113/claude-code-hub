// Package load drives sustained proxy traffic against a CCH stack and
// summarizes throughput, latency and errors. Upstream timing is scripted
// through mock directives, so gateway overhead = observed - scripted.
package load

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/sse"
)

// Config describes one load run.
type Config struct {
	BaseURL string
	Key     string
	Model   string

	// Concurrency is the number of closed-loop workers.
	Concurrency int
	// Duration bounds the run; workers stop starting requests after it.
	Duration time.Duration
	// RampUp spreads worker start over this period.
	RampUp time.Duration
	// MaxRequestsPerWorker stops a worker after this many requests (0 = unlimited).
	MaxRequestsPerWorker int

	Stream bool
	// BodyBytes pads the user message to roughly this many bytes.
	BodyBytes int
	// Upstream is the scripted mock behavior for every request.
	Upstream mock.Behavior
	// RequestTimeout bounds one request.
	RequestTimeout time.Duration
	// RunTag is appended to the User-Agent so request rows of one run can be
	// told apart from warmup and other runs.
	RunTag string
}

// UserAgent returns the User-Agent sent for a run tag.
func UserAgent(tag string) string {
	if tag == "" {
		return "routing-e2e-loadgen/1.0"
	}
	return "routing-e2e-loadgen/1.0 (" + tag + ")"
}

// Sample is one finished request.
type Sample struct {
	Status   int
	TTFB     time.Duration
	Total    time.Duration
	Complete bool
	ErrKind  string
}

// Latency summarizes a duration distribution in milliseconds.
type Latency struct {
	P50 float64 `json:"p50"`
	P90 float64 `json:"p90"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

// Summary is the result of a run.
type Summary struct {
	Config struct {
		Concurrency int     `json:"concurrency"`
		DurationSec float64 `json:"durationSec"`
		Stream      bool    `json:"stream"`
		BodyBytes   int     `json:"bodyBytes"`
		Upstream    any     `json:"upstream"`
	} `json:"config"`
	Requests      int            `json:"requests"`
	OK            int            `json:"ok"`
	ErrorRate     float64        `json:"errorRate"`
	Errors        map[string]int `json:"errors"`
	RPS           float64        `json:"rps"`
	TTFB          Latency        `json:"ttfbMs"`
	Total         Latency        `json:"totalMs"`
	OverheadTTFB  Latency        `json:"overheadTtfbMs"`
	OverheadTotal Latency        `json:"overheadTotalMs"`
	PeakInflight  int64          `json:"peakInflight"`
	WallSec       float64        `json:"wallSec"`
}

// NewClient returns an HTTP client sized for the run.
func NewClient(concurrency int, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        concurrency * 2,
		MaxIdleConnsPerHost: concurrency * 2,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

// scriptedTTFB and scriptedTotal are the upstream's own timing.
func scripted(b mock.Behavior, stream bool) (ttfb, total time.Duration) {
	b = b.WithDefaults()
	ttfb = time.Duration(b.TTFBMillis) * time.Millisecond
	total = ttfb
	if stream && b.Chunks > 1 {
		total += time.Duration(b.Chunks-1) * time.Duration(b.IntervalMillis) * time.Millisecond
	}
	return ttfb, total
}

// buildBody renders one Anthropic Messages request body.
func buildBody(cfg Config, worker, seq int, pad string) []byte {
	text := fmt.Sprintf("load w%d r%d t%d%s %s", worker, seq, time.Now().UnixNano(), " "+mock.FormatDirective(cfg.Upstream), pad)
	body := map[string]any{
		"model":      cfg.Model,
		"max_tokens": 1024,
		"stream":     cfg.Stream,
		"messages":   []any{map[string]any{"role": "user", "content": text}},
	}
	data, _ := json.Marshal(body)
	return data
}

// Run executes the load and returns a summary.
func Run(ctx context.Context, cfg Config) Summary {
	if cfg.Model == "" {
		cfg.Model = "claude-sonnet-4-5"
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 10 * time.Minute
	}
	client := NewClient(cfg.Concurrency, cfg.RequestTimeout)
	pad := ""
	if cfg.BodyBytes > 0 {
		pad = strings.Repeat("p", cfg.BodyBytes)
	}

	var (
		mu       sync.Mutex
		samples  = make([]Sample, 0, 1024)
		inflight atomic.Int64
		peak     atomic.Int64
	)
	runCtx, cancel := context.WithTimeout(ctx, cfg.Duration)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			if cfg.RampUp > 0 && cfg.Concurrency > 1 {
				delay := time.Duration(int64(cfg.RampUp) * int64(worker) / int64(cfg.Concurrency))
				select {
				case <-time.After(delay):
				case <-runCtx.Done():
					return
				}
			}
			for seq := 0; cfg.MaxRequestsPerWorker == 0 || seq < cfg.MaxRequestsPerWorker; seq++ {
				if runCtx.Err() != nil {
					return
				}
				n := inflight.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				// In-flight requests may outlive Duration; they use ctx, not runCtx.
				s := doOne(ctx, client, cfg, buildBody(cfg, worker, seq, pad))
				inflight.Add(-1)
				mu.Lock()
				samples = append(samples, s)
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	wall := time.Since(start)
	return summarize(cfg, samples, wall, peak.Load())
}

func doOne(ctx context.Context, client *http.Client, cfg Config, body []byte) Sample {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return Sample{ErrKind: "build"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", cfg.Key)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("User-Agent", UserAgent(cfg.RunTag))
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return Sample{ErrKind: classify(err), Total: time.Since(start)}
	}
	defer resp.Body.Close()
	s := Sample{Status: resp.StatusCode}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		s.Total = time.Since(start)
		s.TTFB = s.Total
		s.ErrKind = "http_" + strconv.Itoa(resp.StatusCode)
		return s
	}
	if !cfg.Stream {
		var first [1]byte
		_, err = io.ReadFull(resp.Body, first[:])
		s.TTFB = time.Since(start)
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
		}
		s.Total = time.Since(start)
		s.Complete = err == nil
		if err != nil {
			s.ErrKind = classify(err)
		}
		return s
	}
	rd := sse.NewReader(resp.Body)
	first := true
	for {
		ev, err := rd.Next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.ErrKind = classify(err)
			}
			break
		}
		if first && ev.Name == "content_block_delta" {
			s.TTFB = time.Since(start)
			first = false
		}
		if ev.Name == "message_stop" {
			s.Complete = true
		}
		if ev.Name == "error" {
			s.ErrKind = "stream_error_event"
		}
	}
	s.Total = time.Since(start)
	if first {
		s.TTFB = s.Total
	}
	if !s.Complete && s.ErrKind == "" {
		s.ErrKind = "stream_incomplete"
	}
	return s
}

func classify(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case strings.Contains(err.Error(), "connection reset"):
		return "conn_reset"
	case strings.Contains(err.Error(), "connection refused"):
		return "conn_refused"
	case strings.Contains(err.Error(), "EOF"):
		return "eof"
	}
	return "transport"
}

func percentiles(values []time.Duration) Latency {
	if len(values) == 0 {
		return Latency{}
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	at := func(q float64) float64 {
		idx := int(q * float64(len(values)-1))
		return float64(values[idx].Microseconds()) / 1000
	}
	return Latency{P50: at(0.50), P90: at(0.90), P99: at(0.99), Max: at(1)}
}

func summarize(cfg Config, samples []Sample, wall time.Duration, peak int64) Summary {
	var s Summary
	s.Config.Concurrency = cfg.Concurrency
	s.Config.DurationSec = cfg.Duration.Seconds()
	s.Config.Stream = cfg.Stream
	s.Config.BodyBytes = cfg.BodyBytes
	s.Config.Upstream = cfg.Upstream
	s.Errors = map[string]int{}
	s.Requests = len(samples)
	s.WallSec = wall.Seconds()
	s.PeakInflight = peak
	scriptTTFB, scriptTotal := scripted(cfg.Upstream, cfg.Stream)
	var ttfb, total, ovTTFB, ovTotal []time.Duration
	for _, sm := range samples {
		if sm.ErrKind != "" {
			s.Errors[sm.ErrKind]++
			continue
		}
		s.OK++
		ttfb = append(ttfb, sm.TTFB)
		total = append(total, sm.Total)
		ovTTFB = append(ovTTFB, sm.TTFB-scriptTTFB)
		ovTotal = append(ovTotal, sm.Total-scriptTotal)
	}
	if s.Requests > 0 {
		s.ErrorRate = float64(s.Requests-s.OK) / float64(s.Requests)
	}
	if wall > 0 {
		s.RPS = float64(s.OK) / wall.Seconds()
	}
	s.TTFB = percentiles(ttfb)
	s.Total = percentiles(total)
	s.OverheadTTFB = percentiles(ovTTFB)
	s.OverheadTotal = percentiles(ovTotal)
	return s
}
