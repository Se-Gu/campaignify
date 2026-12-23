package content

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRender(t *testing.T) {
	e := NewEngine(nil)
	vars := Vars{"first_name": "Ayşe", "last_name": "Yılmaz", "city": ""}
	for _, tc := range []struct{ name, tpl, want string }{
		{"value", "Merhaba {{first_name}}!", "Merhaba Ayşe!"},
		{"value wins over fallback", "{{first_name|Merhaba}}", "Ayşe"},
		{"empty value uses the fallback", "{{city|Türkiye}}", "Türkiye"},
		{"empty value and no fallback", "[{{city}}]", "[]"},
		{"empty fallback", "[{{city|}}]", "[]"},
		{"absent value uses the fallback", "{{first_name}}", "Ayşe"},
		{"several", "{{first_name}} {{last_name}} {{city|x}}", "Ayşe Yılmaz x"},
		{"no placeholders", "Sepetin seni bekliyor.", "Sepetin seni bekliyor."},
		{"empty template", "", ""},
		{"unknown name renders its fallback only", "{{email|yok}}", "yok"},
		{"unknown name without fallback", "a{{email}}b", "ab"},
		{"malformed stays as typed", "{{First_Name}} {{first_name", "{{First_Name}} {{first_name"},
		{"fallback keeps spaces and accents", "{{city|Değerli müşterimiz}}", "Değerli müşterimiz"},
	} {
		if got := e.Render(tc.tpl, vars); got != tc.want {
			t.Errorf("%s: Render(%q) = %q, want %q", tc.name, tc.tpl, got, tc.want)
		}
	}
	if got := e.Render("{{first_name|x}}", Vars{"first_name": "  "}); got != "x" {
		t.Errorf("a blank value should use the fallback, got %q", got)
	}
	// A value is inserted once: what it contains is not parsed again.
	if got := e.Render("{{first_name}} {{city|c}}", Vars{"first_name": "{{city}}"}); got != "{{city}} c" {
		t.Errorf("value containing a placeholder: %q", got)
	}
	// A value cannot reach a placeholder that is not whitelisted.
	if got := e.Render("{{email}}", Vars{"email": "a@b.c"}); got != "" {
		t.Errorf("unknown placeholder got a value: %q", got)
	}
}

