package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// inlineBodyLimit is the decoded request size up to which the candidate
// gateway passes bodies inline instead of by reference. The boundary tests
// probe both sides; on a gateway without such a split they still check that
// policies apply regardless of body size.
const inlineBodyLimit = 128 << 10

// sizedAnthropicBody returns an Anthropic Messages JSON body of exactly size
// bytes whose user text ends with tail.
func sizedAnthropicBody(t *testing.T, size int, tail string) []byte {
	t.Helper()
	build := func(pad int) []byte {
		data, err := json.Marshal(anthropicBody("claude-sonnet-4-5", strings.Repeat("a", pad)+" "+tail, false, ""))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	overhead := len(build(0))
	if size < overhead {
		t.Fatalf("size %d below fixed overhead %d", size, overhead)
	}
	data := build(size - overhead)
	if len(data) != size {
		t.Fatalf("built %d bytes, want %d", len(data), size)
	}
	return data
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestBodySizeBoundaryPolicies checks that sensitive words and body request
// filters apply to text at the very end of bodies just below, at and above the
// inline size limit, plain and gzip-encoded (small on the wire, large decoded).
func TestBodySizeBoundaryPolicies(t *testing.T) {
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	ctx := ctxT(t)
	word := "boundaryword" + runID
	wordID, err := api.Create(ctx, "/api/v1/sensitive-words", map[string]any{"word": word, "matchType": "contains", "description": "routing e2e boundary"})
	if err != nil {
		t.Fatalf("create sensitive word: %v", err)
	}
	t.Cleanup(func() { _ = api.Delete(context.Background(), fmt.Sprintf("/api/v1/sensitive-words/%d", wordID)) })
	marker := "BOUNDARYMARK" + runID
	filterID, err := api.Create(ctx, "/api/v1/request-filters", map[string]any{
		"name": uniq("boundary"), "scope": "body", "action": "text_replace", "matchType": "contains",
		"target": marker, "replacement": "BOUNDARYDONE" + runID, "priority": 1, "isEnabled": true,
		"bindingType": "groups", "groupTags": []any{w.Group},
	})
	if err != nil {
		t.Fatalf("create filter: %v", err)
	}
	t.Cleanup(func() { _ = api.Delete(context.Background(), fmt.Sprintf("/api/v1/request-filters/%d", filterID)) })
	waitConfig()

	tag := w.tag("claude")
	for _, size := range []int{inlineBodyLimit - 1, inlineBodyLimit, inlineBodyLimit + 1, 4 * inlineBodyLimit} {
		for _, gz := range []bool{false, true} {
			name := fmt.Sprintf("size=%d gzip=%v", size, gz)
			send := func(tail string) *result {
				body := sizedAnthropicBody(t, size, tail)
				opts := callOpts{raw: body}
				if gz {
					opts = callOpts{raw: gzipBytes(t, body), headers: http.Header{"Content-Encoding": []string{"gzip"}}}
				}
				return messages(t, w.Key.Secret, nil, opts)
			}

			before := len(mockCtl.requests(t, tag))
			blocked := send("please say " + word)
			if blocked.Status < 400 || blocked.Status >= 500 {
				t.Errorf("%s: tail sensitive word not blocked: %s", name, blocked)
			}
			if n := len(mockCtl.requests(t, tag)); n != before {
				t.Errorf("%s: blocked request reached upstream", name)
			}

			filtered := send("text with " + marker)
			if filtered.Status != http.StatusOK {
				t.Errorf("%s: filtered request: %s", name, filtered)
				continue
			}
			recs := mockCtl.requests(t, tag)
			last := recs[len(recs)-1]
			upstream := last.Body + last.BodyTail
			if strings.Contains(upstream, marker) || !strings.Contains(upstream, "BOUNDARYDONE"+runID) {
				t.Errorf("%s: tail body filter not applied upstream (upstream %d bytes): ...%.120q", name, last.BodyBytes, tailOf(upstream, 120))
			}
		}
	}
}

func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// reservedHeaders are internal marker names a client must not be able to set.
// Extend with any marker a new gateway version introduces. Every value carries
// "forged" so leaks are recognizable upstream.
var reservedHeaders = map[string]string{
	"X-Cch-Internal-Secret":      "forged-secret",
	"X-Cch-Responses-Ws-Forward": "forged-1",
	"X-Cch-Client-Transport":     "forged-websocket",
	"X-Cch-Responses-Ws-Session": "forged-session",
}

// routingMarkers are internal headers of the Go data plane added in 0.10.0.
// Older versions do not know them (and forward them like any public x-cch-*
// header), so they are only asserted on versions that reserve them.
var routingMarkers = []string{
	"X-Cch-Routing-Body",
	"X-Cch-Routing-Stream",
	"X-Cch-Routing-Audit",
	"X-Cch-Routing-Transport-Error",
	"X-Cch-Metadata-Bytes",
}

// activeReservedHeaders returns the reserved headers for the stack's version.
func activeReservedHeaders() map[string]string {
	out := map[string]string{}
	for k, v := range reservedHeaders {
		out[k] = v
	}
	if candidate {
		for _, name := range routingMarkers {
			out[name] = "forged-" + strings.ToLower(name)
		}
	}
	return out
}

// unknownCchHeader is not reserved by any CCH version; 0.9.8 forwards such
// client headers upstream unchanged, which is recorded as an observation.
const unknownCchHeader = "X-Cch-Routing-E2e-Probe"

func reservedHeaderLeaks(headers map[string]string) []string {
	var leaked []string
	for name := range activeReservedHeaders() {
		if v, ok := headers[strings.ToLower(name)]; ok && strings.Contains(v, "forged") {
			leaked = append(leaked, strings.ToLower(name))
		}
	}
	return leaked
}

// TestReservedHeaderForgery sends internal marker headers from the client on
// HTTP and WebSocket requests. They must not change behavior and must not be
// forwarded upstream.
func TestReservedHeaderForgery(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}, {Name: "codex", Type: "codex"}}, nil, nil)
	forged := http.Header{}
	for k, v := range activeReservedHeaders() {
		forged.Set(k, v)
	}
	forged.Set(unknownCchHeader, "forged-probe")

	res := messages(t, w.Key.Secret, anthropicBody("claude-sonnet-4-5", "forged headers", true, ""), callOpts{headers: forged})
	observe(t, "httpStatus", res.Status)
	if res.Status != http.StatusOK || res.lastEvent().Name != "message_stop" {
		t.Errorf("request with forged internal headers: %s", res)
	}
	resp := call(t, "/v1/responses", w.Key.Secret, responsesBody("gpt-5.1-codex", "forged headers responses", false, ""), callOpts{headers: forged})
	observe(t, "responsesHttpStatus", resp.Status)
	if resp.Status != http.StatusOK || !json.Valid(resp.Body) {
		t.Errorf("responses request with forged internal headers: %s", resp)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	wsHeaders := forged.Clone()
	wsHeaders.Set("Authorization", "Bearer "+w.Key.Secret)
	wsHeaders.Set("User-Agent", "routing-e2e/1.0")
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(baseURL, "http")+"/v1/responses",
		&websocket.DialOptions{HTTPClient: httpClient, HTTPHeader: wsHeaders})
	wsOutcome := "dial_failed"
	if err == nil {
		create := responsesBody("gpt-5.1-codex", "forged headers ws", true, "")
		delete(create, "stream")
		create["type"] = "response.create"
		frame, _ := json.Marshal(create)
		wsOutcome = "no_completion"
		if conn.Write(ctx, websocket.MessageText, frame) == nil {
			for {
				_, data, err := conn.Read(ctx)
				if err != nil {
					break
				}
				if strings.Contains(string(data), `"response.completed"`) {
					wsOutcome = "completed"
					break
				}
				if strings.Contains(string(data), `"type":"error"`) {
					wsOutcome = "error_event"
					break
				}
			}
		}
		conn.Close(websocket.StatusNormalClosure, "")
	}
	observe(t, "wsOutcome", wsOutcome)
	if candidate && wsOutcome != "completed" {
		t.Errorf("WebSocket request failed: %s", wsOutcome)
	}

	probeForwarded := false
	for _, name := range []string{"claude", "codex"} {
		for _, rec := range mockCtl.requests(t, w.tag(name)) {
			if leaked := reservedHeaderLeaks(rec.Headers); len(leaked) > 0 {
				t.Errorf("%s upstream request %d received forged internal headers %v", name, rec.Seq, leaked)
			}
			if _, ok := rec.Headers[strings.ToLower(unknownCchHeader)]; ok {
				probeForwarded = true
			}
		}
	}
	observe(t, "unknownCchHeaderForwardedUpstream", probeForwarded)
}
