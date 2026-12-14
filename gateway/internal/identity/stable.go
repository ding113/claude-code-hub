// Package identity reproduces CCH's session, prefix-affinity and replay keys
// from a read-only request without serializing a second copy of its contents.
package identity

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"hash"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/CCH-HQ/llm-routing-core/jsondoc"
	"github.com/CCH-HQ/llm-routing-core/jsonview"
)

// Identity calculation is optional. Skip it for pathological nesting or
// extremely wide objects instead of allocating unbounded sort space per
// request. Arrays and string contents are streamed.
const (
	maxDepth       = 1024
	maxSortEntries = 64 << 10
)

var errUnsupported = errors.New("cannot compute an unambiguous CCH request identity")

// StableHash hashes the same bytes as stableStringify in src/lib/request-identity.ts.
// Changes are applied at the top level. A missing value deletes the key, a null
// value keeps it. The caller must bypass replay on error.
func StableHash(root jsondoc.Value, changes map[string]jsondoc.Value) (string, error) {
	// JSON.parse and jsondoc disagree on duplicate members and isolated
	// surrogate escapes. Neither can be merged into a different replay key.
	if len(changes) > 0 && !root.IsObject() || !validForReplay(root) {
		return "", errUnsupported
	}
	for key, value := range changes {
		if !utf8.ValidString(key) || value.Exists() && !validForReplay(value) {
			return "", errUnsupported
		}
	}
	d := digest{h: sha256.New()}
	d.stable(root, changes, 0)
	if d.invalid {
		return "", errUnsupported
	}
	return d.sum(sha256.Size), nil
}

func validForReplay(v jsondoc.Value) bool {
	// Reuse the core's duplicate-key index. jsontext only needs to verify
	// Unicode, without holding a second copy of every member name.
	return jsontext.Value(v.Raw()).IsValid(jsontext.AllowDuplicateNames(true)) && !v.Doc().Index().Duplicate()
}

type member struct {
	key   string
	value jsondoc.Value
}

type digest struct {
	h       hash.Hash
	sumBuf  [sha256.Size]byte
	n       int
	invalid bool
	scratch []byte
	fields  []member
}

func (d *digest) write(s string) {
	d.h.Write(jsonview.Bytes(s))
	d.n += len(s)
}

func (d *digest) text(v jsondoc.Value) {
	for chunk := range v.Text().Chunks {
		d.write(chunk)
	}
}

func (d *digest) sum(size int) string {
	return hex.EncodeToString(d.h.Sum(d.sumBuf[:0])[:size])
}

func (d *digest) addField(name string, value jsondoc.Value) bool {
	if len(d.fields) == maxSortEntries {
		d.invalid = true
		return false
	}
	d.fields = append(d.fields, member{name, value})
	return true
}

// JavaScript sorts keys and tool names by UTF-16 code units. Supplementary
// characters sort just before U+E000, in their normal code point order.
func compareNames(a, b string) int {
	order := func(r rune) rune {
		if r >= 0xe000 && r <= 0xffff {
			return r + utf8.MaxRune
		}
		return r
	}
	for len(a) > 0 && len(b) > 0 {
		x, sizeA := utf8.DecodeRuneInString(a)
		y, sizeB := utf8.DecodeRuneInString(b)
		if x != y {
			return cmp.Compare(order(x), order(y))
		}
		a, b = a[sizeA:], b[sizeB:]
	}
	return cmp.Compare(len(a), len(b))
}

// Re-escape decoded pieces in the minimal JSON form used by JSON.stringify.
// jsondoc may yield an entire multi-megabyte run even for escaped strings.
func (d *digest) quotedContent(s string) {
	for len(s) != 0 {
		n := min(len(s), 16<<10)
		for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
			n--
		}
		if n == 0 {
			d.invalid = true
			return
		}
		var err error
		d.scratch, err = jsontext.AppendQuote(d.scratch[:0], s[:n])
		if err != nil {
			d.invalid = true
			return
		}
		d.write(jsonview.Of(d.scratch[1 : len(d.scratch)-1]))
		s = s[n:]
	}
}

func (d *digest) stable(v jsondoc.Value, changes map[string]jsondoc.Value, depth int) {
	if d.invalid || depth > maxDepth {
		d.invalid = true
		return
	}
	switch {
	case v.IsObject() || v.IsArray() && len(changes) > 0:
		// Keep only the sort keys and immutable views along the active
		// path. Do not build a second object graph for a large message.
		start := len(d.fields)
		for name, child := range v.Members() {
			if _, changed := changes[name]; !changed && !d.addField(name, child) {
				return
			}
		}
		// stripVolatileKeys uses Object.entries. An unexpected array in a
		// Gemini part therefore becomes an object with decimal index keys.
		for child := range v.Elements() {
			if !d.addField(strconv.Itoa(len(d.fields)-start), child) {
				return
			}
		}
		for name, value := range changes {
			if value.Exists() && !d.addField(name, value) {
				return
			}
		}
		fields := d.fields[start:]
		slices.SortFunc(fields, func(a, b member) int { return compareNames(a.key, b.key) })
		d.write("{")
		for i, m := range fields {
			if i != 0 {
				d.write(",")
			}
			d.write("\"")
			d.quotedContent(m.key)
			d.write("\":")
			d.stable(m.value, nil, depth+1)
		}
		d.write("}")
		d.fields = d.fields[:start]
	case v.IsArray():
		d.write("[")
		first := true
		for child := range v.Elements() {
			if !first {
				d.write(",")
			}
			first = false
			d.stable(child, nil, depth+1)
		}
		d.write("]")
	case v.Kind() == jsondoc.Number:
		n, err := strconv.ParseFloat(jsonview.Of(v.Raw()), 64)
		switch {
		case err != nil:
			d.invalid = true
		case n == 0:
			d.write("0") // JSON.stringify(-0) is "0"
		default:
			d.scratch = jsontext.AppendFloat(d.scratch[:0], n, 64)
			d.write(jsonview.Of(d.scratch))
		}
	case v.IsString():
		if !v.Text().Escaped() {
			d.write(jsonview.Of(v.Raw()))
			return
		}
		d.write("\"")
		for chunk := range v.Text().Chunks {
			d.quotedContent(chunk)
		}
		d.write("\"")
	case !v.Exists():
		d.write("null")
	default:
		d.write(jsonview.Of(v.Raw()))
	}
}
