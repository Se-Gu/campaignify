package generation_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
	"github.com/Se-Gu/campaignify/backend/prompts"
)

// countingContent is the real content engine with Decode counted, so a test
// can prove a stopped stream never reached the decoder.
type countingContent struct {
	content.Engine
	decodes atomic.Int32
}

func (e *countingContent) Decode(raw []byte, l content.PlaceholderLengths) (content.Content, validation.Errors) {
	e.decodes.Add(1)
	return e.Engine.Decode(raw, l)
}

var contentLengths = content.PlaceholderLengths{"first_name": 12, "last_name": 12, "city": 9}

func newContentScripted(t *testing.T, steps ...llm.Step) (*pgxpool.Pool, *llm.Mock, *countingContent, *generation.Generator) {
	t.Helper()
	db := testenv.DB(t)
	clock := platform.NewFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	mock := llm.NewMock(clock, 0)
	mock.Script(steps...)
	eng := &countingContent{Engine: content.NewEngine(nil)}
	g := generation.New(generation.Config{
		LLM: mock, Segments: segment.NewEngine(), Content: eng, DB: db, Clock: clock,
	})
	return db, mock, eng, g
}

// tooLongSMS is valid JSON whose only fault is an SMS of 200 characters.
var tooLongSMS = func() string {
	b, _ := json.Marshal(content.Content{SMS: strings.Repeat("a", 200), EmailSubject: "Hi", EmailBody: "Body"})
	return string(b)
}()

func contentRequest() generation.ContentRequest {
	return generation.ContentRequest{Brief: brief, RuleText: "City is one of İstanbul", Lengths: contentLengths}
}

// collect returns an emit function and the events it received, in order.
func collect() (func(generation.ContentEvent), *[]generation.ContentEvent) {
	var evs []generation.ContentEvent
	return func(ev generation.ContentEvent) { evs = append(evs, ev) }, &evs
}

// streamedText adds up the deltas of one attempt per field.
func streamedText(evs []generation.ContentEvent, attempt int) map[content.Field]string {
	out := map[content.Field]string{}
	for _, ev := range evs {
		if ev.Kind == generation.EventDelta && ev.Attempt == attempt {
			out[ev.Field] += ev.Text
		}
	}
	return out
}

func assertContentRows(t *testing.T, got []row, valid ...bool) {
	t.Helper()
	if len(got) != len(valid) {
		t.Fatalf("%d llm_generations rows, want %d: %+v", len(got), len(valid), got)
	}
	for i, r := range got {
		if r.attempt != i+1 || r.valid != valid[i] || r.kind != "content" ||
			r.promptVersion != prompts.ContentVersion || r.model != llm.MockModel {
			t.Fatalf("row %d = %+v; want attempt %d, valid %v, prompt %s, model %s",
				i, r, i+1, valid[i], prompts.ContentVersion, llm.MockModel)
		}
	}
}

