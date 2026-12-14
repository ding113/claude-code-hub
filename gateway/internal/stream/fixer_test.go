package stream

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

var defaults = Config{
	FixTruncatedJSON: true,
	FixSSEFormat:     true,
	FixEncoding:      true,
	MaxJSONDepth:     200,
	MaxFixSize:       1 << 20,
}

func run(t testing.TB, config *Config, format string, chunks ...string) (string, *Fixer) {
	t.Helper()
	f := New(config, format)
	var out strings.Builder
	emit := func(data []byte) error { _, err := out.Write(data); return err }
	for _, chunk := range chunks {
		if err := f.Push([]byte(chunk), false, emit); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Push(nil, true, emit); err != nil {
		t.Fatal(err)
	}
	return out.String(), f
}

// Ported from the v0.9.8 encoding, JSON, SSE and ResponseFixer suites.
func TestFixer(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"valid", "data: {\"test\": true}\n\n", "data: {\"test\": true}\n\n"},
		{"bare JSON", "{\"content\": \"hello\"}\n", "data: {\"content\": \"hello\"}\n"},
		{"bare array", "[{\"delta\": {}}]\n", "data: [{\"delta\": {}}]\n"},
		{"done", "[DONE]\n", "data: [DONE]\n"},
		{"unknown", "unknown:1\rfoo\r\n", "unknown:1\rfoo\r\n"},
		{"field spacing", "event:message\nid:1\nretry:20\ndata:test\n", "event: message\nid: 1\nretry: 20\ndata: test\n"},
		{"line endings", "data: a\r\ndata: b\rdata: c\r", "data: a\ndata: b\ndata: c\n"},
		{"comments", ": comment\ndata: a\ndata: b\n", ": comment\ndata: a\ndata: b\n"},
		{"empty data", "data:\n\n\n\ndata: test2\n", "data: \n\ndata: test2\n"},
		{"malformed", "data :{\"test\": true}\nDATA:2\nData: ok\ndata\t :   x\ndataset:y\n", "data: {\"test\": true}\ndata: 2\ndata: ok\ndata: x\ndataset:y\n"},
		{"truncated object", "data: {\"k\":\"v\"", "data: {\"k\":\"v\"}\n"},
		{"truncated escape", "data: {\"k\":\"v\\", "data: {\"k\":\"v\"}\n"},
		{"truncated array", "data: [1, 2, 3", "data: [1, 2, 3]\n"},
		{"truncated after comma", "data: [1, 2,  \t", "data: [1, 2]\n"},
		{"dangling comma", "data: {\"a\":1,  }\ndata: [1,2,]", "data: {\"a\":1}\ndata: [1,2]\n"},
		{"missing value", "data: {\"key\":\n\n", "data: {\"key\":null}\n\n"},
		{"nested", "data: {\"outer\": {\"inner\": [1, 2", "data: {\"outer\": {\"inner\": [1, 2]}}\n"},
		{"escaped string", "data: {\"k\":\"a\\\"b]}\"", "data: {\"k\":\"a\\\"b]}\"}\n"},
		{"mismatched brackets", "data: {\"a\":[1},2]}", "data: {\"a\":[1,2]}\n"},
		{"unrepairable", "data: {invalid}\n", "data: {invalid}\n"},
		{"UTF-8 BOM", "\xef\xbb\xbfhello", "hello"},
		{"only BOM", "\xef\xbb\xbf", ""},
		{"UTF-16 LE", "\xff\xfeA\x00", "A"},
		{"UTF-16 BE", "\xfe\xff\x00A", "A"},
		{"null byte", "he\x00llo", "hello"},
		{"invalid sequences", "\xc3(\xff\xfe\xe2\x82", "\ufffd(\ufffd\ufffd\ufffd"},
		{"partial UTF-8", "\xf0\x90\x80x", "\ufffdx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, f := run(t, &defaults, "claude", tc.input)
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if (f.Audit() != nil) != (got != tc.input) {
				t.Errorf("unexpected audit: %+v", f.Audit())
			}
		})
	}
}

func TestRepeatedUnmatchedClosers(t *testing.T) {
	// Mismatches separated from the previous token by a long whitespace run
	// must not cause a full scan of that run for every discarded closer.
	spaces := strings.Repeat(" ", 100000)
	input := "data: [1,  , " + spaces + strings.Repeat("}", 100000) + "]\n"
	if got, _ := run(t, &defaults, "response", input); got != "data: [1]\n" {
		t.Fatalf("unexpected repair of %d bytes", len(input))
	}
}

