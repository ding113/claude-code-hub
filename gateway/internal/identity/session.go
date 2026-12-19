package identity

import (
	"crypto/sha256"
	"strings"
	"unicode"

	"github.com/CCH-HQ/llm-routing-core/jsondoc"
)

// MessagesHash is SessionManager.calculateMessagesHash. Only the first three
// array positions participate, even if some of them have no content.
func MessagesHash(messages jsondoc.Value) string {
	d := digest{h: sha256.New()}
	seen, count := 0, 0
	for message := range messages.Elements() {
		content := message.Get("content")
		if content.IsString() || content.IsArray() {
			if count > 0 {
				d.write("|")
			}
			d.text(content)
			for part := range content.Elements() {
				if part.Get("type").Equal("text") {
					d.joinText(part.Get("text"), 0)
				}
			}
			count++
		} else if parts := message.Get("parts"); parts.IsArray() {
			hasText := false
			for part := range parts.Elements() {
				text, ok := geminiPartText(part)
				if !ok {
					continue
				}
				if !hasText {
					if count > 0 {
						d.write("|")
					}
					hasText = true
					count++
				}
				d.text(text)
			}
		}
		seen++
		if seen == 3 {
			break
		}
	}
	if count == 0 || d.invalid {
		return ""
	}
	return d.sum(8)
}

func geminiPartText(part jsondoc.Value) (jsondoc.Value, bool) {
	if !part.IsObject() || part.Get("thought").Kind() == jsondoc.True {
		return jsondoc.Value{}, false
	}
	text := part.Get("text")
	if !text.IsString() || text.Text().IsEmpty() {
		return jsondoc.Value{}, false
	}
	return text, true
}

// Array.join coerces non-string text fields in legacy clients.
func (d *digest) joinText(value jsondoc.Value, depth int) {
	switch value.Kind() {
	case jsondoc.String:
		d.text(value)
	case jsondoc.Missing, jsondoc.Null:
	case jsondoc.Array:
		if depth >= maxDepth {
			d.invalid = true
			return
		}
		first := true
		for elem := range value.Elements() {
			if !first {
				d.write(",")
			}
			first = false
			d.joinText(elem, depth+1)
		}
	case jsondoc.Object:
		d.write("[object Object]")
	default:
		d.stable(value, nil, depth)
	}
}

// CodexHash matches session-completer.ts. Unlike MessagesHash, this takes
// three non-blank messages, joining all their text parts regardless of type.
func CodexHash(input jsondoc.Value) string {
	d := digest{h: sha256.New()}
	count := 0
	for item := range input.Elements() {
		kind := item.Get("type")
		if !kind.Text().IsEmpty() && !kind.Equal("message") {
			continue
		}
		content := item.Get("content")
		// Don't copy the content merely to decide whether to skip it. A
		// concatenation is blank iff every one of its parts is blank.
		blank := isBlank(content)
		if blank {
			for part := range content.Elements() {
				if !isBlank(part.Get("text")) {
					blank = false
					break
				}
			}
		}
		if blank {
			continue
		}
		if count > 0 {
			d.write("|")
		}
		d.text(content)
		for part := range content.Elements() {
			d.text(part.Get("text"))
		}
		count++
		if count == 3 {
			break
		}
	}
	if count == 0 {
		return ""
	}
	return d.sum(8)
}

// IsTrimSpace matches ECMAScript String.trim, including BOM but not NEL.
func IsTrimSpace(r rune) bool {
	return r == '\ufeff' || r != '\u0085' && unicode.IsSpace(r)
}

func isBlank(v jsondoc.Value) bool {
	for chunk := range v.Text().Chunks {
		if strings.TrimLeftFunc(chunk, IsTrimSpace) != "" {
			return false
		}
	}
	return true
}
