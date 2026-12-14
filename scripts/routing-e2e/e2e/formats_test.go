package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
)

func nativeWorld(t *testing.T) *world {
	return newWorld(t, []providerSpec{
		{Name: "claude", Type: "claude"},
		{Name: "codex", Type: "codex"},
		{Name: "openai", Type: "openai-compatible"},
		{Name: "gemini", Type: "gemini"},
	}, nil, nil)
}

// TestNativeFormats sends every client format, streaming and not, and checks
// it reaches the provider type CCH admits natively with a well-formed reply.
func TestNativeFormats(t *testing.T) {
	t.Parallel()
	w := nativeWorld(t)
	key := w.Key.Secret

	cases := []struct {
		name, path, provider string
		body                 any
		stream               bool
		lastEvent            string // expected final SSE event name or data
	}{
		{"messages", "/v1/messages", "claude", anthropicBody("claude-sonnet-4-5", "formats messages", false, ""), false, ""},
		{"messages-stream", "/v1/messages", "claude", anthropicBody("claude-sonnet-4-5", "formats messages stream", true, ""), true, "message_stop"},
		{"chat", "/v1/chat/completions", "openai", chatBody("gpt-5.1", "formats chat", false), false, ""},
		{"chat-stream", "/v1/chat/completions", "openai", chatBody("gpt-5.1", "formats chat stream", true), true, "[DONE]"},
		{"responses", "/v1/responses", "codex", responsesBody("gpt-5.1-codex", "formats responses", false, ""), false, ""},
		{"responses-stream", "/v1/responses", "codex", responsesBody("gpt-5.1-codex", "formats responses stream", true, ""), true, "response.completed"},
		{"gemini", "/v1beta/models/gemini-2.5-pro:generateContent", "gemini", geminiBody("formats gemini"), false, ""},
		{"gemini-stream", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", "gemini", geminiBody("formats gemini stream"), true, ""},
	}
	for _, c := range cases {
		res := call(t, c.path, key, c.body)
		if res.Status != http.StatusOK || res.StreamErr != nil {
			t.Errorf("%s: %s", c.name, res)
			continue
		}
		if got := w.nameByTag(res.mockProvider()); got != c.provider {
			t.Errorf("%s: served by %q (%s), want %s", c.name, got, res.mockProvider(), c.provider)
		}
		if c.stream {
			if len(res.Events) == 0 {
				t.Errorf("%s: no SSE events", c.name)
				continue
			}
			last := res.lastEvent()
			if c.lastEvent != "" && last.Name != c.lastEvent && string(last.Data) != c.lastEvent {
				t.Errorf("%s: last event %q data %.120s, want %s", c.name, last.Name, last.Data, c.lastEvent)
			}
		} else if !json.Valid(res.Body) {
			t.Errorf("%s: invalid JSON body %.200s", c.name, res.Body)
		}
	}

	ct := call(t, "/v1/messages/count_tokens", key, map[string]any{
		"model": "claude-sonnet-4-5", "messages": []any{map[string]any{"role": "user", "content": "count me"}},
	})
	if ct.Status != http.StatusOK || !strings.Contains(string(ct.Body), "input_tokens") {
		t.Errorf("count_tokens: %s", ct)
	}

	req, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("models: status %d", resp.StatusCode)
	}
}

// The baseline image predates the persistent preference. Exercise the actual
// upstream wire format and ensure a failed attempt cannot affect the next one.
func TestCodexPersistentOverride(t *testing.T) {
	if !candidate {
		t.Skip("persistent override requires the candidate image")
	}
	t.Parallel()
	w := newWorld(t, []providerSpec{
		{Name: "primary", Type: "codex", Extra: map[string]any{
			"codex_reasoning_effort_preference": "persistent",
			"codex_service_tier_preference":     "priority",
			"max_retry_attempts":                1,
		}},
		{Name: "backup", Type: "codex", Priority: 1},
	}, nil, nil)
	mockCtl.setBehavior(t, w.tag("primary"), mock.Behavior{Status: 500, ErrorMessage: "primary down"})
	t.Cleanup(func() { mockCtl.clearBehavior(t, w.tag("primary")) })
	body := responsesBody("gpt-5.1-codex", "persistent failover", false, "")
	body["reasoning"] = map[string]any{"effort": "high", "summary": "auto"}
	body["tools"] = []any{map[string]any{"type": "function", "name": "lookup"}}
	res := call(t, "/v1/responses", w.Key.Secret, body)
	if res.Status != http.StatusOK || res.mockProvider() != w.tag("backup") {
		t.Fatalf("expected failover to backup: %s", res)
	}
	for _, name := range []string{"primary", "backup"} {
		records := mockCtl.requests(t, w.tag(name))
		if len(records) != 1 {
			t.Fatalf("%s saw %d attempts, want 1", name, len(records))
		}
		var sent struct {
			Reasoning struct {
				Effort       string
				Summary      string
				Experimental *struct{ Persistent struct{ Deadline string } }
			}
			ServiceTier string `json:"service_tier"`
			Tools       []struct{ Type, Name string }
		}
		if err := json.Unmarshal([]byte(records[0].Body), &sent); err != nil {
			t.Fatalf("%s: decode upstream request: %v", name, err)
		}
		if sent.Reasoning.Summary != "auto" || len(sent.Tools) == 0 || sent.Tools[0].Name != "lookup" {
			t.Fatalf("%s lost the original summary or tool: %+v", name, sent)
		}
		if name == "primary" {
			if sent.Reasoning.Effort != "" || sent.Reasoning.Experimental == nil ||
				sent.Reasoning.Experimental.Persistent.Deadline != "24h" || sent.ServiceTier != "priority" ||
				len(sent.Tools) != 2 || sent.Tools[1].Type != "clock" {
				t.Errorf("wrong persistent request: %+v", sent)
			}
		} else if sent.Reasoning.Effort != "high" || sent.Reasoning.Experimental != nil ||
			sent.ServiceTier != "" || len(sent.Tools) != 1 {
			t.Errorf("primary overrides leaked to backup: %+v", sent)
		}
	}
	rows := requireUsage(t, w.Key.ID, 1, 15*time.Second)
	for _, setting := range rows[0].SpecialSettings {
		if setting.Type == "provider_parameter_override" || setting.EffectivePriority {
			t.Errorf("failed provider overrode the winner's audit: %+v", setting)
		}
	}
}

