package generation_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
	"github.com/Se-Gu/campaignify/backend/prompts"
)

const brief = "İstanbul'da son 30 günde sepete ürün ekleyip satın almayan kullanıcılara %20 indirim kampanyası hazırla."

func newGenerator(db *pgxpool.Pool, client llm.Client) *generation.Generator {
	return generation.New(generation.Config{
		LLM: client, Segments: segment.NewEngine(), Content: content.NewEngine(nil),
		DB: db, Clock: platform.NewFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)),
	})
}

type row struct {
	kind, model, promptVersion, raw string
	valid                           bool
	attempt                         int
	hasCampaign                     bool
}

func rows(t *testing.T, db *pgxpool.Pool) []row {
	t.Helper()
	rs, err := db.Query(context.Background(), `SELECT kind, model, prompt_version, raw_output, valid, attempt, campaign_id IS NOT NULL
		FROM llm_generations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.kind, &r.model, &r.promptVersion, &r.raw, &r.valid, &r.attempt, &r.hasCampaign); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGenerateSegmentWithMockRecordsOneValidAttempt(t *testing.T) {
	db := testenv.DB(t)
	g := newGenerator(db, llm.NewMock(platform.NewFakeClock(time.Time{}), 0))
	res, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	if err != nil {
		t.Fatal(err)
	}
	if res.Attempts != 1 || len(res.Rule.Groups) != 1 || len(res.Rule.Groups[0].Conditions) != 3 {
		t.Fatalf("result = %+v", res)
	}
	got := rows(t, db)
	if len(got) != 1 {
		t.Fatalf("%d llm_generations rows, want 1", len(got))
	}
	r := got[0]
	if r.kind != "segment" || r.model != llm.MockModel || r.promptVersion != prompts.SegmentVersion ||
		!r.valid || r.attempt != 1 || r.hasCampaign || r.raw == "" {
		t.Fatalf("row = %+v", r)
	}
}

// The deltas emitted while streaming add up to exactly the validated copy.
func TestGenerateContentStreamsDeltasThatAddUpToTheResult(t *testing.T) {
	db := testenv.DB(t)
	g := newGenerator(db, llm.NewMock(platform.NewFakeClock(time.Time{}), 10*time.Millisecond))
	streamed := map[content.Field]string{}
	deltas := 0
	res, err := g.GenerateContent(context.Background(), generation.ContentRequest{
		Brief: brief, RuleText: "City is one of İstanbul",
		Lengths: content.PlaceholderLengths{"first_name": 12, "last_name": 12, "city": 9},
	}, func(ev generation.ContentEvent) {
		if ev.Kind != generation.EventDelta || ev.Attempt != 1 {
			t.Errorf("unexpected event %+v", ev)
		}
		streamed[ev.Field] += ev.Text
		deltas++
	})
	if err != nil {
		t.Fatal(err)
	}
	if deltas < 3 {
		t.Errorf("only %d deltas; the copy should stream", deltas)
	}
	for _, f := range content.Fields() {
		if streamed[f] != res.Content.Get(f) {
			t.Errorf("%s: streamed %q, result %q", f, streamed[f], res.Content.Get(f))
		}
	}
	got := rows(t, db)
	if len(got) != 1 || got[0].kind != "content" || !got[0].valid || got[0].promptVersion != prompts.ContentVersion {
		t.Fatalf("rows = %+v", got)
	}
}

// stubClient returns a fixed answer or error.
type stubClient struct {
	text string
	err  error
}

func (s stubClient) Model() string { return "stub" }

func (s stubClient) Complete(context.Context, llm.Request) (llm.Response, error) {
	if s.err != nil {
		return llm.Response{}, s.err
	}
	return llm.Response{Text: s.text, Model: "stub"}, nil
}

func (s stubClient) Stream(context.Context, llm.Request) (llm.Stream, error) {
	return nil, errors.New("not used")
}

func TestGenerateSegmentClassifiesARefusalAndRecordsIt(t *testing.T) {
	db := testenv.DB(t)
	g := newGenerator(db, stubClient{err: &llm.StopError{Reason: llm.StopRefusal, Partial: "{", Model: "stub"}})
	_, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrRefusal || gerr.Attempts != 1 {
		t.Fatalf("err = %v, want a refusal after 1 attempt", err)
	}
	got := rows(t, db)
	if len(got) != 1 || got[0].valid || got[0].raw != "{" || got[0].model != "stub" {
		t.Fatalf("rows = %+v", got)
	}
}

// An output that stays invalid uses every repair, then returns the last
// errors and output; every attempt is recorded as invalid.
func TestGenerateSegmentReturnsValidationErrorsForInvalidOutput(t *testing.T) {
	db := testenv.DB(t)
	invalid := `{"segment_name":"x","groups_operator":"and","groups":[],"assumptions":[],"unsupported":[]}`
	g := newGenerator(db, stubClient{text: invalid})
	_, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrInvalidOutput || gerr.Attempts != generation.MaxRepairs+1 {
		t.Fatalf("err = %v, want invalid_output after %d attempts", err, generation.MaxRepairs+1)
	}
	if len(gerr.Errors) == 0 || gerr.Errors[0].Code != segment.CodeGroupCount || string(gerr.LastOutput) != invalid {
		t.Fatalf("error = %+v", gerr)
	}
	got := rows(t, db)
	if len(got) != generation.MaxRepairs+1 {
		t.Fatalf("%d rows, want %d", len(got), generation.MaxRepairs+1)
	}
	for _, r := range got {
		if r.valid {
			t.Fatalf("rows = %+v", got)
		}
	}
}

// Failing to record the attempt is our fault, not the model's: it must come
// back as ErrInternal, never as an upstream (model unavailable) error.
func TestGenerateSegmentReportsARecordingFailureAsInternal(t *testing.T) {
	db := testenv.DB(t)
	if _, err := db.Exec(context.Background(), `ALTER TABLE llm_generations RENAME TO llm_generations_gone`); err != nil {
		t.Fatal(err)
	}
	g := newGenerator(db, llm.NewMock(platform.NewFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)), 0))
	_, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrInternal {
		t.Fatalf("err = %v, want kind %q", err, generation.ErrInternal)
	}
}
