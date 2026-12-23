package generation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
	"github.com/Se-Gu/campaignify/backend/prompts"
)

// Output token budgets per call. The outputs are small; the budget leaves
// room for the model's thinking.
const (
	segmentMaxTokens = 8000
	contentMaxTokens = 8000
)

// recordTimeout bounds the insert of one llm_generations row. It runs even
// when the request's context is already cancelled, so a timeout is recorded.
const recordTimeout = 5 * time.Second

// Config holds the Generator's dependencies.
type Config struct {
	LLM      llm.Client
	Segments segment.Engine
	Content  content.Engine
	// DB receives one llm_generations row per attempt.
	DB    store.Querier
	Clock platform.Clock
	Log   *slog.Logger
	// Timeout bounds one attempt (platform.LLMConfig.Timeout); 0 means none.
	Timeout time.Duration
}

// Generator implements Service.
//
// Wave 1: one attempt per generation, no repair loop yet. A failed
// validation returns ErrInvalidOutput with the errors and the output.
type Generator struct{ cfg Config }

var _ Service = (*Generator)(nil)

// New returns a Generator (wired in cmd/api).
func New(cfg Config) *Generator {
	if cfg.Clock == nil {
		cfg.Clock = platform.RealClock()
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Generator{cfg: cfg}
}

func (g *Generator) GenerateSegment(ctx context.Context, req SegmentRequest) (SegmentResult, error) {
	const attempt = 1
	actx, cancel := g.attemptContext(ctx)
	defer cancel()

	start := g.cfg.Clock.Now()
	resp, err := g.cfg.LLM.Complete(actx, llm.Request{
		Task:      llm.TaskSegment,
		System:    prompts.Segment,
		Messages:  []llm.Message{{Role: llm.RoleUser, Text: segmentUserMessage(req.Brief)}},
		Schema:    g.cfg.Segments.OutputSchema(),
		MaxTokens: segmentMaxTokens,
	})
	rec := record{
		campaignID: req.CampaignID, kind: llm.TaskSegment, attempt: attempt,
		promptVersion: prompts.SegmentVersion, latency: g.cfg.Clock.Now().Sub(start),
	}
	if err != nil {
		gerr := classify(err, attempt)
		g.recordFailure(ctx, rec, err, gerr)
		return SegmentResult{}, gerr
	}

	rule, errs := g.cfg.Segments.Decode([]byte(resp.Text))
	rec.model, rec.raw, rec.usage, rec.errs = resp.Model, resp.Text, resp.Usage, errs
	if err := g.save(ctx, rec); err != nil {
		return SegmentResult{}, &Error{Kind: ErrInternal, Attempts: attempt, Err: err}
	}
	if len(errs) > 0 {
		return SegmentResult{}, &Error{Kind: ErrInvalidOutput, Attempts: attempt, Errors: errs, LastOutput: rawIfJSON(resp.Text)}
	}
	return SegmentResult{Rule: rule, Attempts: attempt}, nil
}

func (g *Generator) GenerateContent(ctx context.Context, req ContentRequest, emit func(ContentEvent)) (ContentResult, error) {
	const attempt = 1
	actx, cancel := g.attemptContext(ctx)
	defer cancel()

	start := g.cfg.Clock.Now()
	rec := record{campaignID: req.CampaignID, kind: llm.TaskContent, attempt: attempt, promptVersion: prompts.ContentVersion}
	stream, err := g.cfg.LLM.Stream(actx, llm.Request{
		Task:      llm.TaskContent,
		System:    prompts.Content,
		Messages:  []llm.Message{{Role: llm.RoleUser, Text: contentUserMessage(req.RuleText, req.Brief)}},
		Schema:    g.cfg.Content.OutputSchema(),
		MaxTokens: contentMaxTokens,
	})
	if err != nil {
		rec.latency = g.cfg.Clock.Now().Sub(start)
		gerr := classify(err, attempt)
		g.recordFailure(ctx, rec, err, gerr)
		return ContentResult{}, gerr
	}
	defer stream.Close()

	var raw strings.Builder
	var ex extractor
	for stream.Next() {
		d := stream.Delta()
		raw.WriteString(d)
		for _, fd := range ex.feed(d) {
			emit(ContentEvent{Kind: EventDelta, Attempt: attempt, Field: fd.field, Text: fd.text})
		}
	}
	rec.latency = g.cfg.Clock.Now().Sub(start)
	if err := stream.Err(); err != nil {
		rec.raw = raw.String()
		gerr := classify(err, attempt)
		g.recordFailure(ctx, rec, err, gerr)
		return ContentResult{}, gerr
	}

	resp := stream.Response()
	text := resp.Text
	if text == "" {
		text = raw.String()
	}
	c, errs := g.cfg.Content.Decode([]byte(text), req.Lengths)
	rec.model, rec.raw, rec.usage, rec.errs = resp.Model, text, resp.Usage, errs
	if err := g.save(ctx, rec); err != nil {
		return ContentResult{}, &Error{Kind: ErrInternal, Attempts: attempt, Err: err}
	}
	if len(errs) > 0 {
		return ContentResult{}, &Error{Kind: ErrInvalidOutput, Attempts: attempt, Errors: errs, LastOutput: rawIfJSON(text)}
	}
	return ContentResult{Content: c, Attempts: attempt}, nil
}

func (g *Generator) attemptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if g.cfg.Timeout > 0 {
		return context.WithTimeout(ctx, g.cfg.Timeout)
	}
	return context.WithCancel(ctx)
}