// TestNativeOnlyAdmission checks that a client format never reaches a provider
// of another wire format (CCH has no automatic cross-format routing).
func TestNativeOnlyAdmission(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	for _, c := range []struct {
		path string
		body any
	}{
		{"/v1/chat/completions", chatBody("gpt-5.1", "cross format chat", false)},
		{"/v1/responses", responsesBody("gpt-5.1-codex", "cross format responses", false, "")},
		{"/v1beta/models/gemini-2.5-pro:generateContent", geminiBody("cross format gemini")},
	} {
		res := call(t, c.path, w.Key.Secret, c.body)
		if res.Status != http.StatusServiceUnavailable {
			t.Errorf("%s: %s, want 503", c.path, res)
		}
	}
	if n := len(mockCtl.requests(t, w.tag("claude"))); n != 0 {
		t.Errorf("claude provider received %d cross-format requests", n)
	}
}

// TestResponsesWebSocket drives persistent turns of /v1/responses over one
// WebSocket connection (each chained with previous_response_id) and checks
// that every turn reaches the upstream and is metered with its own usage.
func TestResponsesWebSocket(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "codex", Type: "codex"}}, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/v1/responses"
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: httpClient,
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + w.Key.Secret},
			"User-Agent":    []string{"routing-e2e/1.0"},
		},
	})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dial: %v (status %d)", err, status)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 << 20)

	// Four chained turns: with several Node workers, a gateway that loses
	// per-connection affinity breaks the chain with high probability.
	turns := []mock.Behavior{
		{Chunks: 4, InputTokens: 321, OutputTokens: 45},
		{Chunks: 6, InputTokens: 654, OutputTokens: 78},
		{Chunks: 3, InputTokens: 987, OutputTokens: 12},
		{Chunks: 5, InputTokens: 246, OutputTokens: 35},
	}
	previousID := ""
	for i, b := range turns {
		create := responsesBody("gpt-5.1-codex", fmt.Sprintf("websocket turn %d%s", i, directive(b)), true, "")
		delete(create, "stream")
		create["type"] = "response.create"
		if previousID != "" {
			create["previous_response_id"] = previousID
		}
		frame, _ := json.Marshal(create)
		if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
			t.Fatalf("turn %d write: %v", i, err)
		}
		deltas := 0
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("turn %d read: %v (deltas %d)", i, err, deltas)
			}
			var ev struct {
				Type     string `json:"type"`
				Response struct {
					ID    string `json:"id"`
					Usage struct {
						InputTokens  int `json:"input_tokens"`
						OutputTokens int `json:"output_tokens"`
					} `json:"usage"`
				} `json:"response"`
			}
			_ = json.Unmarshal(data, &ev)
			if ev.Type == "response.output_text.delta" {
				deltas++
			}
			if ev.Type == "error" {
				t.Fatalf("turn %d error event: %s", i, data)
			}
			if ev.Type == "response.completed" {
				previousID = ev.Response.ID
				if ev.Response.Usage.InputTokens != b.InputTokens || ev.Response.Usage.OutputTokens != b.OutputTokens {
					t.Errorf("turn %d client usage %+v, want in=%d out=%d", i, ev.Response.Usage, b.InputTokens, b.OutputTokens)
				}
				break
			}
		}
		if deltas != b.Chunks {
			t.Errorf("turn %d deltas = %d, want %d", i, deltas, b.Chunks)
		}
		if previousID == "" {
			t.Fatalf("turn %d completed without a response id", i)
		}
	}
	conn.Close(websocket.StatusNormalClosure, "")

	recs := mockCtl.requests(t, w.tag("codex"))
	if len(recs) != len(turns) {
		t.Errorf("codex provider saw %d turns, want %d", len(recs), len(turns))
	}
	upstreamTransport := "http"
	if len(recs) > 0 && recs[0].Method == "WS" {
		upstreamTransport = "websocket"
	}
	observe(t, "upstreamTransport", upstreamTransport)

	rows := requireUsage(t, w.Key.ID, len(turns), 20*time.Second)
	metered := map[[2]int]bool{}
	for _, r := range rows {
		if r.StatusCode == nil || *r.StatusCode != http.StatusOK {
			t.Errorf("usage row %d status %v", r.ID, r.StatusCode)
			continue
		}
		if r.InputTokens != nil && r.OutputTokens != nil {
			metered[[2]int{*r.InputTokens, *r.OutputTokens}] = true
		}
	}
	for i, b := range turns {
		if !metered[[2]int{b.InputTokens, b.OutputTokens}] {
			t.Errorf("turn %d not metered with in=%d out=%d (rows %d)", i, b.InputTokens, b.OutputTokens, len(rows))
		}
	}
}

