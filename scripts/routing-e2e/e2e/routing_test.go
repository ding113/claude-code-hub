package e2e

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

// sendMany fires n independent single-turn requests (no client session, so no
// sticky reuse) with bounded concurrency and returns serving provider names.
func sendMany(t *testing.T, w *world, n, concurrency int) map[string]int {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			// Unique text per request: CCH falls back to a content-hash session for
			// requests without a client session id, which would make repeated
			// texts sticky and skew the distribution.
			text := fmt.Sprintf("distribution %s %d %d", runID, time.Now().UnixNano(), i)
			res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", text, false, ""))
			name := "error"
			if res.Status == http.StatusOK {
				name = w.nameByTag(res.mockProvider())
			}
			mu.Lock()
			counts[name]++
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	return counts
}

// TestManualPriorityAndWeight checks CCH's manual strategy: lowest priority
// tier wins, weighted random inside the tier, weight 0 excluded while others
// are positive, and an all-zero tier picks uniformly.
func TestManualPriorityAndWeight(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{
		{Name: "p0-heavy", Type: "claude", Priority: 0, Weight: 3},
		{Name: "p0-light", Type: "claude", Priority: 0, Weight: 1},
		{Name: "p1", Type: "claude", Priority: 1, Weight: 100},
	}, nil, nil)
	ctx := ctxT(t)

	const n = 240
	counts := sendMany(t, w, n, 16)
	if counts["error"] > 0 || counts["p1"] > 0 {
		t.Fatalf("counts %v: errors or lower tier used", counts)
	}
	// Expected heavy share 0.75; binomial sd ~0.028 at n=240, allow ~4 sd.
	share := float64(counts["p0-heavy"]) / n
	if share < 0.63 || share > 0.87 {
		t.Errorf("weight 3:1 share %.2f outside [0.63,0.87] (%v)", share, counts)
	}

	light := w.Providers["p0-light"].ID
	heavy := w.Providers["p0-heavy"].ID
	if err := api.BatchUpdateProviders(ctx, []int{light}, map[string]any{"weight": 0}); err != nil {
		t.Fatalf("set weight 0: %v", err)
	}
	waitConfig()
	counts = sendMany(t, w, 60, 8)
	if counts["p0-light"] != 0 || counts["p0-heavy"] != 60 {
		t.Errorf("weight 0 provider still chosen: %v", counts)
	}

	if err := api.BatchUpdateProviders(ctx, []int{heavy}, map[string]any{"weight": 0}); err != nil {
		t.Fatalf("set weight 0: %v", err)
	}
	waitConfig()
	counts = sendMany(t, w, 120, 8)
	if counts["p0-heavy"]+counts["p0-light"] != 120 || counts["p0-heavy"] < 30 || counts["p0-light"] < 30 {
		t.Errorf("all-zero tier not uniform: %v", counts)
	}
}

// TestGroupPriorityOverride checks group_priorities override the global
// priority for the caller's group.
func TestGroupPriorityOverride(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{
		{Name: "global-first", Type: "claude", Priority: 0},
		{Name: "group-first", Type: "claude", Priority: 5, Extra: map[string]any{
			"group_priorities": map[string]any{"team": 3},
		}},
	}, nil, nil)
	if got := w.Providers["group-first"].GroupPriorities["team"]; got != 3 {
		t.Fatalf("create response lost the configured group priority: %d", got)
	}
	if err := api.PatchProvider(ctxT(t), w.Providers["group-first"].ID,
		map[string]any{"group_priorities": map[string]any{w.Group: 0}}); err != nil {
		t.Fatalf("patch group_priorities: %v", err)
	}
	if err := api.PatchProvider(ctxT(t), w.Providers["global-first"].ID,
		map[string]any{"group_priorities": map[string]any{w.Group: 3}}); err != nil {
		t.Fatalf("patch group_priorities: %v", err)
	}
	waitConfig()
	counts := sendMany(t, w, 30, 6)
	if counts["group-first"] != 30 {
		t.Errorf("group priority not applied: %v", counts)
	}
}

// waitConfig gives provider cache invalidation time to propagate to every
// worker. CCH publishes cache updates over Redis pub/sub.
func waitConfig() { time.Sleep(1500 * time.Millisecond) }

