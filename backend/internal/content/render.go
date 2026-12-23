package content

import (
	"html"
	"strings"
)

// Render replaces each placeholder with the recipient's value, or with its
// fallback when the value is empty (or only spaces), or with "" when there
// is neither. It never fails, so a preview can show a template that does
// not validate: a malformed placeholder stays as typed, and an unknown name
// renders as its fallback because it has no value. Values are inserted
// once: a value that itself reads "{{city}}" is text, not a placeholder.
func (e *engine) Render(template string, v Vars) string {
	parts, _ := parseTemplate("", template)
	var b strings.Builder
	for _, p := range parts {
		switch {
		case !p.placeholder:
			b.WriteString(p.text)
		case p.known && strings.TrimSpace(v[p.name]) != "":
			b.WriteString(v[p.name])
		default:
			b.WriteString(p.fallback)
		}
	}
	return b.String()
}

// RenderEmailHTML renders the subject and the body into the fixed HTML
// email. The body is plain text: a blank line starts a paragraph, a single
// line break becomes <br>. Everything that comes from the copy or from a
// recipient's values goes through html.EscapeString after rendering, so
// text can never become markup; the only tags are the ones written here.
func (e *engine) RenderEmailHTML(subject, body string, v Vars) string {
	title := html.EscapeString(oneLine(e.Render(subject, v)))

	text := strings.ReplaceAll(e.Render(body, v), "\r\n", "\n")
	var paras []string
	for _, p := range strings.Split(text, "\n\n") {
		p = strings.Trim(p, "\n")
		if strings.TrimSpace(p) == "" {
			continue
		}
		lines := strings.Split(p, "\n")
		for i, l := range lines {
			lines[i] = html.EscapeString(l)
		}
		paras = append(paras, "<p>"+strings.Join(lines, "<br>")+"</p>")
	}
	return `<!DOCTYPE html><html><head><meta charset="utf-8"><title>` + title +
		`</title></head><body>` + strings.Join(paras, "") + `</body></html>`
}

// oneLine turns line breaks into spaces: a title is one line even when a
// recipient's value holds a line break.
func oneLine(s string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
}
