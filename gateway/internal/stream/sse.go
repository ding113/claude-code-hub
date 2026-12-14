package stream

import (
	"bytes"
	"encoding/json/jsontext"

	"github.com/CCH-HQ/llm-routing-core/jsondoc"
)

var (
	dataPrefix = []byte("data:")
	dataSpace  = []byte("data: ")
	fields     = [][]byte{dataPrefix, []byte("event:"), []byte("id:"), []byte("retry:")}
)

// edits copies a batch only at the first actual change. Common, well-formed
// streams use the original slice all the way through to the writer.
type edits struct {
	src    []byte
	out    []byte
	cursor int
}

func (e *edits) replace(start, end int, replacement ...[]byte) {
	if e.out == nil {
		e.out = make([]byte, 0, len(e.src)+16)
	}
	e.out = append(e.out, e.src[e.cursor:start]...)
	for _, part := range replacement {
		e.out = append(e.out, part...)
	}
	e.cursor = end
}

func (e *edits) result() ([]byte, bool) {
	if e.out == nil {
		return e.src, false
	}
	return append(e.out, e.src[e.cursor:]...), true
}

func looksJSON(data []byte) bool {
	data = bytes.TrimLeft(data, " \t\r\n")
	return len(data) > 0 && (data[0] == '{' || data[0] == '[')
}

func canFixSSE(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	for _, field := range fields {
		if bytes.HasPrefix(data, field) {
			return true
		}
	}
	return data[0] == ':' || len(data) >= 4 && bytes.EqualFold(data[:4], []byte("data")) ||
		looksJSON(data) || bytes.Contains(data, dataPrefix)
}

func fixSSE(data []byte) ([]byte, bool) {
	e := edits{src: data}
	empty := false
	for pos := 0; pos < len(data); {
		start := pos
		for pos < len(data) && data[pos] != '\r' && data[pos] != '\n' {
			pos++
		}
		end := pos
		if pos < len(data) && data[pos] == '\r' {
			pos++
		}
		if pos < len(data) && data[pos] == '\n' {
			pos++
		}
		if start == end && empty {
			e.replace(start, pos)
			continue
		}
		empty = start == end
		if !empty {
			fixField(&e, start, end)
		}
		if end == len(data) || data[end] == '\r' {
			e.replace(end, pos, []byte("\n"))
		}
	}
	return e.result()
}

func fixField(e *edits, start, end int) {
	line := e.src[start:end]
	for _, prefix := range fields {
		if bytes.HasPrefix(line, prefix) {
			if len(line) == len(prefix) || line[len(prefix)] != ' ' {
				at := start + len(prefix)
				e.replace(at, at, []byte(" "))
			}
			return
		}
	}
	if looksJSON(line) {
		e.replace(start, start, dataSpace)
		return
	}
	if len(line) >= 5 && bytes.EqualFold(line[:5], dataPrefix) {
		prefix := dataSpace
		if len(line) > 5 && line[5] == ' ' {
			prefix = dataPrefix
		}
		e.replace(start, start+5, prefix)
		return
	}
	// Only lowercase "data" tolerates whitespace before the colon.
	if bytes.HasPrefix(line, []byte("data")) {
		rest := bytes.TrimLeft(line[4:], " \t")
		if len(rest) > 0 && rest[0] == ':' {
			payload := bytes.TrimLeft(rest[1:], " ")
			e.replace(start, end-len(payload), dataSpace)
		}
	}
}

func dataLine(line []byte) []byte {
	if !bytes.HasPrefix(line, dataPrefix) {
		return nil
	}
	return bytes.TrimPrefix(line[len(dataPrefix):], []byte(" "))
}

// A Responses upstream may interleave empty chat initialization frames.
// Only remove those frames and the immediately following blank separator.
// Content, finish reasons and usage must all reach the client.
func (f *Fixer) filterInert(data []byte) ([]byte, bool) {
	decoded := decodeLossy(data)
	e := edits{src: decoded}
	skipBlank := f.skipBlank
	for start := 0; start < len(decoded); {
		line, _, lf := bytes.Cut(decoded[start:], []byte("\n"))
		end := start + len(line)
		if lf {
			end++
		}
		switch {
		case len(line) == 0 || bytes.Equal(line, []byte("\r")):
			if skipBlank && !f.frameStarted {
				e.replace(start, end)
			}
			f.frameStarted, skipBlank = false, false
		case (bytes.Contains(line, []byte("chat.completion.chunk")) || bytes.Contains(line, []byte("\\u"))) && isInert(dataLine(line)):
			e.replace(start, end)
			skipBlank = true
		default:
			f.frameStarted = true
		}
		start = end
	}
	f.skipBlank = skipBlank
	if e.out == nil {
		return data, false
	}
	return e.result()
}

// Check only names for ambiguous surrogate decoding. An unrelated string
// value cannot make two distinct member names collide.
func validMemberNames(data []byte) bool {
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		start := i
		for i++; i < len(data) && data[i] != '"'; i++ {
			if data[i] == '\\' {
				i++
			}
		}
		if i >= len(data) {
			return false
		}
		if rest := bytes.TrimLeft(data[i+1:], " \t\r\n"); len(rest) > 0 && rest[0] == ':' && !jsontext.Value(data[start:i+1]).IsValid() {
			return false
		}
	}
	return true
}

func isInert(payload []byte) bool {
	if len(payload) == 0 || payload[0] != '{' {
		return false
	}
	index := jsondoc.Scan(payload)
	if !index.Valid() {
		return false
	}
	// Different unpaired surrogate escapes can both decode to U+FFFD.
	// Don't let a later empty key erase content under a different name.
	if index.Duplicate() && !validMemberNames(payload) {
		return false
	}
	root := jsondoc.NewIndexed(payload, index).Root()
	// JSON.parse uses the last member on duplicates. Keep a direct lookup
	// on the usual unambiguous path.
	get := func(v jsondoc.Value, key string) jsondoc.Value {
		if !index.Duplicate() {
			return v.Get(key)
		}
		var value jsondoc.Value
		for k, item := range v.Members() {
			if k == key {
				value = item
			}
		}
		return value
	}
	if !get(root, "object").Equal("chat.completion.chunk") || meaningful(get(root, "usage")) {
		return false
	}
	seen := false
	for choice := range get(root, "choices").Elements() {
		seen = true
		reason := get(choice, "finish_reason")
		if !choice.IsObject() || reason.Exists() && reason.Kind() != jsondoc.Null {
			return false
		}
		delta := get(choice, "delta")
		// On duplicate names the last value wins. Track only the fields
		// whose last value is significant, in a single pass over delta.
		var active map[string]bool
		for field, value := range delta.Members() {
			if field == "role" {
				continue
			}
			if meaningful(value) {
				if !index.Duplicate() {
					return false
				}
				if active == nil {
					active = make(map[string]bool)
				}
				active[field] = true
			} else {
				delete(active, field)
			}
		}
		if len(active) > 0 {
			return false
		}
	}
	return seen
}

func meaningful(value jsondoc.Value) bool {
	switch value.Kind() {
	case jsondoc.Null, jsondoc.Missing:
		return false
	case jsondoc.String:
		return !value.Text().IsEmpty()
	case jsondoc.Array, jsondoc.Object:
		return value.Len() != 0
	default:
		return true
	}
}
