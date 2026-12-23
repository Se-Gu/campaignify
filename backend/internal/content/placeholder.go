package content

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Placeholder syntax (types.go): {{name}} or {{name|fallback}}.
//
//   - name is lowercase ASCII letters, digits and "_", starting with a
//     letter, and must be on the whitelist (Placeholders);
//   - the fallback is anything without "{", "}" or "|", and may be empty;
//   - nothing else is allowed inside the braces, no spaces around the name;
//   - a "{{" without its "}}", a "}}" without its "{{" and a single "{" or
//     "}" are errors, so a half-written placeholder never reaches a
//     customer as raw text.
//
// parseTemplate always returns parts that cover the whole text, even for a
// malformed template: broken pieces become literal text, so the counters
// can still measure what the marketer typed. Unknown names stay placeholder
// parts (known=false) and count as an empty value.

// part is a run of literal text or one placeholder.
type part struct {
	placeholder bool
	text        string // literal text (for a malformed placeholder: its source)
	name        string
	fallback    string
	known       bool // name is on the whitelist
}

// parseTemplate splits text into literal runs and placeholders. f is used
// only for error paths and messages.
func parseTemplate(f Field, text string) ([]part, validation.Errors) {
	var (
		parts []part
		errs  validation.Errors
		lit   strings.Builder
	)
	flush := func() {
		if lit.Len() > 0 {
			parts = append(parts, part{text: lit.String()})
			lit.Reset()
		}
	}
	bad := func(code, format string, a ...any) {
		e := validation.FieldError{Path: string(f), Code: code, Message: fmt.Sprintf(format, a...)}
		if !slices.Contains(errs, e) {
			errs = append(errs, e)
		}
	}

	rest := text
	for rest != "" {
		k := strings.IndexAny(rest, "{}")
		if k < 0 {
			lit.WriteString(rest)
			break
		}
		lit.WriteString(rest[:k])
		rest = rest[k:]

		switch {
		case strings.HasPrefix(rest, "}}"):
			bad(CodeMalformedPlaceholder, "%s has a \"}}\" without a matching \"{{\"", f)
			lit.WriteString("}}")
			rest = rest[2:]

		case strings.HasPrefix(rest, "{{"):
			end := strings.Index(rest[2:], "}}")
			if end < 0 {
				bad(CodeMalformedPlaceholder, "%s has a \"{{\" without a closing \"}}\"", f)
				lit.WriteString(rest)
				rest = ""
				continue
			}
			inner := rest[2 : 2+end]
			if strings.Contains(inner, "{") {
				// A second opener before the first closer: the first "{{"
				// never closes. Rescan after it so the inner one is judged.
				bad(CodeMalformedPlaceholder, "%s has a \"{{\" without a closing \"}}\"", f)
				lit.WriteString("{{")
				rest = rest[2:]
				continue
			}
			src := rest[:end+4]
			rest = rest[end+4:]

			name, fallback, problem := parsePlaceholder(inner)
			if problem != "" {
				bad(CodeMalformedPlaceholder, "%s has the malformed placeholder %s: %s", f, src, problem)
				lit.WriteString(src)
				continue
			}
			flush()
			known := slices.Contains(Placeholders, name)
			if !known {
				bad(CodeUnknownPlaceholder, "%s uses {{%s}}, which is not a known placeholder; use one of %s",
					f, name, placeholderList())
			}
			parts = append(parts, part{placeholder: true, name: name, fallback: fallback, known: known})

		default: // a single brace
			bad(CodeMalformedPlaceholder, "%s has a single %q; write placeholders as {{name}} or {{name|fallback}}",
				f, rest[:1])
			lit.WriteString(rest[:1])
			rest = rest[1:]
		}
	}
	flush()
	return parts, errs
}

// parsePlaceholder splits the text between "{{" and "}}" (which holds no
// "{") into name and fallback. problem is "" when it is well formed.
func parsePlaceholder(inner string) (name, fallback, problem string) {
	name, fallback, _ = strings.Cut(inner, "|")
	switch {
	case !validName(name):
		return "", "", "the name must be lowercase letters, digits and _ with no spaces, for example {{first_name}}"
	case strings.Contains(fallback, "|"):
		return "", "", "a placeholder has at most one fallback"
	case strings.Contains(fallback, "}"):
		return "", "", "the fallback may not contain {, } or |"
	}
	return name, fallback, ""
}

// validName reports whether s is lowercase snake_case ASCII.
func validName(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func placeholderList() string {
	names := make([]string, len(Placeholders))
	for i, n := range Placeholders {
		names[i] = "{{" + n + "}}"
	}
	return strings.Join(names, ", ")
}

// worstCase is the length in code points with every placeholder replaced
// by max(its longest real value, its fallback). An unknown name has no
// real values.
func worstCase(parts []part, lengths PlaceholderLengths) int {
	n := 0
	for _, p := range parts {
		if !p.placeholder {
			n += utf8.RuneCountInString(p.text)
			continue
		}
		n += max(lengths[p.name], utf8.RuneCountInString(p.fallback))
	}
	return n
}

// fallbackText is the template with every placeholder replaced by its
// fallback: what a recipient with no value would read.
func fallbackText(parts []part) string {
	var b strings.Builder
	for _, p := range parts {
		if p.placeholder {
			b.WriteString(p.fallback)
		} else {
			b.WriteString(p.text)
		}
	}
	return b.String()
}
