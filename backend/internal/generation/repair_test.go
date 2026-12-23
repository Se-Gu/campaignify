package generation_test

import (
	"context"
	"encoding/json"
	"errors"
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

// countingEngine is the real segment engine with Decode counted, so a test
// can prove a stopped output never reached the parser.
type countingEngine struct {
	segment.Engine
	decodes atomic.Int32
}

func (e *countingEngine) Decode(raw []byte) (segment.Rule, validation.Errors) {
	e.decodes.Add(1)
	return e.Engine.Decode(raw)
}

func newScripted(t *testing.T, steps ...llm.Step) (*pgxpool.Pool, *llm.Mock, *countingEngine, *generation.Generator) {
	t.Helper()
	db := testenv.DB(t)
	mock := llm.NewMock(platform.NewFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)), 0)
	mock.Script(steps...)
	eng := &countingEngine{Engine: segment.NewEngine()}
	g := generation.New(generation.Config{
		LLM: mock, Segments: eng, Content: content.NewEngine(nil),
		DB: db, Clock: platform.NewFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)),
	})
	return db, mock, eng, g
}

// unknownCity is valid JSON that fails one semantic check, at a known path.
const unknownCity = `{"segment_name":"Istanbul","groups_operator":"and","groups":[{"operator":"and","conditions":[` +
	`{"type":"attribute_text","attribute":"city","operator":"is","values":["Istanbul"]}]}],"assumptions":[],"unsupported":[]}`

func assertAttemptRows(t *testing.T, got []row, valid ...bool) {
	t.Helper()
	if len(got) != len(valid) {
		t.Fatalf("%d llm_generations rows, want %d: %+v", len(got), len(valid), got)
	}
	for i, r := range got {
		if r.attempt != i+1 || r.valid != valid[i] || r.kind != "segment" ||
			r.promptVersion != prompts.SegmentVersion || r.model != llm.MockModel {
			t.Fatalf("row %d = %+v; want attempt %d, valid %v, prompt %s, model %s",
				i, r, i+1, valid[i], prompts.SegmentVersion, llm.MockModel)
		}
	}
}

// Invalid JSON, then a repair that carries the exact error, then a valid
// rule: two attempts, both recorded with prompt version and model.
func TestGenerateSegmentRepairsInvalidJSON(t *testing.T) {
	db, mock, _, g := newScripted(t, llm.Step{Fault: llm.FaultInvalidJSON})
	res, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempts != 2 || len(res.Rule.Groups) != 1 {
		t.Fatalf("result = %+v", res)
	}
	assertAttemptRows(t, rows(t, db), false, true)

	reqs := mock.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d calls, want 2", len(reqs))
	}
	repair := reqs[1].Messages
	if len(repair) != 3 || repair[0] != reqs[0].Messages[0] {
		t.Fatalf("repair messages = %+v; want the brief, the bad output, the errors", repair)
	}
	if repair[1].Role != llm.RoleAssistant || json.Valid([]byte(repair[1].Text)) {
		t.Errorf("repair turn 2 = %+v; want the invalid output as the assistant turn", repair[1])
	}
	if repair[2].Role != llm.RoleUser || !strings.Contains(repair[2].Text, "("+validation.CodeInvalidJSON+")") {
		t.Errorf("repair turn 3 = %q; want the invalid_json error", repair[2].Text)
	}
}

// A semantic error is fed back with its exact path, message and code.
func TestGenerateSegmentRepairFeedsBackTheExactErrors(t *testing.T) {
	_, mock, _, g := newScripted(t, llm.Step{Text: unknownCity})
	res, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	if err != nil || res.Attempts != 2 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	_, want := segment.NewEngine().Decode([]byte(unknownCity))
	if len(want) == 0 {
		t.Fatal("the fixture should be invalid")
	}
	msgs := mock.Requests()[1].Messages
	if msgs[1].Text != unknownCity {
		t.Errorf("assistant turn = %q, want the previous output verbatim", msgs[1].Text)
	}
	for _, e := range want {
		line := "- " + e.Path + ": " + e.Message + " (" + e.Code + ")"
		if !strings.Contains(msgs[2].Text, line) {
			t.Errorf("repair message lacks %q:\n%s", line, msgs[2].Text)
		}
	}
}