// A too-long SMS streams, then a reset carrying the exact error, then the
// repair streams a fixed copy. The events come in that order, the deltas of
// each attempt add up to that attempt's text, both attempts are recorded,
// and the repair request holds the bad output and the exact error.
func TestGenerateContentTooLongSMSThenResetThenFixed(t *testing.T) {
	db, mock, _, g := newContentScripted(t, llm.Step{Text: tooLongSMS})
	emit, evs := collect()
	res, err := g.GenerateContent(context.Background(), contentRequest(), emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempts != 2 || len([]rune(res.Content.SMS)) > content.MaxSMS {
		t.Fatalf("result = %+v", res)
	}

	resets, resetAt, lastFirstAttempt, firstSecondAttempt := 0, -1, -1, -1
	for i, ev := range *evs {
		switch {
		case ev.Kind == generation.EventReset:
			resets++
			resetAt = i
		case ev.Attempt == 1:
			lastFirstAttempt = i
		case ev.Attempt == 2 && firstSecondAttempt < 0:
			firstSecondAttempt = i
		}
	}
	if resets != 1 || !(lastFirstAttempt < resetAt && resetAt < firstSecondAttempt) {
		t.Fatalf("events out of order: %d resets, last attempt-1 delta at %d, reset at %d, first attempt-2 delta at %d",
			resets, lastFirstAttempt, resetAt, firstSecondAttempt)
	}
	reset := (*evs)[resetAt]
	if reset.Attempt != 2 || len(reset.Errors) != 1 || reset.Errors[0].Path != "sms" || reset.Errors[0].Code != validation.CodeTooLong {
		t.Fatalf("reset = %+v", reset)
	}

	var first content.Content
	if err := json.Unmarshal([]byte(tooLongSMS), &first); err != nil {
		t.Fatal(err)
	}
	for attempt, want := range map[int]content.Content{1: first, 2: res.Content} {
		got := streamedText(*evs, attempt)
		for _, f := range content.Fields() {
			if got[f] != want.Get(f) {
				t.Errorf("attempt %d, %s: streamed %q, want %q", attempt, f, got[f], want.Get(f))
			}
		}
	}

	assertContentRows(t, rows(t, db), false, true)

	reqs := mock.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d calls, want 2", len(reqs))
	}
	repair := reqs[1].Messages
	if len(repair) != 3 || repair[0] != reqs[0].Messages[0] || repair[1].Role != llm.RoleAssistant || repair[1].Text != tooLongSMS {
		t.Fatalf("repair messages = %+v; want the request, the bad output verbatim, the errors", repair)
	}
	line := "- sms: " + reset.Errors[0].Message + " (" + validation.CodeTooLong + ")"
	if repair[2].Role != llm.RoleUser || !strings.Contains(repair[2].Text, line) {
		t.Errorf("repair turn = %q; want the line %q", repair[2].Text, line)
	}
}

// Three too-long outputs end the generation: exactly MaxRepairs resets, no
// reset after the last attempt, the last errors and output on the error,
// every attempt recorded, and the valid fourth answer never requested.
func TestGenerateContentStopsAfterMaxRepairs(t *testing.T) {
	db, mock, _, g := newContentScripted(t,
		llm.Step{Text: tooLongSMS}, llm.Step{Text: tooLongSMS}, llm.Step{Text: tooLongSMS},
		llm.Step{}, // valid, must never be requested
	)
	emit, evs := collect()
	res, err := g.GenerateContent(context.Background(), contentRequest(), emit)
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrInvalidOutput || gerr.Attempts != generation.MaxRepairs+1 {
		t.Fatalf("err = %v, want invalid_output after %d attempts", err, generation.MaxRepairs+1)
	}
	if res.Attempts != 0 || res.Content != (content.Content{}) {
		t.Fatalf("invalid copy came back as a result: %+v", res)
	}
	if len(gerr.Errors) != 1 || gerr.Errors[0].Code != validation.CodeTooLong || string(gerr.LastOutput) != tooLongSMS {
		t.Fatalf("error = %+v", gerr)
	}
	var resets []int
	for _, ev := range *evs {
		if ev.Kind == generation.EventReset {
			resets = append(resets, ev.Attempt)
		}
	}
	if len(resets) != generation.MaxRepairs || resets[0] != 2 || resets[1] != 3 {
		t.Fatalf("resets for attempts %v, want [2 3]", resets)
	}
	if last := (*evs)[len(*evs)-1]; last.Kind != generation.EventDelta || last.Attempt != 3 {
		t.Fatalf("last event = %+v; the failed last attempt stays on screen for editing", last)
	}
	if n := len(mock.Requests()); n != generation.MaxRepairs+1 {
		t.Fatalf("%d calls, want %d", n, generation.MaxRepairs+1)
	}
	assertContentRows(t, rows(t, db), false, false, false)
}

