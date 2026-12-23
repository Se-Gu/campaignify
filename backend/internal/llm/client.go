// Package llm is the boundary to the language model. Client has two
// implementations: the Anthropic SDK and an in-process mock that emits raw
// JSON text in chunks, so every test and the no-key demo run the real
// streaming, extraction, validation and repair code (architecture §7.6, D14).
// This package knows nothing about SQL, rules or campaigns.
//
// Contract file (Wave 0): frozen after Gate 0.
package llm

import (
	"context"
	"fmt"
)

// Task tells the mock which output to produce, and labels metrics and logs.
type Task string

const (
	TaskSegment Task = "segment"
	TaskContent Task = "content"
)

// Role is a message author. There is no assistant prefill: on current models
// a trailing assistant message returns a 400, so the last message is always
// the user's.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one turn of the conversation (repair attempts append the
// previous output and the specific errors).
type Message struct {
	Role Role
	Text string
}

// Request is one generation call.
type Request struct {
	Task   Task
	System string
	// Messages alternate user/assistant and end with a user message.
	Messages []Message
	// Schema is the JSON Schema for structured output
	// (output_config.format). It may not be recursive and may not use
	// minLength/maxLength: lengths and depth are enforced in code.
	Schema    map[string]any
	MaxTokens int
}

// StopReason is why the model stopped.
type StopReason string

const (
	StopEndTurn   StopReason = "end_turn"
	StopMaxTokens StopReason = "max_tokens"
	StopRefusal   StopReason = "refusal"
)

// Usage is the token count of one call.
type Usage struct {
	InputTokens  int
	OutputTokens int
}

// Response is a completed generation that ended normally (end_turn).
type Response struct {
	// Text is the raw JSON the model produced. It is untrusted until
	// decoded and validated by the caller.
	Text string
	// Model is the model that actually answered, as the API reports it.
	Model string
	Usage Usage
}

// StopError reports a call that ended with max_tokens or refusal. Its
// partial text must never be parsed as output (checked before parsing,
// architecture §7.4).
type StopError struct {
	Reason  StopReason
	Partial string
	Model   string
	Usage   Usage
}

func (e *StopError) Error() string { return fmt.Sprintf("model stopped: %s", e.Reason) }

// Client calls the model. Implementations must honour ctx (the caller sets
// the timeout) and must never log the API key or the request text.
type Client interface {
	// Complete returns the whole response. A max_tokens or refusal stop
	// returns *StopError.
	Complete(ctx context.Context, req Request) (Response, error)
	// Stream returns the raw text deltas as they arrive.
	Stream(ctx context.Context, req Request) (Stream, error)
	// Model is the configured model ID, recorded with every generation.
	Model() string
}

// Stream yields raw text deltas:
//
//	for s.Next() { use(s.Delta()) }
//	if err := s.Err(); err != nil { ... }
//	resp := s.Response()
//
// Close must be called; it is safe to call more than once.
type Stream interface {
	Next() bool
	Delta() string
	// Err is nil after a normal end, *StopError after max_tokens or
	// refusal, and any other error for transport failures or ctx.
	Err() error
	// Response is valid only after Next returned false and Err is nil.
	Response() Response
	Close() error
}
