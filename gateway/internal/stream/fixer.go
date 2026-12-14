// Package stream fixes upstream SSE bytes before delivery and replay capture.
// Framing and audit semantics match CCH's v0.9.8 ResponseFixer.processStream.
package stream

import (
	"bytes"
	"time"
	"unicode/utf8"
)

type Config struct {
	FixTruncatedJSON bool `json:"fixTruncatedJson"`
	FixSSEFormat     bool `json:"fixSseFormat"`
	FixEncoding      bool `json:"fixEncoding"`
	MaxJSONDepth     int  `json:"maxJsonDepth"`
	MaxFixSize       int  `json:"maxFixSize"`
}

type Fixer struct {
	config       Config
	responses    bool
	passthrough  bool
	pending      []byte
	start        time.Time
	total        int64
	encoding     string
	sse          bool
	filtered     bool
	heldInert    []byte
	frameStarted bool
	json         bool
}

// New returns a transform for one upstream stream. A nil config disables
// all changes, including filtering of inert chat events in Responses streams.
func New(config *Config, format string) *Fixer {
	if config == nil {
		return &Fixer{passthrough: true}
	}
	return &Fixer{config: *config, responses: format == "response", start: time.Now()}
}

// Push emits complete runs of lines and saves only the unfinished bytes.
// The callback borrows its slice for the duration of the call. Stop on error.
// Pass final=true once, at EOF, to flush any unterminated line.
func (f *Fixer) Push(chunk []byte, final bool, emit func([]byte) error) error {
	f.total += int64(len(chunk))
	if !f.passthrough && len(chunk) > f.config.MaxFixSize-len(f.pending)-len(f.heldInert) {
		// v0.9.8 permanently switches to raw bytes when the pending prefix
		// plus the next upstream chunk is too large, even if it contains LF.
		f.passthrough = true
		if len(f.heldInert) > 0 {
			if err := emit(f.heldInert); err != nil {
				return err
			}
			f.heldInert = nil
		}
		if len(f.pending) > 0 {
			err := emit(f.pending)
			f.pending = nil
			if err != nil {
				return err
			}
		}
	}
	if f.passthrough {
		if len(chunk) == 0 {
			return nil
		}
		return emit(chunk)
	}
	if len(chunk) > 0 {
		end := -1
		// A trailing CR may be the first byte of CRLF. As in ChunkBuffer,
		// hold that *whole* batch to preserve decisions made per batch.
		if chunk[len(chunk)-1] != '\r' {
			end = bytes.LastIndexAny(chunk, "\r\n")
			if end < 0 && len(f.pending) > 0 && f.pending[len(f.pending)-1] == '\r' {
				if err := f.flush(emit); err != nil {
					return err
				}
			}
		}
		if end >= 0 {
			whole := chunk[:end+1]
			chunk = chunk[end+1:]
			if len(f.pending) > 0 {
				f.pending = append(f.pending, whole...)
				if err := f.flush(emit); err != nil {
					return err
				}
			} else if err := f.process(whole, emit); err != nil {
				return err
			}
		}
		f.pending = append(f.pending, chunk...)
	}
	if final {
		if len(f.pending) > 0 {
			if err := f.flush(emit); err != nil {
				return err
			}
		}
		if len(f.heldInert) > 0 {
			f.filtered = true
			f.heldInert = nil
		}
	}
	return nil
}

func (f *Fixer) flush(emit func([]byte) error) error {
	err := f.process(f.pending, emit)
	f.pending = f.pending[:0]
	// A single embedded image should not pin a large array until EOF.
	if cap(f.pending) > 32<<10 {
		f.pending = nil
	}
	return err
}

func (f *Fixer) process(data []byte, emit func([]byte) error) error {
	if f.config.FixEncoding {
		var reason string
		data, reason = fixEncoding(data)
		if f.encoding == "" {
			f.encoding = reason
		}
	}
	if f.config.FixSSEFormat && canFixSSE(data) {
		var changed bool
		data, changed = fixSSE(data)
		f.sse = f.sse || changed
	}
	if f.config.FixTruncatedJSON {
		var changed bool
		data, changed = fixJSONLines(data, f.config)
		f.json = f.json || changed
	}
	if f.responses {
		var changed bool
		data, changed = f.filterInert(data)
		f.filtered = f.filtered || changed
	}
	if len(data) == 0 {
		return nil
	}
	return emit(data)
}

type applied struct {
	Fixer   string `json:"fixer"`
	Applied bool   `json:"applied"`
	Details string `json:"details,omitempty"`
}

// Audit returns the response_fixer special setting after the final push.
func (f *Fixer) Audit() any {
	if f.encoding == "" && !f.sse && !f.filtered && !f.json {
		return nil
	}
	detail := ""
	if f.filtered {
		detail = "filtered_inert_chat_completion_chunk"
	}
	return struct {
		Type                string    `json:"type"`
		Scope               string    `json:"scope"`
		Hit                 bool      `json:"hit"`
		FixersApplied       []applied `json:"fixersApplied"`
		TotalBytesProcessed int64     `json:"totalBytesProcessed"`
		ProcessingTimeMs    int64     `json:"processingTimeMs"`
	}{
		Type: "response_fixer", Scope: "response", Hit: true,
		FixersApplied: []applied{
			{"encoding", f.encoding != "", f.encoding},
			{"sse", f.sse || f.filtered, detail},
			{"json", f.json, ""},
		},
		TotalBytesProcessed: f.total,
		ProcessingTimeMs:    time.Since(f.start).Round(time.Millisecond).Milliseconds(),
	}
}

var utf8BOM = []byte("\xef\xbb\xbf")

func fixEncoding(data []byte) ([]byte, string) {
	reason := ""
	switch {
	case bytes.HasPrefix(data, utf8BOM):
		data = data[3:]
		reason = "removed_utf8_bom"
	case bytes.HasPrefix(data, []byte("\xff\xfe")), bytes.HasPrefix(data, []byte("\xfe\xff")):
		data = data[2:]
		reason = "removed_utf16_bom"
	}
	if bytes.IndexByte(data, 0) >= 0 {
		data = bytes.ReplaceAll(data, []byte{0}, nil)
		if reason == "" {
			reason = "removed_null_bytes"
		}
	}
	if utf8.Valid(data) {
		return data, reason
	}
	return decodeLossy(data), "lossy_utf8_decode_encode"
}

// Match TextDecoder's replacement of one maximal incomplete UTF-8 prefix
// at a time. bytes.ToValidUTF8 would merge adjacent invalid leading bytes.
func decodeLossy(data []byte) []byte {
	data = bytes.TrimPrefix(data, utf8BOM)
	var out []byte
	start := 0
	for i := 0; i < len(data); {
		r, n := utf8.DecodeRune(data[i:])
		if r != utf8.RuneError || n != 1 {
			i += n
			continue
		}
		out = append(out, data[start:i]...)
		out = utf8.AppendRune(out, utf8.RuneError)
		for i+n < len(data) && !utf8.FullRune(data[i:i+n+1]) {
			n++
		}
		i += n
		start = i
	}
	if out == nil {
		return data
	}
	return append(out, data[start:]...)
}
