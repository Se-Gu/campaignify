package llm

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Fault is a scripted failure of one mock call (architecture §7.6).
type Fault string

const (
	// FaultNone answers normally, with Step.Text or the default output.
	FaultNone Fault = ""
	// FaultInvalidJSON answers with text that is not JSON (Step.Text if
	// set, else a truncated object).
	FaultInvalidJSON Fault = "invalid_json"
	// FaultRefusal stops with stop_reason refusal: *StopError carrying half
	// of the output as Partial. A stream yields that half, then fails.
	FaultRefusal Fault = "refusal"
	// FaultMaxTokens is the same with stop_reason max_tokens.
	FaultMaxTokens Fault = "max_tokens"
	// FaultTimeout fails at once with an error wrapping
	// context.DeadlineExceeded, as if the attempt's deadline had passed,
	// without waiting on a real timer.
	FaultTimeout Fault = "timeout"
)

// Step scripts one call. The zero Step answers with the default output.
type Step struct {
	// Text replaces the default output. It is returned as is, valid or
	// not, so tests can feed a rule the validator rejects.
	Text  string
	Fault Fault
}

// mockInvalidJSON is a truncated object: what a cut-off generation looks like.
const mockInvalidJSON = `{"segment_name": "yarım kalmış", "groups": [`

var errMockTimeout = fmt.Errorf("llm mock: scripted timeout: %w", context.DeadlineExceeded)

// Script queues steps for the next calls, in order, after any already
// queued. Once the queue is empty the mock answers normally again.
func (m *Mock) Script(steps ...Step) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script = append(m.script, steps...)
}

// Requests returns a copy of every request the mock received, in order, so
// tests can check what a repair attempt sent.
func (m *Mock) Requests() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Request, len(m.requests))
	for i, r := range m.requests {
		out[i] = cloneRequest(r)
	}
	return out
}

func (s Step) stopError(req Request) *StopError {
	reason := StopRefusal
	if s.Fault == FaultMaxTokens {
		reason = StopMaxTokens
	}
	return &StopError{Reason: reason, Partial: s.Text, Model: MockModel, Usage: mockUsage(req, s.Text)}
}

// cloneRequest copies the messages, so a caller that reuses its slice
// cannot change what was recorded. The schema is shared read-only.
func cloneRequest(r Request) Request {
	r.Messages = slices.Clone(r.Messages)
	return r
}

// briefOf returns the brief: the text inside the <brief> tags of the first
// user message (repairs append later messages), or that whole message.
func briefOf(req Request) string {
	for _, msg := range req.Messages {
		if msg.Role != RoleUser {
			continue
		}
		text := msg.Text
		if i := strings.Index(text, "<brief>"); i >= 0 {
			text = text[i+len("<brief>"):]
			if j := strings.Index(text, "</brief>"); j >= 0 {
				text = text[:j]
			}
		}
		return strings.TrimSpace(text)
	}
	return ""
}
