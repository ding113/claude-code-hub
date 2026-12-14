package e2e

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

// TestStreamFaults covers upstream drops, slow first bytes and client
// disconnects on streaming requests. Exact statuses after a fault are recorded
// as observations; the contracts asserted are: a fault never looks like a clean
// completion, nothing hangs, and every request ends with a final usage row.
func TestStreamFaults(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude", Extra: map[string]any{
		"max_retry_attempts":              1,
		"streaming_idle_timeout_ms":       60000,
		"first_byte_timeout_streaming_ms": 2000,
	}}}, nil, nil)
	key := w.Key.Secret
	tag := w.tag("claude")

	t.Run("upstream drop", func(t *testing.T) {
		res := messages(t, key, anthropicBody("claude-sonnet-4-5", "drop"+directive(mock.Behavior{Chunks: 10, DropAfter: 3}), true, ""))
		observe(t, "outcome", outcome(res))
		if res.Status == http.StatusOK && res.StreamErr == nil && res.lastEvent().Name == "message_stop" {
			t.Errorf("dropped upstream looked like a clean completion: %s", res)
		}
	})

	t.Run("slow first byte", func(t *testing.T) {
		start := time.Now()
		res := messages(t, key, anthropicBody("claude-sonnet-4-5", "slow ttfb"+directive(mock.Behavior{TTFBMillis: 8000}), true, ""))
		elapsed := time.Since(start)
		o := outcome(res)
		o["cutBeforeUpstreamReplied"] = elapsed < 7*time.Second
		observe(t, "outcome", o)
		if elapsed > 30*time.Second {
			t.Errorf("slow first byte request took %s", elapsed)
		}
	})

	t.Run("client disconnect", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan *result, 1)
		go func() {
			done <- messages(t, key, anthropicBody("claude-sonnet-4-5",
				"disconnect"+directive(mock.Behavior{Chunks: 100, IntervalMillis: 100}), true, ""), callOpts{ctx: ctx})
		}()
		if !eventually(10*time.Second, func() bool { return mockCtl.stats(t)[tag].Inflight >= 1 }) {
			cancel()
			t.Fatal("stream never reached upstream")
		}
		time.Sleep(500 * time.Millisecond)
		cancel()
		<-done
		start := time.Now()
		// CCH keeps reading the upstream after a client abort to meter usage
		// (bounded by a drain timeout), so allow the full stream length.
		if !eventually(70*time.Second, func() bool { return mockCtl.stats(t)[tag].Inflight == 0 }) {
			t.Errorf("upstream request still running 70s after client disconnect")
		}
		observe(t, "upstreamKeptAfterDisconnect", time.Since(start) > 2*time.Second)
	})

	rows := requireUsage(t, w.Key.ID, 3, 60*time.Second)
	for _, r := range rows {
		if r.StatusCode == nil {
			t.Errorf("usage row %d left without final status", r.ID)
		}
	}
}

// TestStreamingIdleTimeout checks a stalled upstream stream is cut by the
// provider's idle timeout (CCH enforces a 60s minimum).
func TestStreamingIdleTimeout(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude", Extra: map[string]any{
		"max_retry_attempts":        1,
		"streaming_idle_timeout_ms": 60000,
	}}}, nil, nil)
	start := time.Now()
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "stall"+directive(mock.Behavior{Chunks: 10, StallAfter: 2}), true, ""))
	elapsed := time.Since(start)
	o := outcome(res)
	o["cutWithin90s"] = elapsed < 90*time.Second
	observe(t, "outcome", o)
	if elapsed > 120*time.Second {
		t.Errorf("idle stream ran %s", elapsed)
	}
	if res.lastEvent().Name == "message_stop" {
		t.Errorf("stalled stream completed cleanly: %s", res)
	}
	if !eventually(15*time.Second, func() bool { return mockCtl.stats(t)[w.tag("claude")].Inflight == 0 }) {
		t.Errorf("stalled upstream not cancelled after idle timeout")
	}
}

// TestUsageAccounting checks token counts, cost and provider chain recorded
// for streaming and non-streaming requests.
func TestUsageAccounting(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	b := mock.Behavior{InputTokens: 1200, OutputTokens: 340, CacheReadTokens: 50, Chunks: 6}
	session := newSessionID()
	for _, stream := range []bool{false, true} {
		res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "accounting"+directive(b), stream, session))
		if res.Status != http.StatusOK {
			t.Fatalf("stream=%v: %s", stream, res)
		}
	}
	rows := requireUsage(t, w.Key.ID, 2, 20*time.Second)
	if len(rows) < 2 {
		t.Fatalf("usage rows %d", len(rows))
	}
	for _, r := range rows[:2] {
		if r.StatusCode == nil || *r.StatusCode != 200 {
			t.Errorf("row %d status %v", r.ID, r.StatusCode)
		}
		if r.InputTokens == nil || *r.InputTokens != 1200 || r.OutputTokens == nil || *r.OutputTokens != 340 {
			t.Errorf("row %d tokens in=%v out=%v", r.ID, deref(r.InputTokens), deref(r.OutputTokens))
		}
		if r.CacheReadInputTokens != nil && *r.CacheReadInputTokens != 50 {
			t.Errorf("row %d cache read %d", r.ID, *r.CacheReadInputTokens)
		}
		cost := 0.0
		if r.CostUSD != nil {
			cost, _ = strconv.ParseFloat(*r.CostUSD, 64)
		}
		if cost <= 0 {
			t.Errorf("row %d cost %v", r.ID, r.CostUSD)
		}
		if len(r.ProviderChain) == 0 || r.ProviderChain[len(r.ProviderChain)-1].ID != w.Providers["claude"].ID {
			t.Errorf("row %d provider chain %+v", r.ID, r.ProviderChain)
		}
		if r.DurationMs == nil {
			t.Errorf("row %d missing duration", r.ID)
		}
		if r.SessionID == "" {
			t.Errorf("row %d missing session id", r.ID)
		}
	}
	if rows[0].CostUSD != nil {
		observe(t, "costUsd", *rows[0].CostUSD)
	}
}

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// TestHealthEndpoints checks the probes compose and operators rely on.
func TestHealthEndpoints(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/actions/health", "/api/v1/health"} {
		resp, err := httpClient.Get(baseURL + path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", path, resp.StatusCode)
		}
	}
	client := *httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("/: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		t.Errorf("UI root status %d", resp.StatusCode)
	}
}
