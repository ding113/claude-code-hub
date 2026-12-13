package stream

import (
	"bytes"
	"encoding/json"
)

func fixJSONLines(data []byte, config Config) ([]byte, bool) {
	e := edits{src: data}
	for start := 0; start < len(data); {
		line, _, _ := bytes.Cut(data[start:], []byte("\n"))
		end := start + len(line)
		payload := dataLine(line)
		if len(payload) <= config.MaxFixSize && looksJSON(payload) && !bytes.Equal(payload, []byte("[DONE]")) && !json.Valid(payload) {
			if repaired := repairJSON(payload, config.MaxJSONDepth); repaired != nil {
				e.replace(start, end, dataSpace, repaired)
			}
		}
		start = end + 1
	}
	return e.result()
}

func removeTrailingComma(data []byte) []byte {
	trimmed := bytes.TrimRight(data, " \t\r\n")
	if len(trimmed) > 0 && trimmed[len(trimmed)-1] == ',' {
		return trimmed[:len(trimmed)-1]
	}
	return data
}

// Match v0.9.8's JSON repair without interpreting strings (tool arguments
// may themselves contain incomplete JSON). Never emit an invalid repair.
func repairJSON(data []byte, maxDepth int) []byte {
	out := make([]byte, 0, len(data)+16)
	var closers []byte
	quoted, escape := false, false
	lastNonSpace := -1
	for _, ch := range data {
		switch {
		case escape:
			escape = false
		case quoted && ch == '\\':
			escape = true
		case ch == '"':
			quoted = !quoted
		case quoted:
		case ch == '{' || ch == '[':
			if len(closers) >= maxDepth {
				return nil
			}
			if ch == '{' {
				closers = append(closers, '}')
			} else {
				closers = append(closers, ']')
			}
		case ch == '}' || ch == ']':
			// Unmatched closers are discarded. Keep the previous non-space
			// position so a run of them can't rescan a long whitespace tail.
			if lastNonSpace >= 0 && out[lastNonSpace] == ',' {
				out = out[:lastNonSpace]
				lastNonSpace = len(bytes.TrimRight(out, " \t\r\n")) - 1
			}
			if len(closers) == 0 || closers[len(closers)-1] != ch {
				continue
			}
			closers = closers[:len(closers)-1]
		}
		if ch != ' ' && ch != '\t' && ch != '\r' && ch != '\n' {
			lastNonSpace = len(out)
		}
		out = append(out, ch)
	}
	if escape {
		out = out[:len(out)-1]
	}
	if quoted {
		out = append(out, '"')
	}
	out = removeTrailingComma(out)
	if len(closers) > 0 && closers[len(closers)-1] == '}' && bytes.HasSuffix(bytes.TrimRight(out, " \t\r\n"), []byte(":")) {
		out = append(out, "null"...)
	}
	for i := len(closers) - 1; i >= 0; i-- {
		out = append(removeTrailingComma(out), closers[i])
	}
	if !json.Valid(out) {
		return nil
	}
	return out
}
