package mock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/sse"
)

func newTestServer(t *testing.T) (*Server, *httptest.Server, *httptest.Server) {
	t.Helper()
	s := NewServer(Options{Record: true, RecordBodyLimit: 1 << 20, MaxStall: 5 * time.Second})
	data := httptest.NewServer(s.Data())
	control := httptest.NewServer(s.Control())
	t.Cleanup(func() { data.Close(); control.Close() })
	return s, data, control
}

func post(t *testing.T, url, key, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("x-api-key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readEvents(t *testing.T, r io.Reader) ([]sse.Event, error) {
	t.Helper()
	var out []sse.Event
	rd := sse.NewReader(r)
	for {
		ev, err := rd.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
		out = append(out, ev)
	}
}

func TestAnthropicStreamAndUsage(t *testing.T) {
	_, data, _ := newTestServer(t)
	resp := post(t, data.URL+"/v1/messages", "mock-a",
		`{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"hi MOCKCTL[chunks=5;in=100;out=50]"}]}`)
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-Mock-Provider") != "a" {
		t.Fatalf("status %d provider %q", resp.StatusCode, resp.Header.Get("X-Mock-Provider"))
	}
	events, err := readEvents(t, resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	deltas := 0
	for _, ev := range events {
		if ev.Name == "content_block_delta" {
			deltas++
		}
	}
	if deltas != 5 {
		t.Fatalf("deltas = %d, want 5", deltas)
	}
	last := events[len(events)-1]
	if last.Name != "message_stop" {
		t.Fatalf("last event %q", last.Name)
	}
	var start struct {
		Message struct {
			Usage map[string]int `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal(events[0].Data, &start); err != nil || start.Message.Usage["input_tokens"] != 100 {
		t.Fatalf("message_start usage %v err %v", start.Message.Usage, err)
	}
}

func TestNonStreamFormats(t *testing.T) {
	_, data, _ := newTestServer(t)
	cases := []struct {
		path, body, want string
	}{
		{"/v1/messages", `{"model":"m"}`, `"type":"message"`},
		{"/v1/messages/count_tokens", `{"model":"m"}`, `"input_tokens":11`},
		{"/v1/chat/completions", `{"model":"m"}`, `"object":"chat.completion"`},
		{"/v1/responses", `{"model":"m"}`, `"status":"completed"`},
		{"/v1beta/models/gemini-2.5-pro:generateContent", `{}`, `"modelVersion":"gemini-2.5-pro"`},
		{"/v1beta/models/gemini-2.5-pro:countTokens", `{}`, `"totalTokens":11`},
	}
	for _, c := range cases {
		resp := post(t, data.URL+c.path, "mock-b", c.body)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(b), c.want) {
			t.Errorf("%s: status %d body %s", c.path, resp.StatusCode, b)
		}
	}
	for _, path := range []string{"/v1/models", "/v1beta/models"} {
		resp, err := http.Get(data.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(b), "gemini-2.5-pro") {
			t.Errorf("%s: %s", path, b)
		}
	}
	resp := post(t, data.URL+"/nope", "mock-b", `{}`)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("unknown path status %d", resp.StatusCode)
	}
}

func TestStreamFormatsTerminate(t *testing.T) {
	_, data, _ := newTestServer(t)
	chat := post(t, data.URL+"/v1/chat/completions", "mock-c", `{"model":"gpt-5.1","stream":true}`)
	events, err := readEvents(t, chat.Body)
	chat.Body.Close()
	if err != nil || string(events[len(events)-1].Data) != "[DONE]" {
		t.Fatalf("chat stream end %v err %v", events, err)
	}
	resp := post(t, data.URL+"/v1/responses", "mock-c", `{"model":"gpt-5.1-codex","stream":true}`)
	events, err = readEvents(t, resp.Body)
	resp.Body.Close()
	if err != nil || events[len(events)-1].Name != "response.completed" {
		t.Fatalf("responses stream end err %v", err)
	}
	gem := post(t, data.URL+"/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", "mock-c", `{}`)
	events, err = readEvents(t, gem.Body)
	gem.Body.Close()
	if err != nil || len(events) != defaultChunks || !strings.Contains(string(events[len(events)-1].Data), `"finishReason":"STOP"`) {
		t.Fatalf("gemini sse events %d err %v", len(events), err)
	}
	arr := post(t, data.URL+"/v1beta/models/gemini-2.5-flash:streamGenerateContent", "mock-c", `{}`)
	var chunks []map[string]any
	err = json.NewDecoder(arr.Body).Decode(&chunks)
	arr.Body.Close()
	if err != nil || len(chunks) != defaultChunks {
		t.Fatalf("gemini array chunks %d err %v", len(chunks), err)
	}
}

func TestErrorsAndFailFirst(t *testing.T) {
	_, data, control := newTestServer(t)
	req, _ := http.NewRequest(http.MethodPut, control.URL+"/_mock/behavior/flaky",
		strings.NewReader(`{"status":503,"failFirst":2,"errorMessage":"boom"}`))
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("set behavior: %v", err)
	}
	var statuses []int
	for i := 0; i < 3; i++ {
		resp := post(t, data.URL+"/v1/messages", "mock-flaky", `{"model":"m"}`)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		statuses = append(statuses, resp.StatusCode)
		if resp.StatusCode == 503 && !strings.Contains(string(b), `"api_error"`) {
			t.Fatalf("anthropic error body %s", b)
		}
	}
	if statuses[0] != 503 || statuses[1] != 503 || statuses[2] != 200 {
		t.Fatalf("statuses %v", statuses)
	}
	for path, want := range map[string]string{
		"/v1/chat/completions":                          `"rate_limit_error"`,
		"/v1beta/models/gemini-2.5-pro:generateContent": `"RESOURCE_EXHAUSTED"`,
	} {
		resp := post(t, data.URL+path, "mock-x", `{"model":"m","note":"MOCKCTL[status=429]"}`)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 429 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, b)
		}
	}
}

func TestDropAndStall(t *testing.T) {
	s, data, _ := newTestServer(t)
	resp := post(t, data.URL+"/v1/messages", "mock-d", `{"model":"m","stream":true,"x":"MOCKCTL[chunks=5;drop=2]"}`)
	_, err := readEvents(t, resp.Body)
	resp.Body.Close()
	if err == nil {
		t.Fatal("expected truncated stream error on drop")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, data.URL+"/v1/messages",
		strings.NewReader(`{"model":"m","stream":true,"x":"MOCKCTL[chunks=5;stall=1]"}`))
	req.Header.Set("x-api-key", "mock-s")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil {
		t.Fatal("expected stalled stream to be cut by client timeout")
	}
	deadline := time.Now().Add(2 * time.Second)
	for s.Stats()["s"].Inflight != 0 {
		if time.Now().After(deadline) {
			t.Fatal("stalled request still in flight after client left")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type splitRecorder struct {
	*httptest.ResponseRecorder
	writes []string
}

func (w *splitRecorder) Write(p []byte) (int, error) {
	w.writes = append(w.writes, string(p))
	return w.ResponseRecorder.Write(p)
}

func TestSplitEvents(t *testing.T) {
	w := &splitRecorder{ResponseRecorder: httptest.NewRecorder()}
	rs := responder{w: w, r: httptest.NewRequest("GET", "/", nil), b: Behavior{SplitMillis: 1}}
	if !rs.event("ping", "abc") || len(w.writes) != 2 || strings.HasSuffix(w.writes[0], "\n\n") {
		t.Fatalf("writes: %q", w.writes)
	}
	events, err := readEvents(t, w.Body)
	if err != nil || len(events) != 1 || events[0].Name != "ping" || string(events[0].Data) != `"abc"` {
		t.Fatalf("bad split event %v: %v", events, err)
	}
}

func TestStalledWebSocketDisconnect(t *testing.T) {
	s, data, _ := newTestServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(data.URL, "http")+"/v1/responses",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer mock-stall"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","input":"MOCKCTL[chunks=3;stall=1]"}`)); err != nil {
		t.Fatal(err)
	}
	for {
		_, frame, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(frame), "response.output_text.delta") {
			break
		}
	}
	if s.Stats()["stall"].Inflight != 1 {
		t.Fatal("missing in-flight connection")
	}
	conn.CloseNow()
	for s.Stats()["stall"].Inflight != 0 {
		select {
		case <-ctx.Done():
			t.Fatal("stalled connection not released")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestControlAPI(t *testing.T) {
	_, data, control := newTestServer(t)
	for _, key := range []string{"mock-p1", "mock-p2", "mock-p1"} {
		resp := post(t, data.URL+"/v1/messages", key, `{"model":"claude-haiku-4-5"}`)
		resp.Body.Close()
	}
	resp, err := http.Get(control.URL + "/_mock/requests?provider=p1")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		LastSeq  int64    `json:"lastSeq"`
		Requests []Record `json:"requests"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if len(got.Requests) != 2 || got.LastSeq != 3 || got.Requests[0].Model != "claude-haiku-4-5" {
		t.Fatalf("requests %+v", got)
	}
	if got.Requests[0].Headers["x-api-key"] != "<redacted>" || got.Requests[0].BodySHA256 == "" {
		t.Fatalf("record not redacted or hashed: %+v", got.Requests[0])
	}
	resp, _ = http.Get(control.URL + "/_mock/stats")
	var stats map[string]ProviderStats
	_ = json.NewDecoder(resp.Body).Decode(&stats)
	resp.Body.Close()
	if stats["p1"].Requests != 2 || stats["p2"].Requests != 1 {
		t.Fatalf("stats %+v", stats)
	}
	if resp, err := http.Post(control.URL+"/_mock/reset", "", nil); err != nil || resp.StatusCode != 200 {
		t.Fatal("reset failed")
	}
	resp, _ = http.Get(control.URL + "/_mock/requests")
	_ = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if len(got.Requests) != 0 {
		t.Fatalf("records after reset: %d", len(got.Requests))
	}
}

func TestRecordShortBodyEdges(t *testing.T) {
	const body = `{"model":"m"}`
	for _, limit := range []int{0, len(body) - 1} {
		s := NewServer(Options{Record: true, RecordBodyLimit: limit})
		rec := s.store(Record{}, []byte(body), nil)
		if rec.Body != "" || rec.BodyHead != body || rec.BodyTail != body {
			t.Fatalf("limit %d: unexpected body edges %+v", limit, rec)
		}
	}
}

func TestRecordBodyEdges(t *testing.T) {
	s := NewServer(Options{Record: true, RecordBodyLimit: 16})
	data := httptest.NewServer(s.Data())
	defer data.Close()
	control := httptest.NewServer(s.Control())
	defer control.Close()
	big := `{"model":"m","pad":"` + strings.Repeat("a", 3*bodyEdgeBytes) + `END"}`
	resp := post(t, data.URL+"/v1/messages", "mock-e", big)
	resp.Body.Close()
	resp = post(t, data.URL+"/v1/messages", "mock-e", `{"model":"m"}`)
	resp.Body.Close()
	r, _ := http.Get(control.URL + "/_mock/requests?provider=e")
	var got struct {
		Requests []Record `json:"requests"`
	}
	_ = json.NewDecoder(r.Body).Decode(&got)
	r.Body.Close()
	if len(got.Requests) != 2 {
		t.Fatalf("records %d", len(got.Requests))
	}
	large, small := got.Requests[0], got.Requests[1]
	if large.Body != "" || !strings.HasPrefix(large.BodyHead, `{"model":"m"`) || !strings.HasSuffix(large.BodyTail, `END"}`) || len(large.BodyTail) != bodyEdgeBytes {
		t.Errorf("large record body=%d head=%.20q tail=%.20q", len(large.Body), large.BodyHead, large.BodyTail)
	}
	if small.Body != `{"model":"m"}` || small.BodyHead != "" || small.BodyTail != "" {
		t.Errorf("small record %+v", small)
	}
}

func TestProviderTag(t *testing.T) {
	cases := map[string]func(*http.Request){
		"a":         func(r *http.Request) { r.Header.Set("x-api-key", "mock-a") },
		"b":         func(r *http.Request) { r.Header.Set("Authorization", "Bearer mock-b") },
		"c":         func(r *http.Request) { r.Header.Set("x-goog-api-key", "mock-c") },
		"d":         func(r *http.Request) { q := r.URL.Query(); q.Set("key", "mock-d"); r.URL.RawQuery = q.Encode() },
		"anonymous": func(*http.Request) {},
	}
	for want, set := range cases {
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		set(r)
		if got := ProviderTag(r); got != want {
			t.Errorf("ProviderTag = %q, want %q", got, want)
		}
	}
	if q := redactQuery("alt=sse&key=secret"); q != "alt=sse&key=<redacted>" {
		t.Errorf("redactQuery = %q", q)
	}
}

func TestDirectiveRoundTrip(t *testing.T) {
	b := Behavior{Status: 500, TTFBMillis: 10, Chunks: 4, ChunkBytes: 32, IntervalMillis: 5,
		StallAfter: 2, DropAfter: 3, SplitMillis: 4, InputTokens: 9, OutputTokens: 8, CacheReadTokens: 7, CacheCreateTokens: 6}
	got, ok := ParseDirective([]byte(`{"s":"x ` + FormatDirective(b) + ` y"}`))
	if !ok || got != b {
		t.Fatalf("round trip %+v ok=%v", got, ok)
	}
	if _, ok := ParseDirective([]byte("no directive")); ok {
		t.Fatal("unexpected directive")
	}
	if _, ok := ParseDirective([]byte(DirectivePrefix + "status=1")); ok {
		t.Fatal("unterminated directive accepted")
	}
	merged := Behavior{Chunks: 2}.overlay(Behavior{ErrorMessage: "e", FailFirst: 1}).WithDefaults()
	if merged.Chunks != 2 || merged.ErrorMessage != "e" || merged.ChunkBytes != defaultChunkBytes {
		t.Fatalf("overlay/defaults %+v", merged)
	}
}

func TestResponsesWebSocket(t *testing.T) {
	_, data, _ := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(data.URL, "http") + "/v1/responses"
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer mock-ws"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	for round := 0; round < 2; round++ {
		msg := `{"type":"response.create","model":"gpt-5.1-codex","input":"hi MOCKCTL[chunks=2]"}`
		if round == 1 {
			msg = `{"type":"response.create","response":{"model":"gpt-5.1-codex"},"x":"MOCKCTL[status=500]"}`
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		for {
			_, frame, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var ev struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(frame, &ev)
			if round == 0 && ev.Type == "response.completed" {
				break
			}
			if round == 1 {
				if ev.Type != "error" {
					t.Fatalf("round 1 event %s", frame)
				}
				break
			}
		}
	}
	conn.Close(websocket.StatusNormalClosure, "")
}
