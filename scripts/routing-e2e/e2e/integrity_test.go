package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

// expectedText rebuilds the text the mock streams for a provider tag. It must
// match mock.responder.chunkText.
func expectedText(tag string, chunks, chunkBytes int) string {
	var sb strings.Builder
	for i := 0; i < chunks; i++ {
		head := fmt.Sprintf("[%s#%d]", tag, i)
		sb.WriteString(head)
		if len(head) < chunkBytes {
			sb.WriteString(strings.Repeat("x", chunkBytes-len(head)))
		}
	}
	return sb.String()
}

// streamedText extracts the concatenated text deltas of a streaming result.
func streamedText(t *testing.T, format string, r *result) string {
	t.Helper()
	var sb strings.Builder
	for _, ev := range r.Events {
		switch format {
		case "anthropic":
			if ev.Name != "content_block_delta" {
				continue
			}
			var d struct {
				Delta struct {
					Text string `json:"text"`
				} `json:"delta"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			sb.WriteString(d.Delta.Text)
		case "chat":
			if string(ev.Data) == "[DONE]" {
				continue
			}
			var d struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			for _, c := range d.Choices {
				sb.WriteString(c.Delta.Content)
			}
		case "responses":
			var d struct {
				Type  string `json:"type"`
				Delta string `json:"delta"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			if d.Type == "response.output_text.delta" {
				sb.WriteString(d.Delta)
			}
		case "gemini":
			var d struct {
				Candidates []struct {
					Content struct {
						Parts []struct {
							Text string `json:"text"`
						} `json:"parts"`
					} `json:"content"`
				} `json:"candidates"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			for _, c := range d.Candidates {
				for _, p := range c.Content.Parts {
					sb.WriteString(p.Text)
				}
			}
		}
	}
	return sb.String()
}

// TestStreamIntegrity streams many chunks in every native format and checks
// the client receives every byte exactly once and in order. This guards the
// seam where a gateway inspects a stream prefix and then hands the rest of the
// stream to a different component.
func TestStreamIntegrity(t *testing.T) {
	t.Parallel()
	w := nativeWorld(t)
	b := mock.Behavior{Chunks: 300, ChunkBytes: 700, InputTokens: 50, OutputTokens: 900}
	cases := []struct {
		name, format, path, provider string
		body                         map[string]any
	}{
		{"messages", "anthropic", "/v1/messages", "claude", anthropicBody("claude-sonnet-4-5", "integrity"+directive(b), true, "")},
		{"chat", "chat", "/v1/chat/completions", "openai", chatBody("gpt-5.1", "integrity"+directive(b), true)},
		{"responses", "responses", "/v1/responses", "codex", responsesBody("gpt-5.1-codex", "integrity"+directive(b), true, "")},
		{"gemini", "gemini", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", "gemini", geminiBody("integrity" + directive(b))},
	}
	for _, c := range cases {
		res := call(t, c.path, w.Key.Secret, c.body)
		if res.Status != http.StatusOK || res.StreamErr != nil {
			t.Errorf("%s: %s", c.name, res)
			continue
		}
		want := expectedText(w.tag(c.provider), b.Chunks, b.ChunkBytes)
		got := streamedText(t, c.format, res)
		if got != want {
			idx := 0
			for idx < len(got) && idx < len(want) && got[idx] == want[idx] {
				idx++
			}
			t.Errorf("%s: streamed text differs at byte %d (got %d bytes, want %d): got %.80q want %.80q",
				c.name, idx, len(got), len(want), safeSlice(got, idx), safeSlice(want, idx))
		}
	}
	rows := requireUsage(t, w.Key.ID, len(cases), 20*time.Second)
	for _, r := range rows {
		if r.StatusCode == nil || *r.StatusCode != http.StatusOK || r.OutputTokens == nil || *r.OutputTokens != b.OutputTokens {
			t.Errorf("usage row %d status %v output tokens %v", r.ID, r.StatusCode, deref(r.OutputTokens))
		}
	}
}

// Run against a stack with a 128 KiB gate budget and 1 MiB disk budget.
// The first delta must be retained until its entire event can be classified.
func TestStreamPrefixCapacity(t *testing.T) {
	if os.Getenv("CCH_E2E_PREFIX_CAPACITY") != "1" {
		t.Skip("requires the dedicated small-budget stack described in README.md")
	}
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	for i, size := range []int{512 << 10, 2 << 20, 512 << 10} {
		b := mock.Behavior{Chunks: 1, ChunkBytes: size, InputTokens: 123, OutputTokens: 456}
		body := anthropicBody("claude-sonnet-4-5", "prefix"+directive(b), true, newSessionID())
		res := messages(t, w.Key.Secret, body)
		want := http.StatusOK
		if i == 1 {
			want = http.StatusTooManyRequests
		}
		if res.Status != want || res.StreamErr != nil {
			t.Fatalf("prefix %d bytes: %s, expected HTTP %d", size, res, want)
		}
		if want == http.StatusOK && streamedText(t, "anthropic", res) != expectedText(w.tag("claude"), 1, size) {
			t.Fatal("replay altered the first event")
		}
		if requests := mockCtl.requests(t, w.tag("claude")); len(requests) != i+1 {
			t.Fatalf("unexpected retry: %d upstream calls for %d requests", len(requests), i+1)
		}
		rows := requireUsage(t, w.Key.ID, i+1, 20*time.Second)
		if len(rows) != i+1 || rows[0].StatusCode == nil || *rows[0].StatusCode != want {
			t.Fatalf("missing final usage for HTTP %d", want)
		}
		if want == http.StatusOK && (deref(rows[0].InputTokens) != b.InputTokens || deref(rows[0].OutputTokens) != b.OutputTokens) {
			t.Fatal("replay lost upstream token usage")
		}
		checkNoProviderFailure(t, w, "prefix")
	}
}

func safeSlice(s string, from int) string {
	if from >= len(s) {
		return ""
	}
	return s[from:]
}

// TestDetachedMeteringAfterClientAbort checks that a stream whose client goes
// away is still metered once the upstream finishes on its own.
func TestDetachedMeteringAfterClientAbort(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	b := mock.Behavior{Chunks: 30, IntervalMillis: 100, InputTokens: 777, OutputTokens: 333}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *result, 1)
	go func() {
		done <- messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "detached"+directive(b), true, ""), callOpts{ctx: ctx})
	}()
	tag := w.tag("claude")
	if !eventually(10*time.Second, func() bool { return mockCtl.stats(t)[tag].Inflight >= 1 }) {
		cancel()
		t.Fatal("stream never reached upstream")
	}
	time.Sleep(600 * time.Millisecond)
	cancel()
	<-done
	// The upstream needs about 3s to finish; then the row must be final.
	var row map[string]any
	ok := eventually(30*time.Second, func() bool {
		rows := waitUsage(t, w.Key.ID, 1, time.Second)
		if len(rows) == 0 || rows[0].StatusCode == nil {
			return false
		}
		r := rows[0]
		row = map[string]any{"status": *r.StatusCode, "inputTokens": deref(r.InputTokens), "outputTokens": deref(r.OutputTokens)}
		return true
	})
	if !ok {
		t.Fatalf("no final usage row after client abort")
	}
	observe(t, "abortedStreamRow", row)
	if row["inputTokens"] != 777 || row["outputTokens"] != 333 {
		t.Errorf("aborted stream not metered with upstream usage: %v", row)
	}
	checkNoProviderFailure(t, w, "abortedStream")
}

// TestStreamingHedge checks the streaming hedge: when the first
// provider misses its first-byte threshold, CCH starts a second attempt, serves
// the first one to answer, and the losing upstream request ends.
func TestStreamingHedge(t *testing.T) {
	t.Parallel()
	hedge := map[string]any{"first_byte_timeout_streaming_ms": 2000, "max_retry_attempts": 1}
	w := newWorld(t, []providerSpec{
		{Name: "slow", Type: "claude", Priority: 0, Extra: hedge},
		{Name: "fast", Type: "claude", Priority: 1, Extra: hedge},
	}, nil, nil)
	slow := w.tag("slow")
	mockCtl.setBehavior(t, slow, mock.Behavior{TTFBMillis: 20000})
	t.Cleanup(func() { mockCtl.clearBehavior(t, slow) })

	start := time.Now()
	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "hedge me", true, ""))
	elapsed := time.Since(start)
	if res.Status != http.StatusOK || res.lastEvent().Name != "message_stop" {
		t.Fatalf("hedged request: %s", res)
	}
	winner := w.nameByTag(res.mockProvider())
	observe(t, "hedge", map[string]any{"winner": winner, "servedWithin10s": elapsed < 10*time.Second})
	if winner != "fast" {
		t.Errorf("hedge winner %q after %s, want fast", winner, elapsed.Round(time.Millisecond))
	}
	// 0.9.8 lets the losing upstream request finish so it can bill it
	// ("HedgeLoserBilling", system setting bill_hedge_losers). Record whether it
	// was cut early and require that it ends.
	lingerStart := time.Now()
	if !eventually(40*time.Second, func() bool { return mockCtl.stats(t)[slow].Inflight == 0 }) {
		t.Errorf("losing slow attempt still running 40s after the winner finished")
	}
	observe(t, "loserCancelledWithin5s", time.Since(lingerStart) < 5*time.Second)
	rows := requireUsage(t, w.Key.ID, 1, 15*time.Second)
	if len(rows) == 0 || len(rows[0].ProviderChain) < 2 {
		t.Errorf("usage row does not record both hedge attempts: %+v", rows)
	}
}