func TestUntouchedBytesAndChunkBoundaries(t *testing.T) {
	const input = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"你好世界𠀀\"}\n\n"
	for i := 0; i <= len(input); i++ {
		got, f := run(t, &defaults, "response", input[:i], "", input[i:])
		if got != input || f.Audit() != nil {
			t.Fatalf("split %d: %q (%+v)", i, got, f.Audit())
		}
	}
	raw := []byte(input)
	f := New(&defaults, "response")
	called := false
	if err := f.Push(raw, true, func(b []byte) error {
		called = true
		if &b[0] != &raw[0] {
			t.Error("copied an intact event")
		}
		return nil
	}); err != nil || !called {
		t.Fatalf("emit %v, err %v", called, err)
	}
	payload := strings.Repeat("a", 100000)
	got, f := run(t, &defaults, "claude", "data:", payload[:10000], payload[10000:], "\n")
	if got != "data: "+payload+"\n" || cap(f.pending) > 32<<10 {
		t.Fatalf("retained %d, delivered %d", cap(f.pending), len(got))
	}
}

func TestIncrementalDelivery(t *testing.T) {
	f := New(&defaults, "openai")
	var writes []string
	emit := func(b []byte) error { writes = append(writes, string(b)); return nil }
	chunk := []byte("data: {\"key\":")
	if err := f.Push(chunk, false, emit); err != nil {
		t.Fatal(err)
	}
	clear(chunk) // The caller may immediately reuse the input buffer.
	for _, step := range []struct {
		chunk string
		final bool
		want  []string
	}{
		{"\r", false, nil},
		{"\n\ndata: s\r", false, nil},
		{"data: t", false, []string{"data: {\"key\":null}\n\ndata: s\n"}},
		{"\n\ndata:last", true, []string{"data: t\n\n", "data: last\n"}},
	} {
		writes = nil
		if err := f.Push([]byte(step.chunk), step.final, emit); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(writes, step.want) {
			t.Errorf("got %q, want %q", writes, step.want)
		}
	}
}

const inert = "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n"

func TestInertChatChunks(t *testing.T) {
	before := "data: {\"delta\":\"你好\"}\n\n"
	after := "event: response.output_text.delta\ndata: {\"delta\":\"世界𠀀\"}\n\n"
	if got, _ := run(t, &defaults, "response", before+inert[:len(inert)-1], "\n"+after); got != before+after {
		t.Fatalf("split separator leaked: %q", got)
	}
	got, f := run(t, &defaults, "response", before+inert+after)
	if got != before+after || !f.filtered {
		t.Fatalf("inert chunk leaked: %q", got)
	}
	for _, format := range []string{"claude", "gemini", "gemini-cli", "openai"} {
		if got, f := run(t, &defaults, format, inert); got != inert || f.Audit() != nil {
			t.Fatalf("unexpected change of %s", format)
		}
	}
	for _, tc := range []struct {
		suffix string
		drop   bool
	}{
		{`"choices":[{"delta":{},"finish_reason":null}]`, true},
		{`"choices":[{},{"delta":{"role":"a","metadata":{},"calls":[]}}]`, true},
		{`"choices":[{"delta":{"content":"x","content":""}}]`, true},
		{`"choices":[{"delta":{"content":"x","content":""}}],"unused":"\uD800"`, true},
		{`"choices":[{"delta":{"content":"","content":"x"}}],"unused":"\uD800"`, false},
		{`"choices":[{"delta":{"\uD800":"x","\uD801":""}}]`, false},
		{`"choices":[{"delta":{"\uD83D\uDE03":"x","\uD83D\uDE03":""}}]`, true},
		{`"choices":[{"delta":{"content":"","content":"x"}}]`, false},
		{`"choices":[{},{"delta":{"content":"Hi"}}]`, false},
		{`"choices":[{"delta":{"flag":false}}]`, false},
		{`"choices":[{"finish_reason":"stop","delta":{}}]`, false},
		{`"choices":[{"delta":{}}],"usage":{"prompt_tokens":1}`, false},
		{`"choices":[{"delta":{"tool_calls":[{}]}}]`, false},
		{`"choices":[]`, false},
		{`"choices":[null]`, false},
		{`"choices":invalid`, false},
	} {
		input := `data: {"object":"chat.completion.chunk",` + tc.suffix + "}\n\n"
		got, f := run(t, &defaults, "response", input)
		if tc.drop && got != "" || !tc.drop && got != input || tc.drop != f.filtered {
			t.Errorf("filter %s got %q", input, got)
		}
	}
}

