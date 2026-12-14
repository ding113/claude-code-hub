package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

// TestAuthAndKeyState covers invalid, disabled and expired keys and disabled users.
func TestAuthAndKeyState(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	ctx := ctxT(t)
	body := anthropicBody("claude-sonnet-4-5", "auth check", false, "")

	if res := messages(t, "sk-"+strings.Repeat("0", 32), body); res.Status != http.StatusUnauthorized {
		t.Errorf("invalid key: %s", res)
	}
	if res := messages(t, w.Key.Secret, body); res.Status != http.StatusOK {
		t.Fatalf("valid key: %s", res)
	}
	if err := api.PatchKey(ctx, w.Key.ID, map[string]any{"name": w.Key.Name, "isEnabled": false}); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	if !eventually(5*time.Second, func() bool { return messages(t, w.Key.Secret, body).Status == http.StatusUnauthorized }) {
		t.Errorf("disabled key still accepted")
	}

	expired, err := api.CreateKey(ctx, w.UserID, map[string]any{
		"name": uniq("expired"), "providerGroup": w.Group,
		"expiresAt": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	})
	if err == nil {
		if res := messages(t, expired.Secret, body); res.Status != http.StatusUnauthorized {
			t.Errorf("expired key: %s", res)
		}
	} else {
		t.Logf("expired key creation rejected by API (%v); expiry covered by API validation", err)
	}

	second, err := api.CreateKey(ctx, w.UserID, map[string]any{"name": uniq("k2"), "providerGroup": w.Group})
	if err != nil {
		t.Fatal(err)
	}
	if err := api.PatchUser(ctx, w.UserID, map[string]any{"isEnabled": false}); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if !eventually(5*time.Second, func() bool {
		s := messages(t, second.Secret, body).Status
		return s == http.StatusUnauthorized || s == http.StatusForbidden
	}) {
		t.Errorf("disabled user's key still accepted")
	}
	if n := len(mockCtl.requests(t, w.tag("claude"))); n != 1 {
		t.Errorf("rejected requests reached upstream: %d", n)
	}
}

