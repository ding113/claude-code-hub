package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/cchapi"
	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/mock"
	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/sse"
)

// ---------- mock control ----------

type mockControl struct {
	base   string
	client *http.Client
}

func newMockControl(base string) *mockControl {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &mockControl{base: base, client: &http.Client{Transport: transport, Timeout: 30 * time.Second}}
}

func (m *mockControl) do(t *testing.T, method, path string, body any, out any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		rd = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, m.base+path, rd)
	resp, err := m.client.Do(req)
	if err != nil {
		t.Fatalf("mock control %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("mock control %s %s: %d %s", method, path, resp.StatusCode, b)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("mock control decode: %v", err)
		}
	}
}

func (m *mockControl) setBehavior(t *testing.T, tag string, b mock.Behavior) {
	t.Helper()
	m.do(t, http.MethodPut, "/_mock/behavior/"+url.PathEscape(tag), b, nil)
}

func (m *mockControl) clearBehavior(t *testing.T, tag string) {
	t.Helper()
	m.do(t, http.MethodDelete, "/_mock/behavior/"+url.PathEscape(tag), nil, nil)
}

func (m *mockControl) requests(t *testing.T, tag string) []mock.Record {
	t.Helper()
	var out struct {
		Requests []mock.Record `json:"requests"`
	}
	m.do(t, http.MethodGet, "/_mock/requests?provider="+url.QueryEscape(tag), nil, &out)
	return out.Requests
}

func (m *mockControl) stats(t *testing.T) map[string]mock.ProviderStats {
	t.Helper()
	var out map[string]mock.ProviderStats
	m.do(t, http.MethodGet, "/_mock/stats", nil, &out)
	return out
}

// ---------- seeded worlds ----------

var nameSeq atomic.Int64

func uniq(prefix string) string {
	return fmt.Sprintf("%s-%s-%d", runID, prefix, nameSeq.Add(1))
}

// providerSpec describes one provider of a world. Its mock tag (and API key
// suffix) is unique per run, so mock assertions never see other tests.
type providerSpec struct {
	Name     string
	Type     string // claude | codex | openai-compatible | gemini
	Priority int
	Weight   int
	Extra    map[string]any
}

type world struct {
	Group     string
	Providers map[string]cchapi.Provider // by spec name
	Tags      map[string]string          // spec name -> mock tag
	UserID    int
	Key       cchapi.Key
}

// tag returns the mock tag of a provider by spec name.
func (w *world) tag(name string) string { return w.Tags[name] }