// Output that is not JSON is repaired too; the reset carries invalid_json.
func TestGenerateContentRepairsInvalidJSON(t *testing.T) {
	db, _, _, g := newContentScripted(t, llm.Step{Fault: llm.FaultInvalidJSON})
	emit, evs := collect()
	res, err := g.GenerateContent(context.Background(), contentRequest(), emit)
	if err != nil || res.Attempts != 2 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	var reset *generation.ContentEvent
	for i, ev := range *evs {
		if ev.Kind == generation.EventReset {
			reset = &(*evs)[i]
		}
	}
	// The strict decoder reports problems in the order it meets them (here
	// unknown fields before the truncation), so look for the code anywhere.
	if reset == nil || !slices.ContainsFunc(reset.Errors, func(e validation.FieldError) bool {
		return e.Code == validation.CodeInvalidJSON
	}) {
		t.Fatalf("reset = %+v, want an invalid_json error", reset)
	}
	assertContentRows(t, rows(t, db), false, true)
}

// Refusal and max_tokens end the generation at once: no repair, no reset,
// and the partial text, although it streamed, never reaches the decoder. It
// is recorded as the attempt's raw output.
func TestGenerateContentNeverDecodesAStoppedStream(t *testing.T) {
	for _, tc := range []struct {
		fault llm.Fault
		kind  generation.ErrorKind
	}{
		{llm.FaultRefusal, generation.ErrRefusal},
		{llm.FaultMaxTokens, generation.ErrMaxTokens},
	} {
		t.Run(string(tc.fault), func(t *testing.T) {
			db, mock, eng, g := newContentScripted(t, llm.Step{Fault: tc.fault})
			emit, evs := collect()
			_, err := g.GenerateContent(context.Background(), contentRequest(), emit)
			var gerr *generation.Error
			if !errors.As(err, &gerr) || gerr.Kind != tc.kind || gerr.Attempts != 1 {
				t.Fatalf("err = %v, want %s after 1 attempt", err, tc.kind)
			}
			if n := eng.decodes.Load(); n != 0 {
				t.Fatalf("Decode ran %d time(s) on a stopped stream", n)
			}
			if n := len(mock.Requests()); n != 1 {
				t.Fatalf("%d calls; a stop must not be repaired", n)
			}
			for _, ev := range *evs {
				if ev.Kind == generation.EventReset {
					t.Fatal("a stop must not send a reset")
				}
			}
			got := rows(t, db)
			assertContentRows(t, got, false)
			if got[0].raw == "" || json.Valid([]byte(got[0].raw)) {
				t.Errorf("recorded raw = %q; want the partial text", got[0].raw)
			}
		})
	}
}

// A stop during a repair keeps the attempt count and its own kind.
func TestGenerateContentStopDuringRepair(t *testing.T) {
	db, _, eng, g := newContentScripted(t, llm.Step{Text: tooLongSMS}, llm.Step{Fault: llm.FaultRefusal})
	_, err := g.GenerateContent(context.Background(), contentRequest(), func(generation.ContentEvent) {})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrRefusal || gerr.Attempts != 2 {
		t.Fatalf("err = %v, want a refusal on attempt 2", err)
	}
	if n := eng.decodes.Load(); n != 1 {
		t.Fatalf("Decode ran %d time(s), want 1 (the first output only)", n)
	}
	assertContentRows(t, rows(t, db), false, false)
}

func TestGenerateContentTimeoutIsRecorded(t *testing.T) {
	db, mock, _, g := newContentScripted(t, llm.Step{Fault: llm.FaultTimeout})
	_, err := g.GenerateContent(context.Background(), contentRequest(), func(generation.ContentEvent) {})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrTimeout || gerr.Attempts != 1 {
		t.Fatalf("err = %v, want a timeout after 1 attempt", err)
	}
	if n := len(mock.Requests()); n != 1 {
		t.Fatalf("%d calls; a timeout must not be repaired", n)
	}
	assertContentRows(t, rows(t, db), false)
}