// Three invalid outputs give an error with the last errors and output, and
// nothing invalid is ever returned as a result.
func TestGenerateSegmentGivesUpAfterMaxRepairs(t *testing.T) {
	db, mock, _, g := newScripted(t,
		llm.Step{Fault: llm.FaultInvalidJSON},
		llm.Step{Text: unknownCity},
		llm.Step{Text: unknownCity},
		llm.Step{}, // a valid answer that must never be requested
	)
	res, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrInvalidOutput || gerr.Attempts != generation.MaxRepairs+1 {
		t.Fatalf("err = %v, want invalid_output after %d attempts", err, generation.MaxRepairs+1)
	}
	if len(res.Rule.Groups) != 0 || res.Attempts != 0 {
		t.Fatalf("an invalid rule came back as a result: %+v", res)
	}
	if string(gerr.LastOutput) != unknownCity || len(gerr.Errors) == 0 || gerr.Errors[0].Code != segment.CodeUnknownValue {
		t.Fatalf("error = %+v", gerr)
	}
	if n := len(mock.Requests()); n != generation.MaxRepairs+1 {
		t.Fatalf("%d calls, want %d", n, generation.MaxRepairs+1)
	}
	assertAttemptRows(t, rows(t, db), false, false, false)
}

// Refusal and max_tokens end the generation at once, without a repair, and
// their partial text never reaches the decoder.
func TestGenerateSegmentNeverParsesAStoppedOutput(t *testing.T) {
	for _, tc := range []struct {
		fault llm.Fault
		kind  generation.ErrorKind
	}{
		{llm.FaultRefusal, generation.ErrRefusal},
		{llm.FaultMaxTokens, generation.ErrMaxTokens},
	} {
		t.Run(string(tc.fault), func(t *testing.T) {
			db, mock, eng, g := newScripted(t, llm.Step{Fault: tc.fault})
			_, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
			var gerr *generation.Error
			if !errors.As(err, &gerr) || gerr.Kind != tc.kind || gerr.Attempts != 1 {
				t.Fatalf("err = %v, want %s after 1 attempt", err, tc.kind)
			}
			if n := eng.decodes.Load(); n != 0 {
				t.Fatalf("Decode ran %d time(s) on a stopped output", n)
			}
			if n := len(mock.Requests()); n != 1 {
				t.Fatalf("%d calls; a stop must not be repaired", n)
			}
			got := rows(t, db)
			assertAttemptRows(t, got, false)
			if got[0].raw == "" || json.Valid([]byte(got[0].raw)) {
				t.Errorf("recorded raw = %q; want the partial text", got[0].raw)
			}
		})
	}
}

// A stop during a repair keeps the attempt count and its own kind.
func TestGenerateSegmentStopDuringRepair(t *testing.T) {
	db, _, eng, g := newScripted(t, llm.Step{Text: unknownCity}, llm.Step{Fault: llm.FaultRefusal})
	_, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrRefusal || gerr.Attempts != 2 {
		t.Fatalf("err = %v, want a refusal on attempt 2", err)
	}
	if n := eng.decodes.Load(); n != 1 {
		t.Fatalf("Decode ran %d time(s), want 1 (the first output only)", n)
	}
	assertAttemptRows(t, rows(t, db), false, false)
}

func TestGenerateSegmentTimeoutIsRecorded(t *testing.T) {
	db, mock, _, g := newScripted(t, llm.Step{Fault: llm.FaultTimeout})
	_, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrTimeout || gerr.Attempts != 1 {
		t.Fatalf("err = %v, want a timeout after 1 attempt", err)
	}
	if n := len(mock.Requests()); n != 1 {
		t.Fatalf("%d calls; a timeout must not be repaired", n)
	}
	assertAttemptRows(t, rows(t, db), false)
}
