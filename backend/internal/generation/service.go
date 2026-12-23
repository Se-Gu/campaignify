// Package generation runs the model for a campaign: prompt, structured
// output, validation, a bounded repair loop that feeds the exact errors
// back, and a record of every attempt in llm_generations (architecture §5,
// §7.4). It returns only validated output or an error. It never writes the
// campaigns table; package campaign does.
//
// Contract file (Wave 0): frozen after Gate 0.
package generation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// MaxRepairs is the number of repair attempts after a first invalid output,
// so a generation makes at most MaxRepairs+1 attempts.
const MaxRepairs = 2

// Service generates validated segments and copy. Package generation
// provides the implementation; campaign's tests may use a fake.
type Service interface {
	// GenerateSegment returns a rule that passed segment.Engine.Decode.
	GenerateSegment(ctx context.Context, req SegmentRequest) (SegmentResult, error)
	// GenerateContent streams copy through emit while it is generated and
	// returns content that passed content.Engine.Decode. emit is called
	// from the calling goroutine, in order; it must not block for long.
	GenerateContent(ctx context.Context, req ContentRequest, emit func(ContentEvent)) (ContentResult, error)
}

// SegmentRequest asks for a segment rule.
type SegmentRequest struct {
	CampaignID uuid.UUID
	// Brief is untrusted input. Campaign has already capped it and stripped
	// control characters; the prompt wraps it in <brief> tags as data.
	Brief string
}

// SegmentResult is a validated rule.
type SegmentResult struct {
	Rule     segment.Rule
	Attempts int // 1..MaxRepairs+1
}

// ContentRequest asks for copy for a validated segment.
type ContentRequest struct {
	CampaignID uuid.UUID
	Brief      string // untrusted, as above
	// RuleText is segment.Engine.Describe of the validated rule: trusted,
	// rendered by our code. The copy may only claim what it says.
	RuleText string
	// Lengths are the audience's longest placeholder values, for the
	// worst-case length checks.
	Lengths content.PlaceholderLengths
}

// ContentResult is validated copy.
type ContentResult struct {
	Content  content.Content
	Attempts int
}

// ContentEventKind discriminates ContentEvent.
type ContentEventKind string

const (
	// EventDelta appends Text to Field.
	EventDelta ContentEventKind = "delta"
	// EventReset discards everything streamed so far: attempt Attempt-1
	// was invalid for Errors, and attempt Attempt (a repair) starts now.
	EventReset ContentEventKind = "reset"
)

// ContentEvent is one step of a streamed generation.
type ContentEvent struct {
	Kind    ContentEventKind
	Attempt int               // the attempt the event belongs to, from 1
	Field   content.Field     // EventDelta
	Text    string            // EventDelta
	Errors  validation.Errors // EventReset
}

// ErrorKind classifies a failed generation for the API and the UI.
type ErrorKind string

const (
	// ErrInvalidOutput: the output was still invalid after MaxRepairs
	// repairs. Errors holds the last attempt's errors; the human edits.
	ErrInvalidOutput ErrorKind = "invalid_output"
	ErrRefusal       ErrorKind = "refusal"    // stop_reason refusal
	ErrMaxTokens     ErrorKind = "max_tokens" // stop_reason max_tokens
	ErrTimeout       ErrorKind = "timeout"    // LLM_TIMEOUT or the client went away
	ErrUpstream      ErrorKind = "upstream"   // the API failed (after the SDK's own retries)
	// ErrInternal: our own failure, such as recording the attempt in
	// llm_generations. Not the model's fault, so not reported as one.
	ErrInternal ErrorKind = "internal"
)

// Error is the only error type the Service returns.
type Error struct {
	Kind     ErrorKind
	Attempts int
	Errors   validation.Errors // ErrInvalidOutput only
	// LastOutput is the last attempt's output when it was valid JSON, so the
	// UI can load it into the editor for the human to fix.
	LastOutput json.RawMessage
	Err        error // the underlying cause, if any
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("generation failed (%s) after %d attempt(s): %v", e.Kind, e.Attempts, e.Err)
	}
	return fmt.Sprintf("generation failed (%s) after %d attempt(s)", e.Kind, e.Attempts)
}

func (e *Error) Unwrap() error { return e.Err }
