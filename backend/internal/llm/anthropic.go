package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// ErrStreamNotBuilt is what Anthropic.Stream returns until Wave 3 builds
// streaming. With a key set, segments work and copy generation fails loudly
// instead of silently falling back to the mock.
var ErrStreamNotBuilt = errors.New("llm: streaming from the Anthropic API is not implemented yet (Wave 3); copy generation needs LLM_PROVIDER=mock for now")

// Anthropic is the Client backed by the Claude Messages API (architecture
// §7.4). Every request carries, from configuration only:
//   - the model (ANTHROPIC_MODEL), never hard-coded;
//   - adaptive thinking, because thinking cannot be disabled on Opus 5.5;
//   - an explicit effort (ANTHROPIC_EFFORT), the speed lever;
//   - structured output (output_config.format) from Request.Schema.
//
// It sends no temperature, top_p or top_k and never an assistant prefill
// (both are 400s on current models). A refusal or max_tokens stop becomes
// *StopError before any content is read, so partial output is never parsed.
// The API key lives only inside the SDK client; nothing here logs it or the
// request text.
type Anthropic struct {
	client anthropic.Client
	model  string
	effort anthropic.OutputConfigEffort
}

var _ Client = (*Anthropic)(nil)

// NewAnthropic returns the API client for cfg. It ignores the SDK's
// environment defaults (ANTHROPIC_BASE_URL, profiles, other credentials), so
// the only inputs are cfg and opts; tests pass option.WithBaseURL to point
// it at a local server. The SDK's own retries (429, 529, connection errors)
// stay on; the caller's context bounds the total time.
func NewAnthropic(cfg platform.LLMConfig, opts ...option.RequestOption) *Anthropic {
	all := append([]option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(cfg.APIKey.Reveal()),
	}, opts...)
	return &Anthropic{
		client: anthropic.NewClient(all...),
		model:  cfg.Model,
		effort: anthropic.OutputConfigEffort(cfg.Effort),
	}
}

func (a *Anthropic) Model() string { return a.model }

// Complete makes one non-streaming Messages call.
func (a *Anthropic) Complete(ctx context.Context, req Request) (Response, error) {
	params, err := a.params(req)
	if err != nil {
		return Response{}, err
	}
	msg, err := a.client.Messages.New(ctx, params)
	if err != nil {
		// The SDK's error carries the status and the API's message, never
		// the key. A cancelled or expired ctx comes back wrapped, so
		// errors.Is(err, context.DeadlineExceeded) still holds.
		return Response{}, fmt.Errorf("llm: anthropic messages: %w", err)
	}
	return a.response(msg)
}

// Stream is not built until Wave 3.
func (a *Anthropic) Stream(context.Context, Request) (Stream, error) {
	return nil, ErrStreamNotBuilt
}

// params builds the request body. It refuses a trailing assistant message
// rather than sending a prefill the API would reject.
func (a *Anthropic) params(req Request) (anthropic.MessageNewParams, error) {
	if n := len(req.Messages); n == 0 || req.Messages[n-1].Role != RoleUser {
		return anthropic.MessageNewParams{}, errors.New("llm: the last message must be the user's (no assistant prefill)")
	}
	if req.MaxTokens <= 0 {
		return anthropic.MessageNewParams{}, errors.New("llm: MaxTokens must be positive")
	}
	msgs := make([]anthropic.MessageParam, len(req.Messages))
	for i, m := range req.Messages {
		block := anthropic.NewTextBlock(m.Text)
		switch m.Role {
		case RoleUser:
			msgs[i] = anthropic.NewUserMessage(block)
		case RoleAssistant:
			msgs[i] = anthropic.NewAssistantMessage(block)
		default:
			return anthropic.MessageNewParams{}, fmt.Errorf("llm: unknown role %q", m.Role)
		}
	}
	p := anthropic.MessageNewParams{
		Model:     a.model,
		MaxTokens: int64(req.MaxTokens),
		Messages:  msgs,
		Thinking:  anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}},
		OutputConfig: anthropic.OutputConfigParam{
			Effort: a.effort,
		},
	}
	if req.System != "" {
		p.System = []anthropic.TextBlockParam{{Text: req.System}}
	}
	if req.Schema != nil {
		p.OutputConfig.Format = anthropic.JSONOutputFormatParam{Schema: req.Schema}
	}
	return p, nil
}

// response checks the stop reason first, and only then reads the text.
func (a *Anthropic) response(msg *anthropic.Message) (Response, error) {
	usage := Usage{InputTokens: int(msg.Usage.InputTokens), OutputTokens: int(msg.Usage.OutputTokens)}
	model := msg.Model
	if model == "" {
		model = a.model
	}
	switch msg.StopReason {
	case anthropic.StopReasonEndTurn:
		return Response{Text: textOf(msg), Model: model, Usage: usage}, nil
	case anthropic.StopReasonRefusal:
		return Response{}, &StopError{Reason: StopRefusal, Partial: textOf(msg), Model: model, Usage: usage}
	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded:
		// Both cut the output short: it is incomplete and never parsed.
		return Response{}, &StopError{Reason: StopMaxTokens, Partial: textOf(msg), Model: model, Usage: usage}
	}
	// stop_sequence, tool_use and pause_turn cannot happen without stop
	// sequences or tools; schema_enforcement_failed means the API could not
	// hold the schema. None yields trustworthy output.
	return Response{}, fmt.Errorf("llm: anthropic stopped with unexpected stop_reason %q", msg.StopReason)
}

// textOf joins the text blocks; thinking blocks are skipped.
func textOf(msg *anthropic.Message) string {
	var b strings.Builder
	for _, c := range msg.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}
