package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/CCH-HQ/llm-routing-core/jsondoc"
)

type Boundary struct {
	Depth           int    `json:"depth"`
	FP              string `json:"fp"`
	PrefixBytes     int    `json:"prefixBytes"`
	HasCacheControl bool   `json:"hasCacheControl,omitempty"`
}

type Chain struct {
	Sys  Boundary   `json:"sys"`
	Tail []Boundary `json:"tail"`
}

const (
	sep       = "\x1f"
	maxWindow = 64
)

// The previous fingerprint is fed back as ASCII hex. Keep a fixed-size
// window of those bytes and turn only surviving boundaries into strings.
type chainBuilder struct {
	sys   Boundary
	depth int
	tail  [maxWindow]struct {
		fp          [32]byte
		prefixBytes int
		cache       bool
	}
}

func (c *chainBuilder) start(d *digest) {
	if c.sys.FP == "" {
		c.sys = Boundary{FP: d.sum(16), PrefixBytes: d.n}
	}
	d.h.Reset()
	if c.depth == 0 {
		d.write(c.sys.FP)
		d.n = c.sys.PrefixBytes
	} else {
		prev := &c.tail[(c.depth-1)%maxWindow]
		// Keep the full rolling window off the heap. hash.Hash.Write
		// can retain its input as far as escape analysis is concerned.
		d.sumBuf = prev.fp
		d.h.Write(d.sumBuf[:])
		d.n = prev.prefixBytes
	}
	d.write(sep)
}

func (c *chainBuilder) finish(d *digest, cache bool) {
	next := &c.tail[c.depth%maxWindow]
	hex.Encode(next.fp[:], d.h.Sum(d.sumBuf[:0])[:16])
	next.prefixBytes = d.n
	next.cache = cache
	c.depth++
}

func (c *chainBuilder) chain(d *digest, window int) *Chain {
	if d.invalid {
		return nil
	}
	if c.sys.FP == "" {
		c.sys = Boundary{FP: d.sum(16), PrefixBytes: d.n}
	}
	n := min(c.depth, window)
	tail := make([]Boundary, n)
	for i := range tail {
		start := c.depth - n + i
		b := &c.tail[start%maxWindow]
		tail[i] = Boundary{Depth: start + 1, FP: string(b.fp[:]), PrefixBytes: b.prefixBytes, HasCacheControl: b.cache}
	}
	return &Chain{Sys: c.sys, Tail: tail}
}

