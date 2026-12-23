package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

var mockLengths = content.PlaceholderLengths{"first_name": 20, "last_name": 20, "city": 20}

func contentRequestFor(brief string) llm.Request {
	return llm.Request{Task: llm.TaskContent, System: "system", Messages: []llm.Message{
		{Role: llm.RoleUser, Text: "<segment>\nCity is one of İstanbul\n</segment>\n\n<brief>\n" + brief + "\n</brief>"},
	}}
}

func streamAll(t *testing.T, m *llm.Mock, req llm.Request) (chunks []string, s llm.Stream) {
	t.Helper()
	s, err := m.Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for s.Next() {
		chunks = append(chunks, s.Delta())
	}
	return chunks, s
}

// The default copy is in the brief's language and always passes the real
// validator, so the no-key demo works for English and Turkish briefs.
func TestMockContentFollowsTheBriefLanguage(t *testing.T) {
	m := llm.NewMock(platform.NewFakeClock(t0), 0)
	for brief, marker := range map[string]string{
		"Send a 10% offer to customers in London who left items in their cart": "cart",
		"İstanbul'da sepeti terk eden kullanıcılara indirim":                   "sepet",
	} {
		resp, err := m.Complete(context.Background(), contentRequestFor(brief))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(resp.Text, marker) {
			t.Errorf("brief %q: copy %q lacks %q", brief, resp.Text, marker)
		}
		if _, errs := content.NewEngine(nil).Decode([]byte(resp.Text), mockLengths); len(errs) > 0 {
			t.Errorf("brief %q: default copy is invalid: %v", brief, errs)
		}
	}
}

// A scripted too-long SMS streams out whole and fails the real validator;
// the next call (the repair) answers with the default, valid copy.
func TestMockScriptsATooLongSMSThenAFixedOne(t *testing.T) {
	def, err := llm.NewMock(platform.NewFakeClock(t0), 0).Complete(context.Background(), contentRequestFor("a cart brief"))
	if err != nil {
		t.Fatal(err)
	}
	var c content.Content
	if err := json.Unmarshal([]byte(def.Text), &c); err != nil {
		t.Fatal(err)
	}
	c.SMS = strings.Repeat("a", 200)
	long, _ := json.Marshal(c)

	m := llm.NewMock(platform.NewFakeClock(t0), 0)
	m.Script(llm.Step{Text: string(long)})
	req := contentRequestFor("a cart brief")

	chunks, s := streamAll(t, m, req)
	if s.Err() != nil || strings.Join(chunks, "") != string(long) || len(chunks) < 2 {
		t.Fatalf("first stream: %d chunks, err = %v", len(chunks), s.Err())
	}
	_, errs := content.NewEngine(nil).Decode([]byte(s.Response().Text), mockLengths)
	if len(errs) != 1 || errs[0].Path != "sms" || errs[0].Code != validation.CodeTooLong {
		t.Fatalf("errors = %v, want one too_long on sms", errs)
	}

	chunks, s = streamAll(t, m, req)
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	if _, errs := content.NewEngine(nil).Decode([]byte(strings.Join(chunks, "")), mockLengths); len(errs) > 0 {
		t.Fatalf("the second answer should be valid: %v", errs)
	}
}

// Refusal and max_tokens stream a prefix of the copy, then end with a typed
// stop and no Response; a timeout fails before any chunk, wrapping
// context.DeadlineExceeded.
func TestMockStreamsContentFaults(t *testing.T) {
	for _, tc := range []struct {
		fault llm.Fault
		want  llm.StopReason
	}{{llm.FaultRefusal, llm.StopRefusal}, {llm.FaultMaxTokens, llm.StopMaxTokens}} {
		t.Run(string(tc.fault), func(t *testing.T) {
			m := llm.NewMock(platform.NewFakeClock(t0), time.Millisecond)
			m.Script(llm.Step{Fault: tc.fault})
			chunks, s := streamAll(t, m, contentRequestFor("a cart brief"))
			var stop *llm.StopError
			if !errors.As(s.Err(), &stop) || stop.Reason != tc.want {
				t.Fatalf("Err = %v, want a %s stop", s.Err(), tc.want)
			}
			if len(chunks) == 0 || strings.Join(chunks, "") != stop.Partial || json.Valid([]byte(stop.Partial)) {
				t.Fatalf("chunks = %q, partial = %q; want the streamed prefix, not valid JSON", chunks, stop.Partial)
			}
			if s.Response().Text != "" {
				t.Error("Response holds text after a stop")
			}
		})
	}

	m := llm.NewMock(platform.NewFakeClock(t0), 0)
	m.Script(llm.Step{Fault: llm.FaultTimeout})
	if _, err := m.Stream(context.Background(), contentRequestFor("a cart brief")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stream err = %v, want a deadline error", err)
	}
}