func TestAudit(t *testing.T) {
	var config Config
	if err := json.Unmarshal([]byte(`{"fixTruncatedJson":true,"fixSseFormat":true,"fixEncoding":true,"maxJsonDepth":200,"maxFixSize":1048576}`), &config); err != nil || config != defaults {
		t.Fatal(err, config)
	}
	first := "\xef\xbb\xbfdata:{\"key\":\r\n"
	second := "data: x\x00\n"
	got, f := run(t, &config, "response", first, second, inert, inert)
	// Preserve all data lines in a compound event.
	if got != "data: {\"key\":null}\ndata: x\n"+inert {
		t.Fatal(got)
	}
	raw, err := json.Marshal(f.Audit())
	if err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Type                string
		Scope               string
		Hit                 bool
		TotalBytesProcessed int
		ProcessingTimeMs    int64
		FixersApplied       []applied
	}
	if err := json.Unmarshal(raw, &audit); err != nil {
		t.Fatal(err)
	}
	want := []applied{
		{"encoding", true, "removed_utf8_bom"},
		{"sse", true, "filtered_inert_chat_completion_chunk"},
		{"json", true, ""},
	}
	if audit.Type != "response_fixer" || audit.Scope != "response" || !audit.Hit || audit.TotalBytesProcessed != len(first+second+inert+inert) || audit.ProcessingTimeMs < 0 || !reflect.DeepEqual(audit.FixersApplied, want) {
		t.Fatalf("unexpected audit: %s", raw)
	}
}

func TestSettingsAndLimits(t *testing.T) {
	payload := "\xff\x00Data: {\"key\":\r\n" + inert
	if got, f := run(t, nil, "response", payload); got != payload || f.Audit() != nil {
		t.Fatal(got)
	}
	config := Config{MaxFixSize: 1024}
	if got, f := run(t, &config, "response", inert); got != "" || !f.filtered {
		t.Fatal(got)
	}
	if got, f := run(t, &config, "gemini", payload); got != payload || f.Audit() != nil {
		t.Fatal(got)
	}
	config = defaults
	config.MaxJSONDepth = 3
	tooDeep := "data: {\"a\":{\"b\":{\"c\":{\"d\":\n"
	if got, f := run(t, &config, "openai", tooDeep); got != tooDeep || f.Audit() != nil {
		t.Fatal(got)
	}
	config = defaults
	config.MaxFixSize = 12
	f := New(&config, "response")
	var out bytes.Buffer
	emit := func(data []byte) error { _, err := out.Write(data); return err }
	for _, part := range []string{`data: {"k":`, `"v"`, "data:b\n"} {
		if err := f.Push([]byte(part), false, emit); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != "data: {\"k\":\"v\"data:b\n" || f.Audit() != nil || f.pending != nil {
		t.Fatalf("passthrough should start before EOF: %q", out.Bytes())
	}
}

func TestWriteErrors(t *testing.T) {
	stop := errors.New("write")
	for _, prefix := range []string{"", "data:", "data: test\r", "data: incomplete"} {
		config := defaults
		if prefix == "data: incomplete" {
			config.MaxFixSize = len(prefix)
		}
		f := New(&config, "response")
		if err := f.Push([]byte(prefix), false, func([]byte) error { t.Fatal("early write"); return nil }); err != nil {
			t.Fatal(err)
		}
		ending := "A\n"
		if strings.HasSuffix(prefix, "\r") {
			ending = "B"
		}
		if err := f.Push([]byte(ending), true, func([]byte) error { return stop }); !errors.Is(err, stop) {
			t.Errorf("got %v", err)
		}
	}
}

func BenchmarkStream(b *testing.B) {
	for _, frame := range []struct{ name, wire string }{
		{"delta", "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"},
		{"complete", "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"},
		{"done", "data: [DONE]\n\n"},
		{"crlf", "event:message\r\ndata:{\"delta\":\"text\"}\r\n\r\n"},
		{"mixed", inert},
	} {
		b.Run(frame.name, func(b *testing.B) {
			f := New(&defaults, "response")
			wire := []byte(frame.wire)
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for b.Loop() {
				if err := f.Push(wire, false, func([]byte) error { return nil }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestKeepEventSeparator(t *testing.T) {
	line := inert[:len(inert)-1]
	for _, chunks := range [][]string{{line, "\r"}, {line + "\r"}} {
		if got, f := run(t, &defaults, "response", chunks...); got != "" || !f.filtered {
			t.Fatal(got)
		}
	}
	escaped := strings.Replace(inert, "chat.", "chat\\u002e", 1)
	if got, _ := run(t, &defaults, "response", inert[:len(inert)-1], "\n"+escaped); got != "" {
		t.Fatal(got)
	}
	compound := escaped[:len(escaped)-1] + "data: hello\n\n"
	if got, _ := run(t, &defaults, "response", escaped[:len(escaped)-1], "data: hello\n\n"); got != compound {
		t.Fatal(got)
	}
	const after = "data: {\"type\":\"response.completed\"}\n\n"
	const input = "event: chat\n" + inert + after
	for _, cut := range []int{0, len("event: chat\n"), len("event: chat\n") + len(inert) - 1} {
		if got, _ := run(t, &defaults, "response", input[:cut], input[cut:]); got != input {
			t.Errorf("cut %d: %q", cut, got)
		}
	}
}