func TestRenderEmailHTMLShape(t *testing.T) {
	e := NewEngine(nil)
	for _, tc := range []struct{ name, subject, body, want string }{
		{"paragraphs and line breaks", "Konu", "Bir\n\nİki\nüç\n\nDört",
			`<!DOCTYPE html><html><head><meta charset="utf-8"><title>Konu</title></head><body><p>Bir</p><p>İki<br>üç</p><p>Dört</p></body></html>`},
		{"extra blank lines make no empty paragraphs", "K", "\n\nBir\n\n\n\nİki\n\n",
			`<!DOCTYPE html><html><head><meta charset="utf-8"><title>K</title></head><body><p>Bir</p><p>İki</p></body></html>`},
		{"windows line endings", "K", "Bir\r\n\r\nİki\r\nüç",
			`<!DOCTYPE html><html><head><meta charset="utf-8"><title>K</title></head><body><p>Bir</p><p>İki<br>üç</p></body></html>`},
		{"placeholders", "{{first_name|Merhaba}}!", "Selam {{first_name}}",
			`<!DOCTYPE html><html><head><meta charset="utf-8"><title>Ayşe!</title></head><body><p>Selam Ayşe</p></body></html>`},
	} {
		if got := e.RenderEmailHTML(tc.subject, tc.body, Vars{"first_name": "Ayşe"}); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

// Markup in the copy or in a recipient's value is text.
func TestRenderEmailHTMLEscapes(t *testing.T) {
	e := NewEngine(nil)
	evil := `<script>alert("x")</script> & 'y' </title></head><body onload=x>`
	out := e.RenderEmailHTML("<b>"+evil+"{{first_name}}", evil+"\n"+evil+"\n\n{{first_name}}", Vars{"first_name": evil})
	onlyOurTags(t, out)
	if strings.Contains(out, "<script") || strings.Contains(out, "onload=x>") {
		t.Errorf("markup survived: %s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; &amp; &#39;y&#39;") {
		t.Errorf("escaped text missing: %s", out)
	}
	// A line break in a value cannot break the one-line title.
	out = e.RenderEmailHTML("{{first_name}}", "x", Vars{"first_name": "a\nb"})
	if !strings.Contains(out, "<title>a b</title>") {
		t.Errorf("title: %s", out)
	}
}

// The preview fixture is what the API returns for these templates (the
// campaign-ready fixture's copy) and this recipient: our engine reproduces
// the rendered texts, the lengths, the encoding, the part count and the
// HTML byte for byte.
func TestRenderMatchesThePreviewFixture(t *testing.T) {
	var ready struct {
		Content Content `json:"content"`
	}
	readJSON(t, "../../../contracts/fixtures/http/campaign-ready.json", &ready)
	var preview struct {
		Samples []struct {
			Name string `json:"name"`
			SMS  *struct {
				Text     string `json:"text"`
				Length   int    `json:"length"`
				Encoding string `json:"encoding"`
				Parts    int    `json:"parts"`
			} `json:"sms"`
			Email *struct {
				Subject       string `json:"subject"`
				SubjectLength int    `json:"subject_length"`
				Body          string `json:"body"`
				HTML          string `json:"html"`
			} `json:"email"`
		} `json:"samples"`
	}
	readJSON(t, "../../../contracts/fixtures/http/preview.json", &preview)

	e := NewEngine(nil)
	checked := 0
	for _, s := range preview.Samples {
		first, _, _ := strings.Cut(s.Name, " ")
		v := Vars{"first_name": first}
		if s.SMS != nil {
			text := e.Render(ready.Content.SMS, v)
			info := RenderedSMSInfo(text)
			if text != s.SMS.Text || utf8.RuneCountInString(text) != s.SMS.Length ||
				string(info.Encoding) != s.SMS.Encoding || info.Parts != s.SMS.Parts {
				t.Errorf("%s sms: %q (%d, %s, %d parts), fixture %+v", s.Name, text, utf8.RuneCountInString(text), info.Encoding, info.Parts, *s.SMS)
			}
			checked++
		}
		if s.Email != nil {
			subject := e.Render(ready.Content.EmailSubject, v)
			body := e.Render(ready.Content.EmailBody, v)
			html := e.RenderEmailHTML(ready.Content.EmailSubject, ready.Content.EmailBody, v)
			if subject != s.Email.Subject || utf8.RuneCountInString(subject) != s.Email.SubjectLength ||
				body != s.Email.Body || html != s.Email.HTML {
				t.Errorf("%s email:\n subject %q\n body %q\n html %s\nfixture %+v", s.Name, subject, body, html, *s.Email)
			}
			checked++
		}
	}
	if checked < 2 {
		t.Fatalf("only %d fixture messages checked", checked)
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// --- fuzzing -------------------------------------------------------------------

var ourTags = []string{
	"<!DOCTYPE html>", "<html>", "</html>", "<head>", "</head>", `<meta charset="utf-8">`,
	"<title>", "</title>", "<body>", "</body>", "<p>", "</p>", "<br>",
}

var entityAt = regexp.MustCompile(`^&(?:amp|lt|gt|#34|#39);`)

// onlyOurTags asserts the escaping property: with the tags the template
// writes removed, no markup character is left, and every "&" starts one of
// the entities html.EscapeString writes.
func onlyOurTags(t *testing.T, out string) {
	t.Helper()
	s := out
	for _, tag := range ourTags {
		s = strings.ReplaceAll(s, tag, "")
	}
	if i := strings.IndexAny(s, "<>\"'"); i >= 0 {
		t.Fatalf("unescaped %q in %q", s[i], out)
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '&' && !entityAt.MatchString(s[i:]) {
			t.Fatalf("bare & at %d in %q", i, out)
		}
	}
	if n, m := strings.Count(out, "<p>"), strings.Count(out, "</p>"); n != m {
		t.Fatalf("%d <p> but %d </p> in %q", n, m, out)
	}
	if !strings.HasPrefix(out, `<!DOCTYPE html><html><head><meta charset="utf-8"><title>`) || !strings.HasSuffix(out, "</body></html>") {
		t.Fatalf("frame is broken: %q", out)
	}
}

// FuzzRender throws arbitrary templates and recipient values at the
// parser, validator, counters and renderers. It never panics; the HTML
// never holds markup but its own tags; and the worst case is a real upper
// bound: when the copy validates, no recipient whose values are within the
// stated lengths gets a message over the limit. Under plain `go test` it
// runs its seeds; `go test -fuzz=FuzzRender ./internal/content` explores.
func FuzzRender(f *testing.F) {
	for _, s := range []string{
		"", "plain", "{{first_name}}", "{{first_name|Merhaba}}", "{{city|}}", "{{x}}", "{{", "}}", "{", "}", "{{{a}}}",
		"{{first_name|{{city}}}}", "<script>alert(1)</script>", "a & b < c > d \" e ' f", "\n\n\n", "a\nb\n\nc", "\r\n",
		"https://evil.com", "ş🎉\x00\xff", strings.Repeat("{{first_name}}", 20), "{{first_name|" + strings.Repeat("ü", 200) + "}}",
	} {
		f.Add(s, s, s, s)
	}
	f.Add("{{first_name}}", "Merhaba {{city|x}}\n\nSevgiler", "<b>Ayşe</b>", "İstanbul & <i>")
	e := NewEngine([]string{"ornek.com"})
	f.Fuzz(func(t *testing.T, sms, body, first, city string) {
		vars := Vars{"first_name": first, "city": city}
		// The audience's longest values, so every recipient is within them.
		lengths := PlaceholderLengths{"first_name": utf8.RuneCountInString(first), "last_name": 0, "city": utf8.RuneCountInString(city)}
		c := Content{SMS: sms, EmailSubject: sms, EmailBody: body}

		onlyOurTags(t, e.RenderEmailHTML(sms, body, vars))
		onlyOurTags(t, e.RenderEmailHTML(body, sms, nil))

		m := e.Measure(c, lengths)
		info := m.SMSInfo
		if info.NonGSM == nil || (info.Encoding == GSM7) != (len(info.NonGSM) == 0) {
			t.Fatalf("sms info inconsistent: %+v", info)
		}
		if (info.Units == 0) != (info.Parts == 0) {
			t.Fatalf("units %d but parts %d", info.Units, info.Parts)
		}
		for _, fm := range []FieldMeasure{m.SMS, m.EmailSubject, m.EmailBody} {
			if fm.Length < 0 || fm.WorstCase < 0 {
				t.Fatalf("negative measure %+v", fm)
			}
		}

		errs := e.Validate(c, lengths)
		for _, field := range Fields() {
			rendered := e.Render(c.Get(field), vars)
			n := utf8.RuneCountInString(rendered)
			if w := m.worst(field); n > w {
				t.Fatalf("%s renders to %d code points, over its worst case %d: %q", field, n, w, rendered)
			}
			if errs == nil && n > Limit(field) {
				t.Fatalf("valid %s renders to %d code points, limit %d", field, n, Limit(field))
			}
		}
		// Decode of the same copy never disagrees with Validate. (JSON
		// replaces invalid UTF-8 on the way, which Validate rejects.)
		if utf8.ValidString(sms) && utf8.ValidString(body) {
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			_, derrs := e.Decode(raw, lengths)
			if (derrs == nil) != (errs == nil) {
				t.Fatalf("Decode %v, Validate %v", derrs, errs)
			}
		}
	})
}

// worst returns one field's worst-case length from a measurement.
func (m Measurement) worst(f Field) int {
	switch f {
	case FieldSMS:
		return m.SMS.WorstCase
	case FieldEmailSubject:
		return m.EmailSubject.WorstCase
	default:
		return m.EmailBody.WorstCase
	}
}
