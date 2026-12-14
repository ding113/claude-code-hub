package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/CCH-HQ/llm-routing-core/jsondoc"
	"github.com/ding113/claude-code-hub/gateway/internal/identity"
	"github.com/ding113/claude-code-hub/gateway/internal/ingress"
)

// Count containers before building the routing index or asking either
// process to walk arbitrary fields recursively. Brackets in strings are
// data. JSON validity and duplicate keys still belong to the usual parser.
const maxJSONDepth = 1024

// jsondoc v0.3 indexes containers and strings >= 256 bytes in two
// 32-bit slices. Allow for growth, scan frames and duplicate-name tables.
func scanBudget(raw []byte) (int64, bool) {
	if len(raw) <= maxProjectionBytes && bytes.Count(raw, []byte("["))+bytes.Count(raw, []byte("{")) <= maxJSONDepth {
		return 0, true
	}
	var depth, peak int
	var slots, members, separators, escapedKeys int64
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			start := i
			escaped := false
			for i++; i < len(raw) && raw[i] != '"'; i++ {
				if raw[i] == '\\' {
					escaped = true
					i++
				}
			}
			if i-start+1 >= 256 {
				slots++
			}
			if escaped {
				next := bytes.TrimLeft(raw[min(i+1, len(raw)):], " \t\r\n")
				if len(next) > 0 && next[0] == ':' {
					escapedKeys += int64(i - start)
				}
			}
		case '{', '[':
			slots++
			depth++
			if depth > maxJSONDepth {
				return 0, false
			}
			peak = max(peak, depth)
		case '}', ']':
			depth--
		case ',':
			separators++
		case ':':
			members++
		}
	}
	slots = max(slots, int64(len(raw)/4096+16))
	// Every non-empty array has one initial child and another per comma.
	// Account for jsondoc's optional 20-byte child entries and slice growth.
	return 4096 + 32*slots + 64*(slots+separators) + 96*members + 128*int64(peak) + 3*escapedKeys, true
}

type bodyRegistry struct {
	mu      sync.Mutex
	entries map[string]*requestBody
}

type requestBody struct {
	id       string
	bytes    *ingress.Bytes
	wireSize int64
	refs     int
	once     sync.Once
	doc      *jsondoc.Doc
}

func (b *bodyRegistry) add(data *ingress.Bytes, wireSize int64) *requestBody {
	entry := &requestBody{id: rand.Text(), bytes: data, wireSize: wireSize, refs: 1}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = make(map[string]*requestBody)
	}
	b.entries[entry.id] = entry
	return entry
}

// Retain across the private request so cancellation by the public client cannot
// unmap bytes while an in-flight attempt is still reading them.
func (b *bodyRegistry) acquire(id string) *requestBody {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry := b.entries[id]
	if entry != nil {
		entry.refs++
	}
	return entry
}

func (b *bodyRegistry) remove(id string) {
	b.mu.Lock()
	entry := b.entries[id]
	delete(b.entries, id)
	b.mu.Unlock()
	if entry != nil {
		b.release(entry)
	}
}

func (b *bodyRegistry) release(entry *requestBody) {
	b.mu.Lock()
	entry.refs--
	last := entry.refs == 0
	b.mu.Unlock()
	if last {
		entry.bytes.Close()
	}
}

func (b *requestBody) document() *jsondoc.Doc {
	b.once.Do(func() {
		raw := bytes.TrimPrefix(b.bytes.Raw, []byte{0xef, 0xbb, 0xbf})
		index := jsondoc.Scan(raw)
		if index.Valid() && index.RootObject() && !index.Duplicate() {
			b.doc = jsondoc.NewIndexed(raw, index)
		}
	})
	return b.doc
}

type inspectionRequest struct {
	ID            string   `json:"id"`
	ArtifactMax   int      `json:"artifactMax"`
	ArtifactPaths []string `json:"artifactPaths"`
	Format        string   `json:"format"`
	Window        int      `json:"window"`
	Fingerprint   bool     `json:"fingerprint"`
}

type inspection struct {
	// Only for the session snapshot writer. Never an editable request.
	Artifact json.RawMessage `json:"artifact,omitempty"`
	// Use the existing TypeScript implementation for uncommon payloads or
	// when exact request snapshots are enabled and the body fits their cap.
	Message        map[string]json.RawMessage `json:"message,omitempty"`
	Bytes          int                        `json:"bytes"`
	WireBytes      int64                      `json:"wireBytes"`
	MessagesHash   string                     `json:"messagesHash"`
	CodexHash      string                     `json:"codexHash"`
	Fingerprint    *identity.Chain            `json:"fingerprint"`
	MessagesLength int                        `json:"messagesLength"`
	Probe          bool                       `json:"probe"`
	Warmup         bool                       `json:"warmup"`
	Compaction     bool                       `json:"compaction"`
}

