package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ding113/claude-code-hub/scripts/routing-e2e/internal/cchapi"
)

var (
	volatileIDs  = regexp.MustCompile(`(msg_mock_|chatcmpl-mock-|resp_mock_|mock-)[0-9]+`)
	volatileUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	volatileUser = regexp.MustCompile(`user_[0-9a-f]{64}_account__session_`)
	volatileTime = regexp.MustCompile(`"(created|created_at)":\s*[0-9]+`)
)

// normalizeArtifactString removes run-specific values from stored text.
func normalizeArtifactString(s, tag string) string {
	s = strings.ReplaceAll(s, tag, "<TAG>")
	s = strings.ReplaceAll(s, runID, "<RUN>")
	s = volatileIDs.ReplaceAllString(s, "${1}<N>")
	s = volatileUser.ReplaceAllString(s, "user_<HEX>_account__session_")
	s = volatileUUID.ReplaceAllString(s, "<UUID>")
	s = volatileTime.ReplaceAllString(s, `"$1":0`)
	return s
}

// normalizeArtifact rewrites volatile values in a decoded JSON tree. Strings
// that themselves hold JSON (the stored response) are decoded and normalized
// too, so key order does not matter.
func normalizeArtifact(v any, tag string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if k == "created" || k == "created_at" {
				out[k] = 0
				continue
			}
			out[k] = normalizeArtifact(val, tag)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeArtifact(val, tag)
		}
		return out
	case string:
		trimmed := strings.TrimSpace(x)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var inner any
			if json.Unmarshal([]byte(trimmed), &inner) == nil {
				return map[string]any{"$json": normalizeArtifact(inner, tag)}
			}
		}
		return normalizeArtifactString(x, tag)
	}
	return v
}

func normalizedArtifactJSON(t *testing.T, raw json.RawMessage, tag string) string {
	t.Helper()
	if len(raw) == 0 || string(raw) == "null" {
		return "null"
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "unparseable"
	}
	out, _ := json.Marshal(normalizeArtifact(v, tag))
	const limit = 4096
	if len(out) > limit {
		return string(out[:limit]) + "...(truncated)"
	}
	return string(out)
}

// TestSessionArtifactParity stores debug artifacts for representative
// requests (small and medium bodies, streaming and not) and records their
// normalized content for comparison across versions. With the default
// STORE_SESSION_MESSAGES=false the stored system prompt and messages must not
// contain prompt text. (0.9.8 keeps tool descriptions and streamed response
// text unredacted; both are recorded as observations.)
func TestSessionArtifactParity(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []providerSpec{{Name: "claude", Type: "claude"}}, nil, nil)
	tag := w.tag("claude")
	secret := "SECRETPROMPT" + runID
	medium := strings.Repeat("m", 200<<10)

	build := func(stream bool, pad string) map[string]any {
		return map[string]any{
			"model":      "claude-sonnet-4-5",
			"max_tokens": 256,
			"stream":     stream,
			"system":     "system " + secret,
			"metadata":   map[string]any{"user_id": claudeUserID(newSessionID())},
			"tools": []any{map[string]any{
				"name": "lookup", "description": "tool " + secret,
				"input_schema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
			}},
			"messages": []any{
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "first " + secret + pad},
				}},
				map[string]any{"role": "assistant", "content": "answer " + secret},
				map[string]any{"role": "user", "content": "second " + secret},
			},
		}
	}
	cases := []struct {
		name   string
		stream bool
		pad    string
	}{
		{"small", false, ""},
		{"small-stream", true, ""},
		{"medium", false, medium},
		{"medium-stream", true, medium},
	}
	for _, c := range cases {
		res := messages(t, w.Key.Secret, build(c.stream, c.pad))
		if res.Status != http.StatusOK {
			t.Fatalf("%s: %s", c.name, res)
		}
	}
	rows := waitUsage(t, w.Key.ID, len(cases), 20*time.Second)
	if len(rows) != len(cases) {
		t.Fatalf("usage rows %d, want %d", len(rows), len(cases))
	}
	// Rows are newest first; cases were sent in order.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for i, c := range cases {
		row := rows[len(cases)-1-i]
		var art cchapi.SessionArtifact
		ok := eventually(15*time.Second, func() bool {
			var err error
			art, err = api.SessionArtifactFor(ctx, row)
			return err == nil && len(art.RequestBody) > 0 && string(art.RequestBody) != "null"
		})
		if !ok {
			t.Errorf("%s: no stored request artifact for request %d", c.name, row.ID)
			continue
		}
		if c.stream && (len(art.Response) == 0 || string(art.Response) == "null") {
			// The streamed response is stored when metering finishes, which can
			// trail the request artifact. Give it the same window.
			stored := eventually(15*time.Second, func() bool {
				next, err := api.SessionArtifactFor(ctx, row)
				if err == nil && len(next.Response) > 0 && string(next.Response) != "null" {
					art = next
					return true
				}
				return false
			})
			// v0.9.8 always stored it; from 0.10.0 a missing one is a failure.
			if !stored && versionAtLeast(appVersion, "0.10.0") {
				t.Errorf("%s: streamed response not stored for request %d", c.name, row.ID)
			}
		}
		var body map[string]any
		_ = json.Unmarshal(art.RequestBody, &body)
		toolsJSON, _ := json.Marshal(body["tools"])
		delete(body, "tools")
		promptFields, _ := json.Marshal(body)
		if strings.Contains(string(promptFields), secret) || strings.Contains(string(art.Messages), secret) {
			t.Errorf("%s: stored system prompt or messages contain prompt text despite default redaction", c.name)
		}
		observe(t, c.name+"/toolDescriptionRedacted", !strings.Contains(string(toolsJSON), secret))
		respText := string(art.Response)
		observe(t, c.name+"/request", normalizedArtifactJSON(t, art.RequestBody, tag))
		observe(t, c.name+"/messages", normalizedArtifactJSON(t, art.Messages, tag))
		observe(t, c.name+"/response", normalizedArtifactJSON(t, art.Response, tag))
		observe(t, c.name+"/responseTextRedacted", !strings.Contains(respText, "#0]"))
	}
}