// providerByTag maps a mock tag back to the spec name.
func (w *world) nameByTag(tag string) string {
	for name, t := range w.Tags {
		if t == tag {
			return name
		}
	}
	return ""
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// worldOpts tunes newWorld.
type worldOpts struct {
	// persist keeps providers enabled after the test (upgrade phases span runs).
	persist bool
}

// newWorld creates providers in a fresh provider group plus one user and key
// bound to that group. userExtra and keyExtra are merged into the specs.
func newWorld(t *testing.T, providers []providerSpec, userExtra, keyExtra map[string]any, opts ...worldOpts) *world {
	t.Helper()
	var o worldOpts
	if len(opts) > 0 {
		o = opts[0]
	}
	ctx := ctxT(t)
	w := &world{
		Group:     uniq("g"),
		Providers: map[string]cchapi.Provider{},
		Tags:      map[string]string{},
	}
	for _, ps := range providers {
		tag := uniq(ps.Name)
		weight := ps.Weight
		if weight == 0 {
			weight = 1
		}
		spec := map[string]any{
			"name":            tag,
			"url":             mockUpstream,
			"key":             "mock-" + tag,
			"provider_type":   ps.Type,
			"priority":        ps.Priority,
			"weight":          weight,
			"cost_multiplier": 1,
			"group_tag":       w.Group,
		}
		for k, v := range ps.Extra {
			spec[k] = v
		}
		p, err := api.CreateProvider(ctx, spec)
		if err != nil {
			t.Fatalf("create provider %s: %v", ps.Name, err)
		}
		w.Providers[ps.Name] = p
		w.Tags[ps.Name] = tag
		id := p.ID
		if o.persist {
			continue
		}
		t.Cleanup(func() {
			// Disable rather than delete so usage rows keep resolving names.
			_ = api.PatchProvider(context.Background(), id, map[string]any{"is_enabled": false})
		})
	}
	user := map[string]any{"name": uniq("u"), "rpm": 10000, "providerGroup": w.Group}
	for k, v := range userExtra {
		user[k] = v
	}
	uid, err := api.CreateUser(ctx, user)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	w.UserID = uid
	key := map[string]any{"name": uniq("k"), "providerGroup": w.Group}
	for k, v := range keyExtra {
		key[k] = v
	}
	w.Key, err = api.CreateKey(ctx, uid, key)
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	return w
}

// ---------- request bodies ----------

func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// claudeUserID renders the Claude Code metadata.user_id that CCH parses for
// the client session id.
func claudeUserID(session string) string {
	return "user_" + strings.Repeat("ab", 32) + "_account__session_" + session
}

func anthropicBody(model, text string, stream bool, session string) map[string]any {
	body := map[string]any{
		"model":      model,
		"max_tokens": 256,
		"stream":     stream,
		"messages":   []any{map[string]any{"role": "user", "content": text}},
	}
	if session != "" {
		body["metadata"] = map[string]any{"user_id": claudeUserID(session)}
	}
	return body
}

func chatBody(model, text string, stream bool) map[string]any {
	body := map[string]any{
		"model":    model,
		"stream":   stream,
		"messages": []any{map[string]any{"role": "user", "content": text}},
	}
	if stream {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	return body
}

func responsesBody(model, text string, stream bool, session string) map[string]any {
	body := map[string]any{
		"model":  model,
		"stream": stream,
		"input": []any{map[string]any{
			"type": "message", "role": "user",
			"content": []any{map[string]any{"type": "input_text", "text": text}},
		}},
	}
	if session != "" {
		body["prompt_cache_key"] = session
	}
	return body
}

func geminiBody(text string) map[string]any {
	return map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": text}}}},
	}
}

// directive embeds a mock behavior override in request text.
func directive(b mock.Behavior) string { return " " + mock.FormatDirective(b) }

// ---------- proxy calls ----------

type result struct {
	Status    int
	Header    http.Header
	Body      []byte
	Events    []sse.Event
	StreamErr error
	TTFB      time.Duration
	Elapsed   time.Duration
}

func (r *result) String() string {
	return fmt.Sprintf("status=%d body=%.400s streamErr=%v events=%d", r.Status, r.Body, r.StreamErr, len(r.Events))
}

// lastEvent returns the last SSE event or a zero event.
func (r *result) lastEvent() sse.Event {
	if len(r.Events) == 0 {
		return sse.Event{}
	}
	return r.Events[len(r.Events)-1]
}

func (r *result) mockProvider() string { return r.Header.Get("X-Mock-Provider") }

type callOpts struct {
	headers http.Header
	ctx     context.Context
	raw     []byte // send this body instead of JSON-encoding the body argument
}

func authHeaders(path, key string) http.Header {
	h := http.Header{}
	switch {
	case strings.HasPrefix(path, "/v1beta/"):
		h.Set("x-goog-api-key", key)
	case strings.HasPrefix(path, "/v1/messages"):
		h.Set("x-api-key", key)
		h.Set("anthropic-version", "2023-06-01")
	default:
		h.Set("Authorization", "Bearer "+key)
	}
	h.Set("User-Agent", "routing-e2e/1.0")
	return h
}

// call sends one proxy request. Streaming responses (text/event-stream) are
// read to the end as SSE events; other bodies are read fully.
func call(t *testing.T, path, key string, body any, opts ...callOpts) *result {
	t.Helper()
	var o callOpts
	if len(opts) > 0 {
		o = opts[0]
	}
	ctx := o.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	data := o.raw
	if data == nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = authHeaders(path, key)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range o.headers {
		req.Header[k] = v
	}
	start := time.Now()
	resp, err := httpClient.Do(req)
	res := &result{}
	if err != nil {
		res.StreamErr = err
		res.Elapsed = time.Since(start)
		return res
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode
	res.Header = resp.Header
	res.TTFB = time.Since(start)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		rd := sse.NewReader(resp.Body)
		for {
			ev, err := rd.Next()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					res.StreamErr = err
				}
				break
			}
			res.Events = append(res.Events, ev)
		}
	} else {
		res.Body, res.StreamErr = io.ReadAll(resp.Body)
	}
	res.Elapsed = time.Since(start)
	return res
}

func messages(t *testing.T, key string, body any, opts ...callOpts) *result {
	return call(t, "/v1/messages", key, body, opts...)
}

// errorType extracts error.type and error.code from a JSON error body.
func errorInfo(body []byte) (typ, code string) {
	var e struct {
		Error struct {
			Type string `json:"type"`
			Code any    `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	if s, ok := e.Error.Code.(string); ok {
		code = s
	}
	return e.Error.Type, code
}

// ---------- usage logs ----------

// waitUsage polls usage logs for a key until at least n rows exist with a
// final status, or the timeout passes.
func waitUsage(t *testing.T, keyID int, n int, timeout time.Duration) []cchapi.UsageLog {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var rows []cchapi.UsageLog
	for {
		var err error
		rows, err = api.UsageLogs(context.Background(), map[string]string{"keyId": strconv.Itoa(keyID)})
		if err != nil {
			t.Fatalf("usage logs: %v", err)
		}
		final := 0
		for _, r := range rows {
			if r.StatusCode != nil {
				final++
			}
		}
		if final >= n || time.Now().After(deadline) {
			return rows
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// eventually polls cond until it returns true or the timeout passes.
func eventually(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// countByTag counts mock-observed requests per spec name of w since a point.
func countByTag(t *testing.T, w *world) map[string]int {
	t.Helper()
	out := map[string]int{}
	for name, tag := range w.Tags {
		out[name] = len(mockCtl.requests(t, tag))
	}
	return out
}

func requireUsage(t *testing.T, keyID, want int, timeout time.Duration) []cchapi.UsageLog {
	t.Helper()
	rows := waitUsage(t, keyID, want, timeout)
	if n := finalRows(rows); n < want {
		t.Fatalf("only %d/%d usage rows finalized in %s", n, want, timeout)
	}
	return rows
}