// Conversation items stay in the Go process. These small configuration
// members are sufficient for request policy, audit and provider overrides.
// All other fields, including unknown extension fields, remain on the wire.
var policyFields = []string{
	"model", "metadata", "prompt_cache_key", "stream", "max_tokens", "thinking",
	"output_config", "reasoning_effort", "reasoning", "service_tier", "text",
	"parallel_tool_calls", "tool_choice", "tools", "stream_options",
	"previous_response_id", "background", "store", "system",
}

const maxProjectionBytes = 128 << 10

func (b *requestBody) inspect(input inspectionRequest) inspection {
	out := inspection{Bytes: len(b.bytes.Raw), WireBytes: b.wireSize}
	wantArtifact := out.Bytes <= input.ArtifactMax
	if out.Bytes <= maxProjectionBytes || (wantArtifact && len(input.ArtifactPaths) == 0) {
		return out
	}
	doc := b.document()
	if doc == nil {
		return out
	}
	root := doc.Root()
	// Responses shorthand must be normalized before computing identities.
	// Leave that exact path with the existing implementation.
	responsesInput := root.Get("input")
	if input.Format == "response" && (responsesInput.IsString() || responsesInput.IsObject()) {
		return out
	}
	message := make(map[string]json.RawMessage, len(policyFields)+1)
	bytesLeft := maxProjectionBytes
	for _, key := range policyFields {
		value := root.Get(key)
		if !value.Exists() {
			continue
		}
		raw := value.Raw()
		if len(raw) > bytesLeft {
			if key == "system" && value.IsString() && !hasBillingHeader(value) {
				continue
			}
			return out
		}
		bytesLeft -= len(raw)
		message[key] = raw
	}
	// The completion guard recognizes Responses payloads by array shape.
	// Preserve that fact without copying entries into V8.
	if responsesInput.IsArray() {
		message["input"] = json.RawMessage("[]")
	}
	if root.Get("contents").IsArray() {
		message["contents"] = json.RawMessage("[]")
	}
	if root.Get("request").IsObject() {
		return out
	}
	if wantArtifact {
		out.Artifact = snapshotView(root, input.ArtifactPaths)
		if out.Artifact == nil {
			return out
		}
	}

	// JS joins segments before UTF-8 encoding and preserves unpaired
	// surrogates in structured fingerprints. Keep that path for all formats.
	for _, field := range []string{"messages", "contents", "input", "system", "instructions", "systemInstruction", "system_instruction", "tools"} {
		if hasSurrogateEscape(root.Get(field).Raw()) {
			return out
		}
	}
	msgs := root.Get("messages")
	if !msgs.IsArray() {
		msgs = responsesInput
	}
	if !msgs.IsArray() {
		msgs = root.Get("contents")
	}
	if msgs.IsArray() {
		out.MessagesLength = msgs.Len()
		out.MessagesHash = identity.MessagesHash(msgs)
		if out.MessagesLength == 1 {
			first := msgs.Index(0)
			content := first.Get("content")
			if content.IsString() {
				probe := guardToken(content)
				out.Probe = probe == "foo" || probe == "count"
			}
			if input.Format == "claude" && first.Get("role").Equal("user") && content.IsArray() && content.Len() == 1 {
				block := content.Index(0)
				text := block.Get("text")
				out.Warmup = block.Get("type").Equal("text") && guardToken(text) == "warmup" &&
					block.Path("cache_control", "type").Equal("ephemeral")
			}
		}
	}
	if responsesInput.IsArray() {
		out.CodexHash = identity.CodexHash(responsesInput)
		for item := range responsesInput.Elements() {
			if item.Get("type").Equal("compaction_trigger") {
				out.Compaction = true
				break
			}
		}
	}
	if input.Fingerprint {
		out.Fingerprint = identity.Fingerprint(root, input.Format, input.Window)
		// A value returned by the fingerprint implementation owns no
		// byte views by the time this call returns.
	}
	out.Message = message
	return out
}

func hasSurrogateEscape(raw []byte) bool {
	for {
		i := bytes.IndexByte(raw, '\\')
		if i < 0 || i+6 > len(raw) {
			return false
		}
		if raw[i+1] == 'u' && (raw[i+2] == 'd' || raw[i+2] == 'D') && raw[i+3] >= '8' {
			return true
		}
		raw = raw[i+2:]
	}
}