// TestStickySession checks that a conversation carrying a client session id
// stays on one provider across turns while new sessions spread across the tier.
func TestStickySession(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{
		{Name: "a", Type: "claude"},
		{Name: "b", Type: "claude"},
	}, nil, nil)
	key := w.Key.Secret
	seen := map[string]bool{}
	for s := 0; s < 8; s++ {
		session := newSessionID()
		var history []any
		var first string
		for turn := 0; turn < 4; turn++ {
			history = append(history, map[string]any{"role": "user", "content": fmt.Sprintf("sticky %s session %d turn %d", runID, s, turn)})
			body := anthropicBody("claude-sonnet-4-5", "", false, session)
			body["messages"] = history
			res := messages(t, key, body)
			if res.Status != http.StatusOK {
				t.Fatalf("session %d turn %d: %s", s, turn, res)
			}
			got := w.nameByTag(res.mockProvider())
			if turn == 0 {
				first = got
				seen[got] = true
			} else if got != first {
				t.Errorf("session %d turn %d moved %s -> %s", s, turn, first, got)
			}
			history = append(history, map[string]any{"role": "assistant", "content": "ok"})
		}
	}
	observe(t, "sessionsSpreadAcrossProviders", len(seen) == 2)
}

// TestFailoverAndCircuitBreaker checks failover to the next tier on upstream
// 5xx, the circuit opening after the failure threshold, and manual reset.
func TestFailoverAndCircuitBreaker(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{
		{Name: "primary", Type: "claude", Priority: 0, Extra: map[string]any{
			"circuit_breaker_failure_threshold": 2,
			"circuit_breaker_open_duration":     600000,
			"max_retry_attempts":                1,
		}},
		{Name: "backup", Type: "claude", Priority: 1},
	}, nil, nil)
	key := w.Key.Secret
	mockCtl.setBehavior(t, w.tag("primary"), mock.Behavior{Status: 500, ErrorMessage: "primary down"})
	t.Cleanup(func() { mockCtl.clearBehavior(t, w.tag("primary")) })

	for i := 0; i < 4; i++ {
		res := messages(t, key, anthropicBody("claude-sonnet-4-5", fmt.Sprintf("failover %d", i), false, ""))
		if res.Status != http.StatusOK || w.nameByTag(res.mockProvider()) != "backup" {
			t.Fatalf("request %d not served by backup: %s", i, res)
		}
	}
	primaryHits := len(mockCtl.requests(t, w.tag("primary")))
	if primaryHits < 2 || primaryHits > 3 {
		t.Errorf("primary attempts = %d, want circuit open after 2 failures", primaryHits)
	}

	rows := requireUsage(t, w.Key.ID, 4, 15*time.Second)
	sawFailover := false
	for _, r := range rows {
		if len(r.ProviderChain) >= 2 && r.ProviderChain[0].ID == w.Providers["primary"].ID {
			sawFailover = true
		}
	}
	if !sawFailover {
		t.Errorf("no usage row records primary -> backup chain")
	}

	mockCtl.clearBehavior(t, w.tag("primary"))
	if err := api.ResetProviderCircuit(ctxT(t), w.Providers["primary"].ID); err != nil {
		t.Fatalf("reset circuit: %v", err)
	}
	ok := eventually(10*time.Second, func() bool {
		res := messages(t, key, anthropicBody("claude-sonnet-4-5", "after reset", false, ""))
		return res.Status == http.StatusOK && w.nameByTag(res.mockProvider()) == "primary"
	})
	if !ok {
		t.Errorf("primary not used again after circuit reset")
	}
}

// TestModelRedirectAndAllowlist checks model redirects rewrite the upstream
// model and allowed_models filters providers.
func TestModelRedirectAndAllowlist(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{
		{Name: "redirect", Type: "claude", Extra: map[string]any{
			"model_redirects": []any{map[string]any{"matchType": "exact", "source": "claude-sonnet-4-5", "target": "claude-haiku-4-5"}},
			"allowed_models":  []any{"claude-sonnet-4-5"},
		}},
	}, nil, nil)
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "redirect me", false, ""))
	if res.Status != http.StatusOK {
		t.Fatalf("redirect request: %s", res)
	}
	recs := mockCtl.requests(t, w.tag("redirect"))
	if len(recs) != 1 || recs[0].Model != "claude-haiku-4-5" {
		t.Errorf("upstream model %+v, want claude-haiku-4-5", recs)
	}
	res = messages(t, w.Key.Secret, anthropicBody("claude-opus-4-1", "not allowed", false, ""))
	if res.Status != http.StatusServiceUnavailable {
		t.Errorf("disallowed model: %s, want 503", res)
	}
	if n := len(mockCtl.requests(t, w.tag("redirect"))); n != 1 {
		t.Errorf("disallowed model reached upstream")
	}
}

// TestNoProviderError checks the error shape when nothing can serve.
func TestNoProviderError(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "only", Type: "claude"}}, nil, nil)
	if err := api.PatchProvider(context.Background(), w.Providers["only"].ID, map[string]any{"is_enabled": false}); err != nil {
		t.Fatal(err)
	}
	waitConfig()
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "nobody home", false, ""))
	typ, code := errorInfo(res.Body)
	if res.Status != http.StatusServiceUnavailable || code != "no_available_providers" {
		t.Errorf("no provider: %s (type %s code %s)", res, typ, code)
	}
}
