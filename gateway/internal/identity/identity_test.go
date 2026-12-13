package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/CCH-HQ/llm-routing-core/jsondoc"
)

func parse(t testing.TB, wire string) jsondoc.Value {
	t.Helper()
	doc, err := jsondoc.New([]byte(wire))
	if err != nil {
		t.Fatal(err)
	}
	return doc.Root()
}

// Golden values generated with v0.9.8's computeFingerprintChain,
// SessionManager.calculateMessagesHash, extractInitialMessageTextHash and
// sha256Hex(stableStringify(body)). A different key loses the old Redis binding.
func TestUpgradeIdentities(t *testing.T) {
	raw, err := os.ReadFile("testdata/v0.9.8.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Format       string
		Body         json.RawMessage
		Window       int
		Chain        *Chain
		MessagesHash string
		CodexHash    string
		StableHash   string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%s-%d", tc.Format, i), func(t *testing.T) {
			root := parse(t, string(tc.Body))
			messages := root.Get("messages")
			if !messages.Exists() {
				messages = root.Get("input")
			}
			if !messages.Exists() {
				messages = root.Get("contents")
			}
			if !messages.Exists() {
				messages = root.Path("request", "contents")
			}
			if got := Fingerprint(root, tc.Format, tc.Window); !reflect.DeepEqual(got, tc.Chain) {
				t.Errorf("prefixes = %+v, want %+v", got, tc.Chain)
			}
			if got := MessagesHash(messages); got != tc.MessagesHash {
				t.Errorf("session hash = %q, want %q", got, tc.MessagesHash)
			}
			if got := CodexHash(root.Get("input")); got != tc.CodexHash {
				t.Errorf("Codex hash = %q, want %q", got, tc.CodexHash)
			}
			if got, err := StableHash(root, nil); err != nil || got != tc.StableHash {
				t.Errorf("stable hash = %q (%v), want %q", got, err, tc.StableHash)
			}
		})
	}
}

func TestRollingWindow(t *testing.T) {
	root := parse(t, `{"messages":[`+strings.Repeat(`{"role":"user","content":"one"},`, 130)+`{"role":"assistant","content":"last"}]}`)
	all := Fingerprint(root, "claude", 100)
	if len(all.Tail) != 64 || all.Tail[0].Depth != 68 || all.Tail[63].Depth != 131 {
		t.Fatalf("unexpected boundaries %+v", all)
	}
	for _, window := range []int{-1, 0, 1, 3, 8, 11, 32, 64} {
		got := Fingerprint(root, "claude", window)
		if window <= 0 {
			window = 8
		}
		if got.Sys != all.Sys || !reflect.DeepEqual(got.Tail, all.Tail[64-window:]) {
			t.Errorf("window %d altered the hash chain", window)
		}
	}
	empty, err := json.Marshal(Fingerprint(parse(t, `{"messages":[]}`), "openai", 0))
	if err != nil || !strings.Contains(string(empty), `"tail":[]`) {
		t.Fatalf("missing empty tail: %s (%v)", empty, err)
	}
}

func TestStableHashChanges(t *testing.T) {
	checkHash(t, parse(t, "[1, 2]"), map[string]jsondoc.Value{}, "[1,2]")
	wire := `{"\ue000":0,"\ud800\udc00":1,"a":10,"b":14,"remove":true,"nested":{"b":3,"a":2},"num":[1e-7,1e-6,-0,1e20,1e21,9007199254740993],"text":"\u003c\u003e\/\n\u0001"}`
	root := parse(t, wire)
	changes := map[string]jsondoc.Value{
		"b":       parse(t, "null"),
		"remove":  {},
		"missing": {},
		"aa":      parse(t, `{"c":2,"a":"\u00a9"}`),
	}
	want := `{"a":10,"aa":{"a":"` + "\u00a9" + `","c":2},"b":null,"nested":{"a":2,"b":3},"num":[1e-7,0.000001,0,100000000000000000000,1e+21,9007199254740992],"text":"<>/\n\u0001","` + "\U00010000" + `":1,"` + "\ue000" + `":0}`
	checkHash(t, root, changes, want)
	if string(root.Raw()) != wire {
		t.Fatal("mutated the original body")
	}
	if changes["remove"].Exists() || changes["b"].Kind() != jsondoc.Null {
		t.Fatal("mutated the changes")
	}
}