// Probe and warmup guards compare short ASCII words after String.trim().
// The surrounding whitespace can be much larger than the projected request.
func guardToken(v jsondoc.Value) string {
	var token [len("warmup")]byte
	n := 0
	trailing := false
	for chunk := range v.Text().Chunks {
		for _, r := range chunk {
			if identity.IsTrimSpace(r) {
				trailing = n > 0
				continue
			}
			if trailing || n == len(token) {
				return ""
			}
			if 'A' <= r && r <= 'Z' {
				r += 'a' - 'A'
			}
			if r < 'a' || r > 'z' {
				return ""
			}
			token[n] = byte(r)
			n++
		}
	}
	return string(token[:n])
}

// Avoid decoding a long system prompt just to inspect its prefix. An
// ambiguous prefix stays on the exact billing rectifier path.
func hasBillingHeader(v jsondoc.Value) bool {
	for chunk := range v.Text().Chunks {
		trimmed := strings.TrimLeftFunc(chunk, identity.IsTrimSpace)
		if trimmed == "" {
			continue
		}
		const name = "x-anthropic-billing-header"
		n := min(len(trimmed), len(name))
		return strings.EqualFold(trimmed[:n], name[:n])
	}
	return false
}

// Only remove strings the artifact writer will unconditionally redact.
// The code owning redaction supplies the paths. Keep type, array shape and
// every other member intact. If that is still too large, use the exact path.
type snapshotVisitor struct {
	paths    []jsondoc.Path
	data     []byte
	view     []byte
	cursor   int
	overflow bool
}

func (v *snapshotVisitor) Paths() []jsondoc.Path { return v.paths }
func (v *snapshotVisitor) Visit(_ int, member jsondoc.Value) {
	if v.overflow || !member.IsString() || len(member.Raw()) <= 64 {
		return
	}
	start, end := member.Span()
	if start < v.cursor || len(v.view)+start-v.cursor+2 > maxProjectionBytes {
		v.overflow = true
		return
	}
	v.view = append(v.view, v.data[v.cursor:start]...)
	v.view = append(v.view, '"', '"')
	v.cursor = end
}

func snapshotView(root jsondoc.Value, paths []string) json.RawMessage {
	v := &snapshotVisitor{data: root.Doc().Bytes()}
	for _, path := range paths {
		var steps jsondoc.Path
		for key := range strings.SplitSeq(path, ".") {
			if key == "*" {
				steps = append(steps, jsondoc.AnyElementStep())
			} else {
				steps = append(steps, jsondoc.MemberStep(key))
			}
		}
		v.paths = append(v.paths, steps)
	}
	jsondoc.Walk(root, v)
	if v.overflow || len(v.view)+len(v.data)-v.cursor > maxProjectionBytes {
		return nil
	}
	return append(v.view, v.data[v.cursor:]...)
}

func (g *gateway) inspect(w http.ResponseWriter, r *http.Request) {
	var input inspectionRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "invalid inspection", 400)
		return
	}
	entry := g.bodies.acquire(input.ID)
	if entry == nil {
		http.Error(w, "request body released", 404)
		return
	}
	defer g.bodies.release(entry)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(entry.inspect(input))
}

type bodyReference struct {
	// Gemini forwards user-defined schema and argument names verbatim.
	PreserveUnderscores bool                       `json:"preserveUnderscores,omitempty"`
	ID                  string                     `json:"id"`
	Replace             map[string]json.RawMessage `json:"replace"`
	Delete              []string                   `json:"delete"`
}

func (g *gateway) readBody(w http.ResponseWriter, r *http.Request) {
	var input bodyReference
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "invalid body reference", 400)
		return
	}
	entry := g.bodies.acquire(input.ID)
	if entry == nil {
		http.Error(w, "request body released", 404)
		return
	}
	defer g.bodies.release(entry)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(entry.bytes.Raw)))
	w.Header().Set("X-Cch-Wire-Bytes", strconv.FormatInt(entry.wireSize, 10))
	_, _ = w.Write(entry.bytes.Raw)
}