// TestLargeAndCompressedBodies covers big request bodies, the body cap and
// gzip-encoded requests.
func TestLargeAndCompressedBodies(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	key := w.Key.Secret

	big := strings.Repeat("large body e2e ", (20<<20)/15)
	res := messages(t, key, anthropicBody("claude-sonnet-4-5", big, true, ""))
	if res.Status != http.StatusOK || res.lastEvent().Name != "message_stop" {
		t.Fatalf("20 MiB body: %s", res)
	}
	recs := mockCtl.requests(t, w.tag("claude"))
	if len(recs) != 1 || recs[0].BodyBytes < len(big) {
		t.Fatalf("upstream body size: %+v", recs)
	}

	// 0.9.8 has no fixed raw-body cap at 101 MiB; record what happens so the
	// candidate can be compared, and require that it is either served intact
	// or rejected before upstream.
	huge := strings.Repeat("x", 101<<20)
	// Supply metadata up front so automatic user_id injection is a no-op.
	payload, err := json.Marshal(anthropicBody("claude-sonnet-4-5", huge, false, newSessionID()))
	if err != nil {
		t.Fatal(err)
	}
	res = messages(t, key, nil, callOpts{raw: payload})
	recs = mockCtl.requests(t, w.tag("claude"))
	upstream := len(recs) - 1
	observe(t, "body101MiB", map[string]any{"status": res.Status, "reachedUpstream": upstream == 1})
	switch {
	case res.Status == http.StatusOK && upstream == 1:
		if recs[1].BodyBytes != len(payload) || recs[1].BodySHA256 != fmt.Sprintf("%x", sha256.Sum256(payload)) {
			t.Errorf("upstream body differs from sent 101 MiB request, received %d of %d bytes", recs[1].BodyBytes, len(payload))
		}
	case res.Status == http.StatusRequestEntityTooLarge && upstream == 0:
	default:
		t.Errorf("101 MiB body: %s, upstream requests %d", res, upstream)
	}

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	plain, _ := json.Marshal(anthropicBody("claude-sonnet-4-5", "gzip encoded body", false, ""))
	_, _ = zw.Write(plain)
	_ = zw.Close()
	res = messages(t, key, nil, callOpts{raw: gz.Bytes(), headers: http.Header{"Content-Encoding": []string{"gzip"}}})
	if res.Status != http.StatusOK {
		t.Fatalf("gzip body: %s", res)
	}
	recs = mockCtl.requests(t, w.tag("claude"))
	if last := recs[len(recs)-1]; !strings.Contains(last.Body, "gzip encoded body") {
		t.Errorf("gzip body not decoded upstream: %.300s", last.Body)
	}
}

// Gemini schemas and function arguments are user data, including underscore
// names. The same compact JSON should reach the upstream on either body path.
func TestGeminiPreservesSchemaFields(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "gemini", Type: "gemini"}}, nil, nil)
	for i, size := range []int{32, 6 << 20} {
		payload := []byte(`{"contents":[{"parts":[{"functionCall":{"name":"lookup","args":{"_id":"item"}}},{"text":"` + strings.Repeat("a", size) + `"}]}],"generationConfig":{"responseSchema":{"type":"OBJECT","properties":{"_id":{"type":"STRING"}},"required":["_id"]}},"tools":[{"functionDeclarations":[{"name":"lookup","parameters":{"type":"OBJECT","properties":{"_id":{"type":"STRING"}},"required":["_id"]}}]}]}`)
		res := call(t, "/v1beta/models/gemini-2.5-pro:generateContent", w.Key.Secret, nil, callOpts{raw: payload})
		if res.Status != http.StatusOK {
			t.Fatalf("Gemini size %d: %s", size, res)
		}
		records := mockCtl.requests(t, w.tag("gemini"))
		if len(records) != i+1 {
			t.Fatalf("got %d Gemini requests, want %d", len(records), i+1)
		}
		if records[i].BodySHA256 != fmt.Sprintf("%x", sha256.Sum256(payload)) {
			t.Errorf("Gemini size %d changed: sent %d bytes, received %d", size, len(payload), records[i].BodyBytes)
		}
	}
}
