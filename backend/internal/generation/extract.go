package generation

import (
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/content"
)

// extractor turns the raw JSON text deltas of a content generation, such as
// `{"sms":"Merha` then `ba"}`, into decoded per-field text deltas while the
// model is still writing (architecture §5, step 2.2). It understands exactly
// what the content schema allows: one flat object of string values. Anything
// else stops the extraction silently; the final strict decode of the whole
// text is what decides validity, never the extractor.
//
// It never splits a multi-byte character across deltas, and decodes escapes
// (including \uXXXX surrogate pairs) even when a chunk boundary falls inside
// them.
type extractor struct {
	state   exState
	key     []byte
	wanted  bool          // the current value belongs to a content field
	field   content.Field // that field
	hex     []byte        // digits of a \u escape
	high    rune          // a pending high surrogate, or 0
	pending []byte        // decoded bytes not yet emitted
	out     []fieldDelta
}

type exState int

const (
	exStart exState = iota
	exKeyOrEnd
	exKey
	exKeyEscape
	exColon
	exValueStart
	exString
	exEscape
	exHex
	exAfterValue
	exDone // the object closed, or the input left the expected shape
)

type fieldDelta struct {
	field content.Field
	text  string
}

var contentFields = func() map[string]content.Field {
	m := map[string]content.Field{}
	for _, f := range content.Fields() {
		m[string(f)] = f
	}
	return m
}()

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

// feed consumes one raw delta and returns the decoded text it completed,
// merged per field, in order.
func (x *extractor) feed(chunk string) []fieldDelta {
	x.out = nil
	for i := 0; i < len(chunk); i++ {
		x.step(chunk[i])
	}
	x.emit(false)
	return x.out
}

func (x *extractor) step(b byte) {
	switch x.state {
	case exStart:
		if b == '{' {
			x.state = exKeyOrEnd
		} else if !isSpace(b) {
			x.state = exDone
		}
	case exKeyOrEnd:
		switch {
		case b == '"':
			x.key, x.state = x.key[:0], exKey
		case b == '}':
			x.state = exDone
		case !isSpace(b) && b != ',':
			x.state = exDone
		}
	case exKey:
		switch b {
		case '\\':
			x.state = exKeyEscape
		case '"':
			x.state = exColon
		default:
			x.key = append(x.key, b)
		}
	case exKeyEscape:
		x.key = append(x.key, b) // field names never need escapes; keep it simple
		x.state = exKey
	case exColon:
		if b == ':' {
			x.state = exValueStart
		} else if !isSpace(b) {
			x.state = exDone
		}
	case exValueStart:
		if b == '"' {
			x.field, x.wanted = contentFields[string(x.key)]
			x.state = exString
		} else if !isSpace(b) {
			x.state = exDone // not a string: the final decode reports it
		}
	case exString:
		switch b {
		case '\\':
			x.state = exEscape
		case '"':
			x.flushHigh()
			x.emit(true)
			x.wanted, x.state = false, exAfterValue
		default:
			x.flushHigh()
			x.appendBytes(b)
		}
	case exEscape:
		x.state = exString
		var r byte
		switch b {
		case 'u':
			x.hex, x.state = x.hex[:0], exHex
			return
		case 'n':
			r = '\n'
		case 't':
			r = '\t'
		case 'r':
			r = '\r'
		case 'b':
			r = '\b'
		case 'f':
			r = '\f'
		default: // '"', '\\', '/', and anything invalid kept as is
			r = b
		}
		x.flushHigh()
		x.appendBytes(r)
	case exHex:
		x.hex = append(x.hex, b)
		if len(x.hex) < 4 {
			return
		}
		x.state = exString
		v, err := strconv.ParseUint(string(x.hex), 16, 16)
		if err != nil {
			x.flushHigh()
			x.appendRune(utf8.RuneError)
			return
		}
		x.unicodeEscape(rune(v))
	case exAfterValue:
		switch {
		case b == ',':
			x.state = exKeyOrEnd
		case b == '}':
			x.state = exDone
		case !isSpace(b):
			x.state = exDone
		}
	case exDone:
	}
}

// unicodeEscape handles one \uXXXX unit, pairing surrogates.
func (x *extractor) unicodeEscape(r rune) {
	if x.high != 0 {
		high := x.high
		x.high = 0
		if utf16.IsSurrogate(r) && r >= 0xDC00 {
			x.appendRune(utf16.DecodeRune(high, r))
			return
		}
		x.appendRune(utf8.RuneError) // a high surrogate without its low half
	}
	switch {
	case r >= 0xD800 && r < 0xDC00:
		x.high = r
	case utf16.IsSurrogate(r):
		x.appendRune(utf8.RuneError) // a lone low surrogate
	default:
		x.appendRune(r)
	}
}

func (x *extractor) flushHigh() {
	if x.high != 0 {
		x.high = 0
		x.appendRune(utf8.RuneError)
	}
}

func (x *extractor) appendBytes(b byte) {
	if x.wanted {
		x.pending = append(x.pending, b)
	}
}

func (x *extractor) appendRune(r rune) {
	if x.wanted {
		x.pending = utf8.AppendRune(x.pending, r)
	}
}

// emit moves pending text into out. Unless final, it holds back an
// incomplete multi-byte character at the end, to be completed by the next
// chunk.
func (x *extractor) emit(final bool) {
	if !x.wanted || len(x.pending) == 0 {
		if final {
			x.pending = x.pending[:0]
		}
		return
	}
	cut := len(x.pending)
	if !final {
		cut = completePrefix(x.pending)
	}
	if cut == 0 {
		return
	}
	text := string(x.pending[:cut])
	if final {
		text = toValidUTF8(text)
	}
	x.pending = append(x.pending[:0], x.pending[cut:]...)
	if n := len(x.out); n > 0 && x.out[n-1].field == x.field {
		x.out[n-1].text += text
	} else {
		x.out = append(x.out, fieldDelta{field: x.field, text: text})
	}
}

// completePrefix returns the length of b without a trailing incomplete
// UTF-8 sequence.
func completePrefix(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:]) {
				return len(b)
			}
			return i
		}
	}
	return len(b)
}

// toValidUTF8 replaces invalid bytes like encoding/json does.
func toValidUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		out = append(out, r) // invalid bytes decode as RuneError
	}
	return string(out)
}
