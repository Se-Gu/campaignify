package content

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// validateField checks every rule of architecture §7.3 for one field, in
// this order: empty, placeholder syntax, characters, URLs, worst-case
// length. All problems of a field are reported together, so a repair
// attempt (or the marketer) fixes them in one pass.
func (e *engine) validateField(f Field, text string, lengths PlaceholderLengths) validation.Errors {
	if strings.TrimSpace(text) == "" {
		return validation.Errors{{Path: string(f), Code: validation.CodeRequired, Message: fmt.Sprintf("%s is empty", f)}}
	}
	parts, errs := parseTemplate(f, text)
	errs = append(errs, checkCharacters(f, text)...)
	errs = append(errs, e.checkURLs(f, text, parts)...)
	if n := worstCase(parts, lengths); n > Limit(f) {
		errs = append(errs, validation.FieldError{Path: string(f), Code: validation.CodeTooLong,
			Message: fmt.Sprintf("%s is %d characters after worst-case rendering (each placeholder counted as its longest value or its fallback); the limit is %d", f, n, Limit(f))})
	}
	return errs
}

// --- characters ----------------------------------------------------------------

// forbidden reports whether r is a control character that no field may
// hold: C0 and C1 controls, the Unicode line and paragraph separators, and
// the bidirectional overrides and isolates (text that displays in a
// different order than it is written). \n, and \t in the body, are decided
// by the caller.
func forbidden(r rune) bool {
	return unicode.IsControl(r) ||
		r == '\u2028' || r == '\u2029' ||
		(r >= '\u202A' && r <= '\u202E') || (r >= '\u2066' && r <= '\u2069')
}

// checkCharacters reports control characters, invalid UTF-8 and, in the
// subject, line breaks. Each kind is reported once per field.
func checkCharacters(f Field, text string) validation.Errors {
	var errs validation.Errors
	var sawNewline, sawControl, sawInvalid bool
	for i, r := range text {
		switch {
		case r == utf8.RuneError && !strings.HasPrefix(text[i:], "\uFFFD"):
			if !sawInvalid {
				sawInvalid = true
				errs = append(errs, validation.FieldError{Path: string(f), Code: CodeControlCharacter,
					Message: fmt.Sprintf("%s contains bytes that are not valid UTF-8", f)})
			}
		case r == '\n' && f != FieldEmailSubject:
			// A line break is fine in the SMS and the body.
		case (r == '\n' || r == '\r') && f == FieldEmailSubject:
			if !sawNewline {
				sawNewline = true
				errs = append(errs, validation.FieldError{Path: string(f), Code: CodeNewlineInSubject,
					Message: "the email subject must be one line: remove the line break"})
			}
		case r == '\t' && f == FieldEmailBody:
			// A tab is fine in the body only.
		case forbidden(r):
			if !sawControl {
				sawControl = true
				errs = append(errs, validation.FieldError{Path: string(f), Code: CodeControlCharacter,
					Message: fmt.Sprintf("%s contains the control character U+%04X; remove it", f, r)})
			}
		}
	}
	return errs
}

// --- URLs ----------------------------------------------------------------------

// urlPattern finds what reads as a link: anything with a scheme and "://",
// an address starting with "www.", or a bare domain followed by a path
// ("ornek.com/kampanya"). A bare domain with no path ("ornek.com") is
// plain prose and is not matched. Labels and the TLD may be any letters, so
// an internationalised domain ("örnek.рф/promo") is a link too; there is no
// \b before it because RE2's \b only knows ASCII word characters.
var urlPattern = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.\-]*://|\bwww\.)\S*|(?:[\p{L}\p{N}\-]+\.)+\p{L}{2,}/\S*`)

// checkURLs rejects every URL whose host is not an allowlisted domain or
// one of its subdomains. It looks at the template as typed and at the
// template with every placeholder replaced by its fallback, so a fallback
// cannot assemble a URL that the typed text does not show
// ("htt{{first_name|ps}}://…").
func (e *engine) checkURLs(f Field, text string, parts []part) validation.Errors {
	var rejected []string
	seen := map[string]bool{}
	for _, s := range []string{text, fallbackText(parts)} {
		for _, u := range urlPattern.FindAllString(s, -1) {
			if !seen[u] && !e.urlAllowed(u) {
				seen[u] = true
				rejected = append(rejected, u)
			}
		}
	}
	if len(rejected) == 0 {
		return nil
	}
	msg := fmt.Sprintf("%s contains %q, a URL that is not allowed", f, rejected[0])
	if len(rejected) > 1 {
		msg = fmt.Sprintf("%s contains %d URLs that are not allowed, for example %q", f, len(rejected), rejected[0])
	}
	if len(e.urlAllowlist) == 0 {
		msg += "; the copy may not contain URLs"
	} else {
		msg += "; allowed domains: " + strings.Join(e.urlAllowlist, ", ")
	}
	return validation.Errors{{Path: string(f), Code: CodeURLNotAllowed, Message: msg}}
}

// urlAllowed reports whether u's host is an allowlisted domain or a
// subdomain of one.
func (e *engine) urlAllowed(u string) bool {
	host := urlHost(u)
	if host == "" || strings.ContainsAny(host, "{}|") {
		return false
	}
	for _, d := range e.urlAllowlist {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// urlHost returns the lowercase host of a URL-like string: no scheme, user
// info, port, path or trailing punctuation. A backslash ends the authority
// as a slash does, because browsers treat them alike.
func urlHost(u string) string {
	s := u
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, `/?#\`); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.LastIndex(s, ":"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimRight(strings.ToLower(s), ".,;:!?)]}'\"")
}

// normaliseAllowlist lowercases the configured domains and drops blanks and
// a leading "." or "*.".
func normaliseAllowlist(domains []string) []string {
	var out []string
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(d))
		d = strings.TrimPrefix(strings.TrimPrefix(d, "*"), ".")
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}
