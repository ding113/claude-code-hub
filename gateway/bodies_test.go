package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ding113/claude-code-hub/gateway/internal/ingress"
)

func storeFixture(t *testing.T, g *gateway, raw string) *requestBody {
	t.Helper()
	store := &ingress.Storage{Limits: ingress.Limits{Directory: t.TempDir(), Spill: 64 << 20}}
	b, n, err := store.Load(httptest.NewRequest("POST", "/", strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	entry := g.bodies.add(b, n)
	t.Cleanup(func() { g.bodies.remove(entry.id) })
	return entry
}

func rpcTest(t *testing.T, handler http.HandlerFunc, input any, status int) []byte {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("POST", "/", bytes.NewReader(data)))
	if w.Code != status {
		t.Fatalf("status %d, want %d: %.100s", w.Code, status, w.Body.String())
	}
	return w.Body.Bytes()
}

func TestConversationProjection(t *testing.T) {
	// Only the private reference should grow with conversation length.
	padding := strings.Repeat("z", maxProjectionBytes+1)
	for _, tt := range []struct {
		name, format, body string
		check              func(inspection) bool
	}{
		{"messages", "claude", `"messages":[{"role":"user","content":" Foo "}]`, func(i inspection) bool { return i.Probe && i.MessagesHash != "" && i.Fingerprint != nil }},
		{"warmup", "claude", `"messages":[{"role":"user","content":[{"type":"text","text":"Warmup","cache_control":{"type":"ephemeral"}}]}]`, func(i inspection) bool { return i.Warmup && !i.Probe }},
		{"responses", "response", `"input":[{"role":"user","content":"text"},{"type":"compaction_trigger"}]`, func(i inspection) bool {
			return i.Compaction && i.CodexHash != "" && string(i.Message["input"]) == "[]"
		}},
		{"gemini", "gemini", `"contents":[{"role":"user","parts":[{"text":"hello"}]}]`, func(i inspection) bool {
			return string(i.Message["contents"]) == "[]" && i.MessagesLength == 1 && i.MessagesHash == "2cf24dba5fb0a30e"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := &gateway{}
			raw := `{"model":"input-model","stream":true,"other":"` + padding + `",` + tt.body + `}`
			entry := storeFixture(t, g, raw)
			data := rpcTest(t, g.inspect, inspectionRequest{ID: entry.id, Format: tt.format, Fingerprint: true}, 200)
			var got inspection
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Bytes != len(raw) || got.WireBytes != int64(len(raw)) || len(data) > 4096 || string(got.Message["model"]) != `"input-model"` || !tt.check(got) {
				t.Fatalf("bad projection: %.500s", data)
			}
			if got := rpcTest(t, g.readBody, bodyReference{ID: entry.id}, 200); string(got) != raw {
				t.Fatal("lost original bytes")
			}
			args := bodyReference{ID: entry.id, Replace: map[string]json.RawMessage{"model": json.RawMessage(`"new"`)}, Delete: []string{"stream"}}
			hash := rpcTest(t, g.hashBody, args, 200)
			if len(bytes.TrimSpace(hash)) != 66 || bytes.Equal(hash, rpcTest(t, g.hashBody, bodyReference{ID: entry.id}, 200)) {
				t.Fatalf("hash %s", hash)
			}
			if done := entry.inspect(inspectionRequest{ArtifactMax: len(raw)}); done.Message != nil {
				t.Fatal("snapshot lost")
			}
		})
	}
}

func TestProjectedGuardText(t *testing.T) {
	padding := strings.Repeat(`\uFEFF `, maxProjectionBytes/4)
	for _, tc := range []struct {
		text          string
		probe, warmup bool
	}{
		{`\ufeffFoo`, true, false}, {`\u0085foo`, false, false},
		{padding + `C\u006funT` + padding, true, false},
		{padding + `warmup` + padding, false, true},
		{`\u0085Warmup`, false, false}, {`Wa rmup`, false, false},
		{`foo x`, false, false}, {`\u03B1`, false, false}, {"warmups", false, false},
	} {
		for _, block := range []bool{false, true} {
			content := `"` + tc.text + `"`
			if block {
				content = `[{"type":"text","cache_control":{"type":"ephemeral"},"text":` + content + `}]`
			}
			raw := `{"extra":"` + strings.Repeat("x", maxProjectionBytes) + `","messages":[{"role":"user","content":` + content + `}]}`
			got := storeFixture(t, &gateway{}, raw).inspect(inspectionRequest{Format: "claude"})
			if got.Message == nil || got.Probe != (!block && tc.probe) || got.Warmup != (block && tc.warmup) {
				t.Fatalf("%.32q block=%t probe=%t warmup=%t", tc.text, block, got.Probe, got.Warmup)
			}
		}
	}
}

func TestExactCompatibility(t *testing.T) {
	large := strings.Repeat("a", maxProjectionBytes+1)
	for _, s := range []string{`{"input":"` + large + `"}`, `{"input":{"role":"user","content":"` + large + `"}}`, `{"request":{"contents":["` + large + `"]}}`,
		`{"tools":["` + large + `"]}`, `{"model":"a","model":"b","messages":["` + large + `"]}`, `["` + large + `"]`, `{"msgs":"` + large, `{}`} {
		entry := storeFixture(t, &gateway{}, s)
		if i := entry.inspect(inspectionRequest{Format: "response"}); i.Message != nil {
			t.Errorf("projected %.70q", s)
		}
	}
}

func TestComposeRequest(t *testing.T) {
	raw := "\xef\xbb\xbf" + `{
   "delete":4,"_private":{},"model":"old","__proto__":1,
   "messages":[{"_first":[],"a\":b":5, "_one":2, "_two": 3, "content": {"visible": [1,2,{"_all":true}]}, "_last": 8}, {"nested":{"_inner":0,"ok":"✓"}}],
   "nullable":null, "unmodified": 9007199254740993
 }`
	g := &gateway{}
	entry := storeFixture(t, g, raw)
	edits := bodyReference{Replace: map[string]json.RawMessage{"model": json.RawMessage(`"new"`), "added": json.RawMessage("true"), "_internal": json.RawMessage("999")}, Delete: []string{"delete"}}
	for _, passthrough := range []bool{true, false} {
		r, n, err := edits.compose(entry, passthrough)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err != nil || int64(len(data)) != n {
			t.Fatal(n, len(data), err)
		}
		if passthrough {
			if string(data) != raw {
				t.Fatal("raw request rewritten")
			}
			continue
		}
		want := `{"model":"new","added":true,"messages":[{"a\":b":5,"content":{"visible":[1,2,{}]}},{"nested":{"ok":"✓"}}],"nullable":null,"unmodified":9007199254740993}`
		decode := func(data []byte) any {
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.UseNumber()
			var value any
			if err := dec.Decode(&value); err != nil {
				t.Fatalf("%s: %v", data, err)
			}
			return value
		}
		if !reflect.DeepEqual(decode(data), decode([]byte(want))) {
			t.Fatalf("composed %s", data)
		}
	}
	bad := storeFixture(t, g, "broken")
	if _, _, err := edits.compose(bad, false); err == nil {
		t.Fatal("invalid JSON")
	}
}

func TestConcurrentRelease(t *testing.T) {
	g := &gateway{}
	body := storeFixture(t, g, `{"messages":["`+strings.Repeat("z", maxProjectionBytes)+`"]}`)
	var group sync.WaitGroup
	for range 32 {
		lease := g.bodies.acquire(body.id)
		group.Go(func() {
			defer g.bodies.release(lease)
			if lease.document() == nil || len(lease.bytes.Raw) == 0 {
				t.Error("body released during upload")
			}
		})
	}
	g.bodies.remove(body.id)
	g.bodies.remove(body.id)
	if g.bodies.acquire(body.id) != nil {
		t.Fatal("stale request")
	}
	group.Wait()
	if body.bytes.Raw != nil {
		t.Fatal("leaked mapping")
	}
	for _, rpc := range []http.HandlerFunc{g.readBody, g.inspect, g.hashBody, g.streams.read} {
		rpcTest(t, rpc, bodyReference{ID: body.id}, 404)
		rpcTest(t, rpc, "invalid", 400)
	}
}

func TestSnapshotIsolation(t *testing.T) {
	paths := []string{"messages.*.content", "messages.*.content.*.text"}
	large := strings.Repeat("p", maxProjectionBytes+1)
	original := `{"model":"model","messages":[{"content":[{"text":"` + large + `"}]},{"content":"` + large + `"}],"extra":4}`
	entry := storeFixture(t, &gateway{}, original)
	input := inspectionRequest{ArtifactPaths: paths, ArtifactMax: 1 << 20, Format: "claude"}
	info := entry.inspect(input)
	if string(info.Artifact) != `{"model":"model","messages":[{"content":[{"text":""}]},{"content":""}],"extra":4}` {
		t.Fatalf("snapshot %.120s", info.Artifact)
	}
	if _, ok := info.Message["messages"]; ok || info.MessagesHash == "" {
		t.Fatal("snapshot leaked into policy")
	}
	sent, _, err := (bodyReference{}).compose(entry, false)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(sent); err != nil || string(data) != original {
		t.Fatal("snapshot changed upstream")
	}
	unredacted := entry.inspect(inspectionRequest{Format: "claude", ArtifactMax: 1 << 20})
	if unredacted.Message != nil || unredacted.Artifact != nil {
		t.Fatal("expected exact request when storing raw messages")
	}
	unknown := storeFixture(t, &gateway{}, `{"extra":"`+large+`","messages":[{"content":"`+large+`"}]}`)
	if output := unknown.inspect(input); output.Message != nil || output.Artifact != nil {
		t.Fatal("partial snapshot returned")
	}
	for _, tt := range []struct {
		prompt  string
		project bool
	}{
		{large, true}, {strings.Repeat(" ", 100) + "X-Anthropic-Billing-Header:" + large, false},
	} {
		b := storeFixture(t, &gateway{}, `{"system":"`+tt.prompt+`","messages":[{"content":"hello"}]}`)
		if out := b.inspect(inspectionRequest{Format: "claude"}); (out.Message != nil) != tt.project {
			t.Fatal("missed billing header")
		}
	}
}

func TestComposeGeminiFields(t *testing.T) {
	raw := `{"_schema":true,"contents":[{"parts":[{"functionCall":{"args":{"_id":9}}}]}],"generationConfig":{"properties":{"_id":{}}},"tools":[],"remove":42}`
	entry := storeFixture(t, &gateway{}, raw)
	var ref bodyReference
	if err := json.Unmarshal([]byte(`{"preserveUnderscores":true,"replace":{"tools":[{"googleSearch":{}}],"_new":"field"},"delete":["remove"]}`), &ref); err != nil {
		t.Fatal(err)
	}
	reader, size, err := ref.compose(entry, false)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := io.ReadAll(reader)
	if err != nil || int64(len(wire)) != size {
		t.Fatalf("read: %v, size %d/%d", err, len(wire), size)
	}
	want := `{"_schema":true,"contents":[{"parts":[{"functionCall":{"args":{"_id":9}}}]}],"generationConfig":{"properties":{"_id":{}}},"tools":[{"googleSearch":{}}],"_new":"field"}`
	if string(wire) != want {
		t.Errorf("wrong Gemini request: %s", wire)
	}
}

func TestProjectionUsesArrayHistoryAndFallsBackForSurrogatePairs(t *testing.T) {
	pad := strings.Repeat("x", maxProjectionBytes)
	for _, tc := range []struct {
		body string
		want int
	}{
		{`"input":[],"tools":[{"input_schema":{"description":"\ud800"}}]`, -1},
		{`"messages":{},"input":[{},{}]`, 2},
		{`"messages":null,"input":false,"contents":[{},{},{}]`, 3},
		{`"input":[{"role":"user","content":[{"type":"input_text","text":"\uD83D"},{"type":"input_text","text":"\uDE00"}]}]`, -1},
	} {
		entry := storeFixture(t, &gateway{}, `{"extra":"`+pad+`",`+tc.body+`}`)
		got := entry.inspect(inspectionRequest{Format: "response"})
		if tc.want < 0 && got.Message != nil || tc.want >= 0 && (got.Message == nil || got.MessagesLength != tc.want) {
			t.Fatalf("unexpected projection for %s", tc.body)
		}
	}
}