// Fingerprint matches proxy/affinity/fingerprint.ts in v0.9.8. The system and
// each conversational turn are separate hashes. Only the last window of
// boundaries needs to survive the request, even for very long conversations.
func Fingerprint(root jsondoc.Value, format string, window int) *Chain {
	if window <= 0 {
		window = 8
	}
	window = min(window, maxWindow)

	d := digest{h: sha256.New()}
	d.write(sep)
	var messages jsondoc.Value
	switch format {
	case "claude":
		messages = root.Get("messages")
		system := root.Get("system")
		d.text(system)
		for block := range system.Elements() {
			d.claudeBlock(block)
		}
	case "openai":
		messages = root.Get("messages")
	case "response":
		messages = root.Get("input")
		d.text(root.Get("instructions"))
	case "gemini", "gemini-cli":
		if req := root.Get("request"); format == "gemini-cli" && isRecord(req) {
			root = req
		}
		messages = root.Get("contents")
		system := firstRecord(root, "systemInstruction", "system_instruction")
		for part := range system.Get("parts").Elements() {
			d.geminiPart(part)
		}
	default:
		return nil
	}
	shorthand := format == "response" && messages.IsString()
	if !shorthand && !messages.IsArray() {
		return nil
	}
	d.tools(root.Get("tools"), format)

	var chain chainBuilder
	if shorthand {
		chain.start(&d)
		d.write("user" + sep + "text:")
		d.text(messages)
		chain.finish(&d, false)
	}
	for message := range messages.Elements() {
		if !isRecord(message) {
			continue
		}
		role := message.Get("role")
		if format == "openai" && chain.depth == 0 && (role.Equal("system") || role.Equal("developer")) {
			d.write(sep)
			d.text(role)
			d.write(":")
			d.content(message.Get("content"))
			continue
		}
		chain.start(&d)
		cache := false
		switch format {
		case "claude":
			d.text(role)
			content := message.Get("content")
			if content.IsString() {
				d.write(sep + "text:")
				d.text(content)
			} else {
				if !content.Index(0).Exists() {
					continue
				}
				for block := range content.Elements() {
					d.claudeBlock(block)
					cache = cache || truthy(block.Get("cache_control"))
				}
			}
		case "openai":
			d.text(role)
			d.write(sep + "content:")
			d.content(message.Get("content"))
			for call := range message.Get("tool_calls").Elements() {
				if isRecord(call) {
					fn := call.Get("function")
					d.write(sep + "tool_call:")
					d.text(fn.Get("name"))
					d.write(":")
					d.text(fn.Get("arguments"))
				}
			}
			if message.Get("tool_call_id").Exists() {
				d.write(sep + "tool_result")
			}
		case "response":
			d.responseItem(message)
		case "gemini", "gemini-cli":
			parts := message.Get("parts")
			if !parts.Index(0).Exists() {
				continue
			}
			d.text(role)
			for part := range parts.Elements() {
				d.geminiPart(part)
			}
		}
		chain.finish(&d, cache)
	}
	return chain.chain(&d, window)
}

func isRecord(v jsondoc.Value) bool {
	return v.IsObject() || v.IsArray() // JavaScript typeof array === "object".
}

func firstRecord(v jsondoc.Value, names ...string) jsondoc.Value {
	for _, key := range names {
		if child := v.Get(key); child.IsObject() {
			return child
		}
	}
	return jsondoc.Value{}
}

func truthy(v jsondoc.Value) bool {
	switch v.Kind() {
	case jsondoc.True, jsondoc.Array, jsondoc.Object:
		return true
	case jsondoc.Number:
		n, _ := v.Float()
		return n != 0
	default:
		return !v.Text().IsEmpty()
	}
}

func (d *digest) content(v jsondoc.Value) {
	switch v.Kind() {
	case jsondoc.String:
		d.text(v)
	case jsondoc.Null, jsondoc.Missing:
	default:
		d.stable(v, nil, 0)
	}
}

var volatile = map[string]jsondoc.Value{
	"id": {}, "call_id": {}, "tool_use_id": {}, "tool_call_id": {}, "cache_control": {},
	"__proto__": {}, // assigning this to the legacy plain object creates no own member
}

func (d *digest) claudeBlock(block jsondoc.Value) {
	if block.IsString() {
		d.write(sep + "text:")
		d.text(block)
		return
	}
	kind := block.Get("type")
	if kind.Text().IsEmpty() {
		return
	}
	d.write(sep)
	d.text(kind)
	d.write(":")
	switch {
	case kind.Equal("text"):
		d.text(block.Get("text"))
	case kind.Equal("thinking"):
		d.text(block.Get("thinking"))
	case kind.Equal("redacted_thinking"):
		d.text(block.Get("data"))
	case kind.Equal("tool_use"):
		d.text(block.Get("name"))
		d.write(":")
		d.stable(block.Get("input"), nil, 0)
	case kind.Equal("tool_result"):
		d.content(block.Get("content"))
	case kind.Equal("image"), kind.Equal("document"):
		source := block.Get("source")
		if source.IsObject() {
			d.media(source, "media_type", "mediaType", "url")
		}
	default:
		d.stable(block, volatile, 0)
	}
}

