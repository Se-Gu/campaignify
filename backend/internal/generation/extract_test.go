package generation

import (
	"encoding/json"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/content"
)

// Raw model output with everything that can straddle a chunk boundary:
// multi-byte characters, simple escapes, \u escapes, a surrogate pair, and
// a field the extractor must ignore.
const tricky = " {\"sms\" : \"Merhaba \\\"Şule\\\" 😀\\nİyi günler\", \"extra\":\"skip me\"," +
	"\"email_subject\":\"a\\u00e7\\ud83d\\ude00b\\/c\",\n\"email_body\":\"line1\\n\\nline2 \\\\ {{first_name|Ece}}\"}"

func extractAll(chunks []string) map[content.Field]string {
	var x extractor
	got := map[content.Field]string{}
	for _, c := range chunks {
		for _, d := range x.feed(c) {
			got[d.field] += d.text
		}
	}
	return got
}

func want(t *testing.T) map[content.Field]string {
	t.Helper()
	var c content.Content
	if err := json.Unmarshal([]byte(tricky), &c); err != nil {
		t.Fatal(err)
	}
	return map[content.Field]string{
		content.FieldSMS: c.SMS, content.FieldEmailSubject: c.EmailSubject, content.FieldEmailBody: c.EmailBody,
	}
}

// Whatever the chunking, the extracted text equals what encoding/json
// decodes from the whole output.
func TestExtractorMatchesDecoderForEveryChunking(t *testing.T) {
	w := want(t)
	b := []byte(tricky)
	for size := 1; size <= len(b); size++ {
		var chunks []string
		for i := 0; i < len(b); i += size {
			chunks = append(chunks, string(b[i:min(i+size, len(b))]))
		}
		got := extractAll(chunks)
		for f, text := range w {
			if got[f] != text {
				t.Fatalf("chunk size %d, %s: got %q, want %q", size, f, got[f], text)
			}
		}
	}
	for cut := 0; cut <= len(b); cut++ {
		got := extractAll([]string{string(b[:cut]), string(b[cut:])})
		for f, text := range w {
			if got[f] != text {
				t.Fatalf("cut at %d, %s: got %q, want %q", cut, f, got[f], text)
			}
		}
	}
}

// No delta ever carries a broken character, even when a byte-sized chunk
// ends inside one.
func TestExtractorNeverEmitsBrokenCharacters(t *testing.T) {
	var x extractor
	for i := 0; i < len(tricky); i++ {
		for _, d := range x.feed(tricky[i : i+1]) {
			for _, r := range d.text {
				if r == '\uFFFD' {
					t.Fatalf("byte %d: delta %q holds a replacement character", i, d.text)
				}
			}
		}
	}
}