// classify maps a client error onto the contract's error kinds. The stop
// reason is checked before anything is parsed.
func classify(err error, attempts int) *Error {
	var stop *llm.StopError
	switch {
	case errors.As(err, &stop) && stop.Reason == llm.StopRefusal:
		return &Error{Kind: ErrRefusal, Attempts: attempts, Err: err}
	case errors.As(err, &stop) && stop.Reason == llm.StopMaxTokens:
		return &Error{Kind: ErrMaxTokens, Attempts: attempts, Err: err}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &Error{Kind: ErrTimeout, Attempts: attempts, Err: err}
	}
	return &Error{Kind: ErrUpstream, Attempts: attempts, Err: err}
}

// The brief is untrusted: it goes inside <brief> tags, and any tag that
// could close or open one of our sections early is neutralised.
var sectionTag = regexp.MustCompile(`(?i)<\s*/?\s*(brief|segment)\s*>`)

func neutralise(s string) string { return sectionTag.ReplaceAllString(s, "[tag removed]") }

func segmentUserMessage(brief string) string {
	return "<brief>\n" + neutralise(brief) + "\n</brief>"
}

func contentUserMessage(ruleText, brief string) string {
	return "<segment>\n" + neutralise(ruleText) + "\n</segment>\n\n<brief>\n" + neutralise(brief) + "\n</brief>"
}

func rawIfJSON(s string) json.RawMessage {
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	return nil
}

// record is one llm_generations row.
type record struct {
	campaignID    uuid.UUID
	kind          llm.Task
	attempt       int
	model         string
	promptVersion string
	raw           string
	errs          validation.Errors
	usage         llm.Usage
	latency       time.Duration
}

// recordFailure saves a call that produced no output to validate. The stop
// reason or error kind goes into errors; a failure to save is only logged,
// because the caller already has an error to return.
func (g *Generator) recordFailure(ctx context.Context, rec record, cause error, gerr *Error) {
	var stop *llm.StopError
	if errors.As(cause, &stop) {
		rec.model, rec.usage = stop.Model, stop.Usage
		if rec.raw == "" {
			rec.raw = stop.Partial
		}
	}
	rec.errs = validation.Errors{{Code: string(gerr.Kind), Message: cause.Error()}}
	if err := g.save(ctx, rec); err != nil {
		g.cfg.Log.Error("record llm generation", "campaign_id", rec.campaignID, "kind", rec.kind, "error", err)
	}
}

func (g *Generator) save(ctx context.Context, rec record) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if rec.model == "" {
		rec.model = g.cfg.LLM.Model()
	}
	errs := rec.errs
	if errs == nil {
		errs = validation.Errors{}
	}
	errJSON, err := json.Marshal(errs)
	if err != nil {
		return fmt.Errorf("encode generation errors: %w", err)
	}
	_, err = g.cfg.DB.Exec(ctx, `INSERT INTO llm_generations
		(campaign_id, kind, attempt, model, prompt_version, raw_output, valid, errors, input_tokens, output_tokens, latency_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11)`,
		pgtype.UUID{Bytes: rec.campaignID, Valid: rec.campaignID != uuid.Nil},
		string(rec.kind), rec.attempt, rec.model, rec.promptVersion, rec.raw,
		len(rec.errs) == 0, json.RawMessage(errJSON),
		rec.usage.InputTokens, rec.usage.OutputTokens, rec.latency.Milliseconds(),
	)
	if err != nil {
		return fmt.Errorf("record llm generation: %w", err)
	}
	return nil
}
