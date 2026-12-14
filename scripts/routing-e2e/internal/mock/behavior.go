// Package mock implements a scriptable upstream LLM server used by the routing
// E2E, upgrade and load suites. It speaks the Anthropic Messages, OpenAI Chat
// Completions, OpenAI Responses (HTTP and WebSocket) and Gemini generateContent
// wire formats closely enough for a gateway to proxy, convert and meter them.
package mock

import (
	"bytes"
	"strconv"
	"strings"
)

// Behavior controls how the mock answers a request. Provider-level behaviors are
// set through the control API; a request can override fields with an inline
// directive (see ParseDirective).
type Behavior struct {
	// Status, when >= 400, answers with an error in the request's wire format
	// instead of a completion.
	Status int `json:"status,omitempty"`
	// ErrorMessage is the message placed in error bodies.
	ErrorMessage string `json:"errorMessage,omitempty"`
	// FailFirst limits Status to the first N requests seen by this provider
	// after the behavior was set; later requests succeed. 0 means always.
	FailFirst int `json:"failFirst,omitempty"`

	TTFBMillis     int `json:"ttfbMs,omitempty"`
	Chunks         int `json:"chunks,omitempty"`
	ChunkBytes     int `json:"chunkBytes,omitempty"`
	IntervalMillis int `json:"intervalMs,omitempty"`
	// StallAfter stops sending after this many text chunks and keeps the
	// connection open until the client goes away. 0 disables.
	StallAfter int `json:"stallAfter,omitempty"`
	// DropAfter aborts the connection after this many text chunks. 0 disables.
	DropAfter int `json:"dropAfter,omitempty"`
	// SplitMillis writes every SSE event in two halves with this pause in
	// between, so the reader sits on a partial line. 0 disables.
	SplitMillis int `json:"splitMs,omitempty"`

	InputTokens       int `json:"inputTokens,omitempty"`
	OutputTokens      int `json:"outputTokens,omitempty"`
	CacheReadTokens   int `json:"cacheReadTokens,omitempty"`
	CacheCreateTokens int `json:"cacheCreateTokens,omitempty"`
}

// Defaults applied to zero fields.
const (
	defaultChunks       = 3
	defaultChunkBytes   = 16
	defaultInputTokens  = 11
	defaultOutputTokens = 7
)

// WithDefaults returns a copy with zero-valued size fields filled in.
func (b Behavior) WithDefaults() Behavior {
	if b.Chunks <= 0 {
		b.Chunks = defaultChunks
	}
	if b.ChunkBytes <= 0 {
		b.ChunkBytes = defaultChunkBytes
	}
	if b.InputTokens <= 0 {
		b.InputTokens = defaultInputTokens
	}
	if b.OutputTokens <= 0 {
		b.OutputTokens = defaultOutputTokens
	}
	if b.ErrorMessage == "" {
		b.ErrorMessage = "mock upstream error"
	}
	return b
}

// overlay copies every non-zero field of o onto b.
func (b Behavior) overlay(o Behavior) Behavior {
	if o.Status != 0 {
		b.Status = o.Status
	}
	if o.ErrorMessage != "" {
		b.ErrorMessage = o.ErrorMessage
	}
	if o.FailFirst != 0 {
		b.FailFirst = o.FailFirst
	}
	if o.TTFBMillis != 0 {
		b.TTFBMillis = o.TTFBMillis
	}
	if o.Chunks != 0 {
		b.Chunks = o.Chunks
	}
	if o.ChunkBytes != 0 {
		b.ChunkBytes = o.ChunkBytes
	}
	if o.IntervalMillis != 0 {
		b.IntervalMillis = o.IntervalMillis
	}
	if o.StallAfter != 0 {
		b.StallAfter = o.StallAfter
	}
	if o.DropAfter != 0 {
		b.DropAfter = o.DropAfter
	}
	if o.SplitMillis != 0 {
		b.SplitMillis = o.SplitMillis
	}
	if o.InputTokens != 0 {
		b.InputTokens = o.InputTokens
	}
	if o.OutputTokens != 0 {
		b.OutputTokens = o.OutputTokens
	}
	if o.CacheReadTokens != 0 {
		b.CacheReadTokens = o.CacheReadTokens
	}
	if o.CacheCreateTokens != 0 {
		b.CacheCreateTokens = o.CacheCreateTokens
	}
	return b
}

// DirectivePrefix marks an inline per-request directive inside any string of the
// request body, for example "MOCKCTL[status=500;chunks=20;interval=50]". The
// syntax avoids quotes so it survives JSON re-encoding by the gateway.
const DirectivePrefix = "MOCKCTL["

// FormatDirective renders a directive string for a behavior override.
func FormatDirective(b Behavior) string {
	var parts []string
	add := func(key string, v int) {
		if v != 0 {
			parts = append(parts, key+"="+strconv.Itoa(v))
		}
	}
	add("status", b.Status)
	add("ttfb", b.TTFBMillis)
	add("chunks", b.Chunks)
	add("bytes", b.ChunkBytes)
	add("interval", b.IntervalMillis)
	add("stall", b.StallAfter)
	add("drop", b.DropAfter)
	add("split", b.SplitMillis)
	add("in", b.InputTokens)
	add("out", b.OutputTokens)
	add("cread", b.CacheReadTokens)
	add("ccreate", b.CacheCreateTokens)
	return DirectivePrefix + strings.Join(parts, ";") + "]"
}

// ParseDirective finds the first directive in body. ok is false when none is
// present. Unknown keys and malformed values are ignored.
func ParseDirective(body []byte) (Behavior, bool) {
	start := bytes.Index(body, []byte(DirectivePrefix))
	if start < 0 {
		return Behavior{}, false
	}
	rest := body[start+len(DirectivePrefix):]
	end := bytes.IndexByte(rest, ']')
	if end < 0 || end > 512 {
		return Behavior{}, false
	}
	var b Behavior
	for _, field := range strings.Split(string(rest[:end]), ";") {
		key, value, found := strings.Cut(strings.TrimSpace(field), "=")
		if !found {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			continue
		}
		switch strings.TrimSpace(key) {
		case "status":
			b.Status = n
		case "ttfb":
			b.TTFBMillis = n
		case "chunks":
			b.Chunks = n
		case "bytes":
			b.ChunkBytes = n
		case "interval":
			b.IntervalMillis = n
		case "stall":
			b.StallAfter = n
		case "drop":
			b.DropAfter = n
		case "split":
			b.SplitMillis = n
		case "in":
			b.InputTokens = n
		case "out":
			b.OutputTokens = n
		case "cread":
			b.CacheReadTokens = n
		case "ccreate":
			b.CacheCreateTokens = n
		}
	}
	return b, true
}