func TestSortWorkspaceBound(t *testing.T) {
	var object strings.Builder
	object.WriteString(`{"f":0`)
	for i := range maxSortEntries {
		object.WriteString(`,"`)
		object.WriteString(strconv.Itoa(i))
		object.WriteString(`":true`)
	}
	object.WriteString("}")
	if got, err := StableHash(parse(t, object.String()), nil); got != "" || err == nil {
		t.Fatalf("expected a replay miss for oversized sort, got %q (%v)", got, err)
	}
	// This bound concerns sorted object keys only. Longer arrays stream in order.
	array := "[" + strings.Repeat("true,", maxSortEntries) + "false]"
	checkHash(t, parse(t, array), nil, array)
}

func TestSharedRequest(t *testing.T) {
	root := parse(t, `{"input":[{"role":"user","content":[{"text":"one"},{"text":"two"}]}],"stream":true}`)
	updated := parse(t, `"override"`)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			changes := map[string]jsondoc.Value{"model": updated}
			want := `{"input":[{"content":[{"text":"one"},{"text":"two"}],"role":"user"}],"model":"override","stream":true}`
			if i%2 == 0 {
				changes["stream"] = jsondoc.Value{}
				want = strings.Replace(want, `,"stream":true`, "", 1)
			}
			checkHash(t, root, changes, want)
			if chain := Fingerprint(root, "response", 8); chain == nil || len(chain.Tail) != 1 {
				t.Errorf("unexpected concurrent fingerprint: %+v", chain)
			}
		})
	}
	wg.Wait()
}

func checkHash(t testing.TB, root jsondoc.Value, changes map[string]jsondoc.Value, canonical string) {
	t.Helper()
	want := sha256.Sum256([]byte(canonical))
	if got, err := StableHash(root, changes); err != nil || got != hex.EncodeToString(want[:]) {
		t.Errorf("got %q (%v), want %x", got, err, want)
	}
}

func TestStableHashRejectsAmbiguity(t *testing.T) {
	for _, wire := range []string{
		`{"x": 1, "\u0078": 2}`,
		`{"nested":[{"dup":0,"dup":1}]}`,
		`{"x":"\ud800"}`,
		`{"\ud800":null}`,
		`1e1000`,
		"\"\xff\"",
		strings.Repeat("[", maxDepth+1) + "0" + strings.Repeat("]", maxDepth+1),
	} {
		if got, err := StableHash(parse(t, wire), nil); got != "" || err == nil {
			t.Errorf("ambiguous input %q produced %q (%v)", wire, got, err)
		}
	}
	for _, overlay := range []map[string]jsondoc.Value{
		{"\xff": {}},
		{"value": parse(t, `"\ud800"`)},
	} {
		if got, err := StableHash(parse(t, "{}"), overlay); got != "" || err == nil {
			t.Errorf("ambiguous change produced %q (%v)", got, err)
		}
	}
	if got, err := StableHash(parse(t, "[]"), map[string]jsondoc.Value{"key": {}}); got != "" || err == nil {
		t.Errorf("change on array produced %q (%v)", got, err)
	}
}

func TestEscapedChunks(t *testing.T) {
	s := strings.Repeat("x", (16<<10)-1) + "\u4e2d" + strings.Repeat("y", 32<<10)
	wire := `{"content":"\n` + s + `\u002f` + strings.Repeat(`\u0008`, 10<<10) + `"}`
	canonical := `{"content":"\n` + s + "/" + strings.Repeat(`\b`, 10<<10) + `"}`
	checkHash(t, parse(t, wire), nil, canonical)
}

func BenchmarkLargeRequest(b *testing.B) {
	for _, size := range []int{64 << 10, 8 << 20} {
		data := strings.Repeat("A", size)
		root := parse(b, `{"messages":[{"role":"user","content":[{"type":"image","source":{"media_type":"image/png","data":"`+data+`"}}]}]}`)
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				if Fingerprint(root, "claude", 8) == nil {
					b.Fatal("missing chain")
				}
				if _, err := StableHash(root, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