func (g *gateway) hashBody(w http.ResponseWriter, r *http.Request) {
	var input bodyReference
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "invalid body reference", 400)
		return
	}
	entry := g.bodies.acquire(input.ID)
	if entry == nil {
		http.Error(w, "request body released", 404)
		return
	}
	defer g.bodies.release(entry)
	hash := ""
	if doc := entry.document(); doc != nil {
		changes := make(map[string]jsondoc.Value, len(input.Replace)+len(input.Delete))
		for key, value := range input.Replace {
			changes[key] = jsondoc.NewTrusted(value).Root()
		}
		for _, key := range input.Delete {
			changes[key] = jsondoc.Value{}
		}
		hash, _ = identity.StableHash(doc.Root(), changes)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(hash)
}

func (input bodyReference) compose(entry *requestBody, raw bool) (io.Reader, int64, error) {
	if raw {
		return bytes.NewReader(entry.bytes.Raw), int64(len(entry.bytes.Raw)), nil
	}
	doc := entry.document()
	if doc == nil {
		return nil, 0, errors.New("invalid JSON reference")
	}
	writer := wirePieces{}
	writer.write([]byte("{"))
	comma := false
	writeField := func(key string, value json.RawMessage) {
		if comma {
			writer.write([]byte(","))
		}
		comma = true
		keyJSON, _ := json.Marshal(key)
		writer.write(keyJSON)
		writer.write([]byte(":"))
		writer.write(value)
	}
	replaced := make(map[string]bool, len(input.Replace)+len(input.Delete))
	for _, key := range input.Delete {
		replaced[key] = true
	}
	for key, value := range doc.Root().Members() {
		if replaced[key] || (!input.PreserveUnderscores && strings.HasPrefix(key, "_")) {
			continue
		}
		if replacement, ok := input.Replace[key]; ok {
			writeField(key, replacement)
			replaced[key] = true
			continue
		}
		if input.PreserveUnderscores {
			writeField(key, value.Raw())
			continue
		}
		if comma {
			writer.write([]byte(","))
		}
		comma = true
		keyJSON, _ := json.Marshal(key)
		writer.write(keyJSON)
		writer.write([]byte(":"))
		writePublic(&writer, value)
	}
	for key, value := range input.Replace {
		if !replaced[key] && (input.PreserveUnderscores || !strings.HasPrefix(key, "_")) {
			writeField(key, value)
		}
	}
	writer.write([]byte("}"))
	return io.MultiReader(writer.pieces...), writer.length, nil
}

type wirePieces struct {
	pieces []io.Reader
	length int64
}

func (w *wirePieces) write(data []byte) {
	if len(data) == 0 {
		return
	}
	w.pieces = append(w.pieces, bytes.NewReader(data))
	w.length += int64(len(data))
}

// Strip only omitted members. Coalesce untouched ranges, which keeps the
// number of pieces proportional to edits rather than conversation length.
func writePublic(w *wirePieces, value jsondoc.Value) {
	if !value.IsArray() && !value.IsObject() {
		w.write(value.Raw())
		return
	}
	start, end := value.Span()
	cursor := start
	source := value.Doc().Bytes()
	var scan func(jsondoc.Value)
	scan = func(current jsondoc.Value) {
		if current.IsObject() {
			prevEnd := -1
			dropStart := -1
			for key, child := range current.Members() {
				childStart, childEnd := child.Span()
				if strings.HasPrefix(key, "_") || key == "__proto__" {
					if dropStart < 0 {
						dropStart = prevEnd
						if prevEnd < 0 {
							dropStart = currentStart(current) + 1
						}
					}
					continue
				}
				if dropStart >= 0 {
					// Find the member opening quote after the removed run.
					// Walk backward from the value over ':' and the JSON
					// name, accounting for escaped quotes.
					keyStart := memberStart(source, childStart)
					w.write(source[cursor:dropStart])
					if prevEnd >= 0 {
						w.write([]byte(","))
					}
					cursor = keyStart
					dropStart = -1
				}
				scan(child)
				prevEnd = childEnd
			}
			if dropStart >= 0 {
				w.write(source[cursor:dropStart])
				_, objectEnd := current.Span()
				cursor = objectEnd - 1
			}
		} else if current.IsArray() {
			for child := range current.Elements() {
				scan(child)
			}
		}
	}
	scan(value)
	w.write(source[cursor:end])
}

func currentStart(value jsondoc.Value) int { start, _ := value.Span(); return start }

func memberStart(raw []byte, valueStart int) int {
	i := valueStart - 1
	for raw[i] != '"' {
		i--
	}
	for i--; i >= 0; i-- {
		if raw[i] != '"' {
			continue
		}
		esc := 0
		for j := i - 1; j >= 0 && raw[j] == '\\'; j-- {
			esc++
		}
		if esc%2 == 0 {
			return i
		}
	}
	panic("invalid object member")
}