func (d *digest) responseItem(msg jsondoc.Value) {
	kind := msg.Get("type")
	switch {
	case kind.Text().IsEmpty(), kind.Equal("message"):
		d.text(msg.Get("role"))
		d.write(sep + "content:")
		d.content(msg.Get("content"))
	case kind.Equal("function_call"):
		d.write("function_call" + sep)
		d.text(msg.Get("name"))
		d.write(":")
		d.text(msg.Get("arguments"))
	case kind.Equal("function_call_output"):
		d.write("function_call_output" + sep)
		d.content(msg.Get("output"))
	case kind.Equal("reasoning"):
		d.write("reasoning" + sep)
		item := msg.Get("summary")
		if !item.Exists() || item.Kind() == jsondoc.Null {
			item = msg.Get("content")
		}
		d.content(item)
	default:
		d.text(kind)
		d.write(sep)
		d.stable(msg, volatile, 0)
	}
}

func (d *digest) geminiPart(part jsondoc.Value) {
	if !isRecord(part) {
		return
	}
	if value := part.Get("text"); value.IsString() {
		d.write(sep + "text:")
		d.text(value)
	} else if fn := firstRecord(part, "functionCall"); fn.Exists() {
		d.write(sep + "tool_use:")
		d.text(fn.Get("name"))
		d.write(":")
		d.stable(fn.Get("args"), nil, 0)
	} else if fn := firstRecord(part, "functionResponse"); fn.Exists() {
		d.write(sep + "tool_result:")
		d.text(fn.Get("name"))
		d.write(":")
		d.stable(fn.Get("response"), nil, 0)
	} else if inline := firstRecord(part, "inlineData", "inline_data"); inline.Exists() {
		d.write(sep + "image:")
		d.media(inline, "mimeType", "mime_type", "")
	} else if file := firstRecord(part, "fileData", "file_data"); file.Exists() {
		d.write(sep + "file:")
		d.text(firstText(file, "mimeType", "mime_type"))
		d.write(":")
		d.text(firstText(file, "fileUri", "file_uri"))
	} else {
		d.write(sep + "part:")
		d.stable(part, volatile, 0)
	}
}

func firstText(parent jsondoc.Value, primary, alternate string) jsondoc.Value {
	value := parent.Get(primary)
	if value.Text().IsEmpty() {
		return parent.Get(alternate)
	}
	return value
}

func (d *digest) media(source jsondoc.Value, mimeKey, alternate, urlKey string) {
	d.text(firstText(source, mimeKey, alternate))
	d.write(":")
	if data := source.Get("data"); !data.Text().IsEmpty() {
		image := digest{h: sha256.New()}
		image.text(data)
		d.write(image.sum(16))
	} else if urlKey != "" {
		d.text(source.Get(urlKey))
	}
}

func (d *digest) tools(values jsondoc.Value, format string) {
	type spec struct {
		name                string
		description, params jsondoc.Value
	}
	var tools []spec
	add := func(tool jsondoc.Value) {
		field := "parameters"
		switch format {
		case "claude":
			field = "input_schema"
		case "openai":
			if fn := firstRecord(tool, "function"); fn.Exists() {
				tool = fn
			} else {
				// OpenAI shorthand declarations contribute no schema.
				field = ""
			}
		}
		if len(tools) == maxSortEntries {
			d.invalid = true
			return
		}
		name := tool.Get("name").Str()
		if name == "" {
			return
		}
		var params jsondoc.Value
		if field != "" {
			params = firstRecord(tool, field)
		}
		tools = append(tools, spec{name, tool.Get("description"), params})
	}
	for tool := range values.Elements() {
		if format == "gemini" || format == "gemini-cli" {
			if decls := tool.Get("functionDeclarations"); decls.IsArray() {
				for decl := range decls.Elements() {
					add(decl)
				}
				continue
			}
		}
		add(tool)
	}
	slices.SortStableFunc(tools, func(a, b spec) int { return compareNames(a.name, b.name) })
	for _, item := range tools {
		d.write(sep)
		d.write(item.name)
		d.write(":")
		d.text(item.description)
		d.write(":")
		if item.params.Exists() {
			d.stable(item.params, nil, 0)
		}
	}
}
