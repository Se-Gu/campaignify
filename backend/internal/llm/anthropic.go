package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/ssestream"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// errStreamEnded is what a stream reports when the connection closed before
// the API's message_stop event: the text so far is incomplete, whatever it
// looks like, and must never be parsed.
var errStreamEnded = errors.New("llm: anthropic stream ended before message_stop")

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
// environment defaults (profiles, other credentials), so the only inputs are
// cfg and opts: the base URL and the credential come from platform config
// (D27), and tests pass option.WithBaseURL to point it at a local server. The SDK's own retries (429, 529, connection errors)
// stay on; the caller's context bounds the total time.
func NewAnthropic(cfg platform.LLMConfig, opts ...option.RequestOption) *Anthropic {
	all := []option.RequestOption{option.WithoutEnvironmentDefaults()}
	if cfg.AuthToken.IsSet() {
		all = append(all, option.WithAuthToken(cfg.AuthToken.Reveal()))
	} else {
		all = append(all, option.WithAPIKey(cfg.APIKey.Reveal()))
	}
	if cfg.BaseURL != "" {
		all = append(all, option.WithBaseURL(cfg.BaseURL))
	}
	all = append(all, opts...) // tests override the base URL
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

// Stream makes one streaming Messages call on the stable endpoint, with
// exactly the request Complete sends. It yields only text deltas (thinking
// is never forwarded). The final stop_reason is checked when the stream ends,
// before the text counts as complete: Err is then a *StopError for refusal,
// max_tokens or a full context window, as for Complete. There is no
// server-side refusal fallback (decided at Gate 1).
//
// The SDK reports an HTTP error status (and an API "error" event) through
// the stream's Err, so a failed call shows up on the first Next.
func (a *Anthropic) Stream(ctx context.Context, req Request) (Stream, error) {
	params, err := a.params(req)
	if err != nil {
		return nil, err
	}
	return &anthropicStream{a: a, model: a.model, events: a.client.Messages.NewStreaming(ctx, params)}, nil
}

// anthropicStream reads the Messages SSE events and keeps what the final
// Response needs: the text blocks, the model, the usage and the stop reason.
// It does not use the SDK's Message.Accumulate, so an unknown future block
// or delta type can never fail a stream whose text is fine.
type anthropicStream struct {
	a      *Anthropic
	events *ssestream.Stream[anthropic.MessageStreamEventUnion]

	cur     string
	text    strings.Builder
	model   string
	usage   Usage
	stop    anthropic.StopReason
	stopped bool // message_stop was seen

	done      bool
	err       error
	resp      Response
	closeOnce sync.Once
}

func (s *anthropicStream) Next() bool {
	for !s.done {
		if !s.events.Next() {
			s.finish()
			return false
		}
		ev := s.events.Current()
		switch ev.Type {
		case "message_start":
			if ev.Message.Model != "" {
				s.model = string(ev.Message.Model)
			}
			s.usage.InputTokens = int(ev.Message.Usage.InputTokens)
			s.usage.OutputTokens = int(ev.Message.Usage.OutputTokens)
		case "content_block_delta":
			// Only text deltas reach the caller; thinking and signature
			// deltas are skipped.
			if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" {
				s.cur = ev.Delta.Text
				s.text.WriteString(s.cur)
				return true
			}
		case "message_delta":
			if ev.Delta.StopReason != "" {
				s.stop = ev.Delta.StopReason
			}
			// Usage in message_delta is cumulative; a zero means "not
			// reported", so it never lowers what message_start gave.
			if n := int(ev.Usage.InputTokens); n > 0 {
				s.usage.InputTokens = n
			}
			if n := int(ev.Usage.OutputTokens); n > 0 {
				s.usage.OutputTokens = n
			}
		case "message_stop":
			s.stopped = true
		}
	}
	return false
}

// finish runs once, when the event stream is exhausted: a transport error
// wins, a stream that was cut short is an error, and only a complete stream
// gets its stop reason checked and its text released.
func (s *anthropicStream) finish() {
	s.done = true
	if err := s.events.Err(); err != nil {
		s.err = fmt.Errorf("llm: anthropic stream: %w", err)
		return
	}
	if !s.stopped {
		s.err = errStreamEnded
		return
	}
	s.resp, s.err = s.a.finishResponse(s.stop, s.text.String(), s.model, s.usage)
}

func (s *anthropicStream) Delta() string { return s.cur }

func (s *anthropicStream) Err() error { return s.err }

func (s *anthropicStream) Response() Response {
	if !s.done || s.err != nil {
		return Response{}
	}
	return s.resp
}

func (s *anthropicStream) Close() error {
	s.done = true
	var err error
	s.closeOnce.Do(func() { err = s.events.Close() })
	return err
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
	return a.finishResponse(msg.StopReason, textOf(msg), string(msg.Model), usage)
}

// finishResponse is the one place a stop reason is mapped, for Complete and
// Stream alike.
func (a *Anthropic) finishResponse(stop anthropic.StopReason, text, model string, usage Usage) (Response, error) {
	if model == "" {
		model = a.model
	}
	switch stop {
	case anthropic.StopReasonEndTurn:
		return Response{Text: text, Model: model, Usage: usage}, nil
	case anthropic.StopReasonRefusal:
		return Response{}, &StopError{Reason: StopRefusal, Partial: text, Model: model, Usage: usage}
	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded:
		// Both cut the output short: it is incomplete and never parsed.
		return Response{}, &StopError{Reason: StopMaxTokens, Partial: text, Model: model, Usage: usage}
	}
	// stop_sequence, tool_use and pause_turn cannot happen without stop
	// sequences or tools; schema_enforcement_failed means the API could not
	// hold the schema. None yields trustworthy output.
	return Response{}, fmt.Errorf("llm: anthropic stopped with unexpected stop_reason %q", stop)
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