// TestRPMLimit checks the per-user requests-per-minute limit.
func TestRPMLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, map[string]any{"rpm": 3}, nil)
	statuses := []int{}
	var last *result
	for i := 0; i < 5; i++ {
		last = messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", fmt.Sprintf("rpm %d", i), false, ""))
		statuses = append(statuses, last.Status)
	}
	if statuses[0] != 200 || statuses[1] != 200 || statuses[2] != 200 || statuses[4] != http.StatusTooManyRequests {
		t.Fatalf("rpm statuses %v, last %s", statuses, last)
	}
	var e struct {
		Error struct {
			Type      string `json:"type"`
			LimitType string `json:"limit_type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(last.Body, &e)
	if e.Error.Type != "rate_limit_error" || e.Error.LimitType != "rpm" {
		t.Errorf("rpm error body %s", last.Body)
	}
}

// TestCostLimit checks a key's 5h cost window blocks once spent.
func TestCostLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, map[string]any{"limit5hUsd": 0.05})
	// 20k input tokens of claude-sonnet-4-5 cost about $0.06 per request.
	expensive := "expensive request" + directive(mock.Behavior{InputTokens: 20000, OutputTokens: 100})
	first := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", expensive, false, ""))
	if first.Status != http.StatusOK {
		t.Fatalf("first request: %s", first)
	}
	requireUsage(t, w.Key.ID, 1, 10*time.Second)
	var blocked *result
	ok := eventually(10*time.Second, func() bool {
		blocked = messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "after spend", false, ""))
		return blocked.Status == http.StatusPaymentRequired || blocked.Status == http.StatusTooManyRequests
	})
	if !ok {
		t.Fatalf("cost limit not enforced: %s", blocked)
	}
	var e struct {
		Error struct {
			Code      string `json:"code"`
			LimitType string `json:"limit_type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(blocked.Body, &e)
	if e.Error.Code != "rate_limit_exceeded" || !strings.Contains(e.Error.LimitType, "5h") {
		t.Errorf("cost limit body %s", blocked.Body)
	}
}

// TestConcurrentSessionLimit checks a key's concurrent session limit while one
// session holds a stalled stream.
func TestConcurrentSessionLimit(t *testing.T) {
	t.Parallel()
	// The holder never finishes. Give it an explicit idle deadline independent
	// of the configured lifetime of a detached replay.
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude", Extra: map[string]any{
		"streaming_idle_timeout_ms": 60_000,
	}}}, nil, map[string]any{"limitConcurrentSessions": 1})
	ctx, cancel := context.WithCancel(context.Background())
	held := make(chan *result, 1)
	go func() {
		held <- messages(t, w.Key.Secret,
			anthropicBody("claude-sonnet-4-5", "holder"+directive(mock.Behavior{Chunks: 50, StallAfter: 1}), true, newSessionID()),
			callOpts{ctx: ctx})
	}()
	tag := w.tag("claude")
	if !eventually(10*time.Second, func() bool { return mockCtl.stats(t)[tag].Inflight == 1 }) {
		cancel()
		t.Fatal("holder stream never reached upstream")
	}
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "second session", false, newSessionID()))
	cancel()
	<-held
	if res.Status != http.StatusTooManyRequests {
		t.Fatalf("second session: %s, want 429", res)
	}
	var e struct {
		Error struct {
			LimitType string `json:"limit_type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(res.Body, &e)
	if e.Error.LimitType != "concurrent_sessions" {
		t.Errorf("limit type %q body %s", e.Error.LimitType, res.Body)
	}
	// The provider idle deadline still applies after client cancellation.
	start := time.Now()
	if !eventually(90*time.Second, func() bool { return mockCtl.stats(t)[tag].Inflight == 0 }) {
		t.Errorf("stalled upstream still open 90s after client left")
	}
	observe(t, "stalledUpstreamClosedAfterSeconds", int(time.Since(start).Round(10*time.Second).Seconds()))
	if candidate {
		row, ok := finalRow(t, w.Key.ID, 15*time.Second)
		if !ok || row["status"] != 499 {
			t.Errorf("canceled holder: got %v, want a final 499", row)
		}
		checkNoProviderFailure(t, w, "canceledHolder")
	}
}

// TestSensitiveWords checks a configured word blocks the request before upstream.
func TestSensitiveWords(t *testing.T) {
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	word := "forbiddenword" + runID
	id, err := api.Create(ctxT(t), "/api/v1/sensitive-words", map[string]any{"word": word, "matchType": "contains", "description": "routing e2e"})
	if err != nil {
		t.Fatalf("create sensitive word: %v", err)
	}
	t.Cleanup(func() { _ = api.Delete(context.Background(), fmt.Sprintf("/api/v1/sensitive-words/%d", id)) })
	waitConfig()
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "please say "+word+" now", false, ""))
	if res.Status < 400 || res.Status >= 500 {
		t.Errorf("sensitive word not blocked: %s", res)
	}
	if n := len(mockCtl.requests(t, w.tag("claude"))); n != 0 {
		t.Errorf("blocked request reached upstream")
	}
	if res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "harmless text", false, "")); res.Status != http.StatusOK {
		t.Errorf("clean request: %s", res)
	}
}

// TestRequestFilters checks header and body request filters bound to a group.
func TestRequestFilters(t *testing.T) {
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	ctx := ctxT(t)
	marker := "REPLACEME" + runID
	filters := []map[string]any{
		{
			"name": uniq("hdr"), "scope": "header", "action": "set", "target": "x-routing-e2e",
			"replacement": "filtered", "priority": 1, "isEnabled": true,
			"bindingType": "groups", "groupTags": []any{w.Group},
		},
		{
			"name": uniq("body"), "scope": "body", "action": "text_replace", "matchType": "contains",
			"target": marker, "replacement": "REPLACED" + runID, "priority": 2, "isEnabled": true,
			"bindingType": "groups", "groupTags": []any{w.Group},
		},
	}
	for _, f := range filters {
		id, err := api.Create(ctx, "/api/v1/request-filters", f)
		if err != nil {
			t.Fatalf("create filter: %v", err)
		}
		t.Cleanup(func() { _ = api.Delete(context.Background(), fmt.Sprintf("/api/v1/request-filters/%d", id)) })
	}
	waitConfig()
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "text with "+marker+" inside", false, ""))
	if res.Status != http.StatusOK {
		t.Fatalf("filtered request: %s", res)
	}
	recs := mockCtl.requests(t, w.tag("claude"))
	if len(recs) != 1 {
		t.Fatalf("upstream requests %d", len(recs))
	}
	if recs[0].Headers["x-routing-e2e"] != "filtered" {
		t.Errorf("header filter not applied: %v", recs[0].Headers["x-routing-e2e"])
	}
	if strings.Contains(recs[0].Body, marker) || !strings.Contains(recs[0].Body, "REPLACED"+runID) {
		t.Errorf("body filter not applied: %.300s", recs[0].Body)
	}
}

// TestErrorRules checks an error rule rewrites a matching upstream error.
func TestErrorRules(t *testing.T) {
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude", Extra: map[string]any{"max_retry_attempts": 1}}}, nil, nil)
	pattern := "e2e-upstream-quirk-" + runID
	override := map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "rewritten by rule " + runID}}
	id, err := api.Create(ctxT(t), "/api/v1/error-rules", map[string]any{
		"pattern": pattern, "category": "invalid_request", "matchType": "contains",
		"overrideResponse": override, "overrideStatusCode": 400,
	})
	if err != nil {
		t.Fatalf("create error rule: %v", err)
	}
	t.Cleanup(func() { _ = api.Delete(context.Background(), fmt.Sprintf("/api/v1/error-rules/%d", id)) })
	waitConfig()
	mockCtl.setBehavior(t, w.tag("claude"), mock.Behavior{Status: 400, ErrorMessage: "upstream said " + pattern})
	t.Cleanup(func() { mockCtl.clearBehavior(t, w.tag("claude")) })
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "trigger error rule", false, ""))
	if res.Status != http.StatusBadRequest || !strings.Contains(string(res.Body), "rewritten by rule "+runID) {
		t.Errorf("error rule not applied: %s", res)
	}
}
