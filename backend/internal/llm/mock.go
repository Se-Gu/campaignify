package llm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// MockModel is the model ID the mock reports and generations record.
const MockModel = "mock"

// mockChunkRunes is how many code points each streamed chunk carries,
// roughly the size of a real text delta.
const mockChunkRunes = 18

// The segment output comes from the keyword planner (mock_segment.go). The
// copy is one fixed, valid output per language (mock_content.go); the
// Turkish one is written for the case's sample brief ("İstanbul'da son 30
// günde sepete ürün ekleyip satın almayan kullanıcılara %20 indirim"). Both
// are raw JSON text, so callers run their real decoding and validation.
const (
	mockContentJSON = `{"sms":"{{first_name|Değerli müşterimiz}}, sepetindeki ürünler seni bekliyor! Bugüne özel %20 indirimle siparişini tamamla.",` +
		`"email_subject":"{{first_name|Merhaba}}, sepetin için %20 indirim seni bekliyor",` +
		`"email_body":"Merhaba {{first_name|değerli müşterimiz}},\n\nSepetine eklediğin ürünler hâlâ seni bekliyor. Bugüne özel %20 indirimle siparişini tamamlayabilirsin.\n\nİndirim ödeme adımında otomatik olarak uygulanır.\n\nSevgiler,\nMağaza ekibi"}`
)

// Mock is the in-process Client used when no API key is set and in every
// test. Its pacing goes through the injected clock, so tests with a
// FakeClock run instantly. Tests can script the next calls' outputs and
// faults with Script (mock_script.go); it is safe for concurrent use.
type Mock struct {
	clock platform.Clock
	delay time.Duration

	mu       sync.Mutex
	script   []Step
	requests []Request
}

var _ Client = (*Mock)(nil)

// NewMock returns a mock that pauses chunkDelay between streamed chunks
// (platform.LLMConfig.MockChunkDelay).
func NewMock(clock platform.Clock, chunkDelay time.Duration) *Mock {
	return &Mock{clock: clock, delay: chunkDelay}
}

func (m *Mock) Model() string { return MockModel }

func (m *Mock) Complete(ctx context.Context, req Request) (Response, error) {
	step, err := m.begin(req)
	if err != nil {
		return Response{}, err
	}
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	switch step.Fault {
	case FaultTimeout:
		return Response{}, errMockTimeout
	case FaultRefusal, FaultMaxTokens:
		return Response{}, step.stopError(req)
	}
	return Response{Text: step.Text, Model: MockModel, Usage: mockUsage(req, step.Text)}, nil
}

func (m *Mock) Stream(ctx context.Context, req Request) (Stream, error) {
	step, err := m.begin(req)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if step.Fault == FaultTimeout {
		return nil, errMockTimeout
	}
	s := &mockStream{
		ctx: ctx, clock: m.clock, delay: m.delay,
		chunks: splitRunes(step.Text, mockChunkRunes),
		resp:   Response{Text: step.Text, Model: MockModel, Usage: mockUsage(req, step.Text)},
	}
	if step.Fault == FaultRefusal || step.Fault == FaultMaxTokens {
		s.final = step.stopError(req)
	}
	return s, nil
}

// begin checks the request the way the real API would reject it, records
// it, and returns what this call produces: the next scripted step, or the
// default output for the task.
func (m *Mock) begin(req Request) (Step, error) {
	if n := len(req.Messages); n == 0 || req.Messages[n-1].Role != RoleUser {
		return Step{}, errors.New("llm mock: the last message must be the user's (no assistant prefill)")
	}
	if req.Task != TaskSegment && req.Task != TaskContent {
		return Step{}, fmt.Errorf("llm mock: unknown task %q", req.Task)
	}
	m.mu.Lock()
	m.requests = append(m.requests, cloneRequest(req))
	var step Step
	scripted := len(m.script) > 0
	if scripted {
		step, m.script = m.script[0], m.script[1:]
	}
	m.mu.Unlock()

	if !scripted || (step.Text == "" && step.Fault != FaultInvalidJSON) {
		step.Text = defaultOutput(req)
	}
	switch step.Fault {
	case FaultInvalidJSON:
		if step.Text == "" {
			step.Text = mockInvalidJSON
		}
	case FaultRefusal, FaultMaxTokens:
		// The partial output is a prefix: never complete, never to be parsed.
		step.Text = string([]rune(step.Text)[:utf8.RuneCountInString(step.Text)/2])
	}
	return step, nil
}

// defaultOutput is what the mock answers when nothing is scripted.
func defaultOutput(req Request) string {
	if req.Task == TaskContent {
		return planContent(briefOf(req))
	}
	return planSegment(briefOf(req))
}

// mockUsage estimates tokens at about four code points each.
func mockUsage(req Request, out string) Usage {
	in := utf8.RuneCountInString(req.System)
	for _, msg := range req.Messages {
		in += utf8.RuneCountInString(msg.Text)
	}
	return Usage{InputTokens: (in + 3) / 4, OutputTokens: (utf8.RuneCountInString(out) + 3) / 4}
}

// splitRunes cuts s into chunks of at most n code points, never inside a
// multi-byte character.
func splitRunes(s string, n int) []string {
	var out []string
	for len(s) > 0 {
		end, count := 0, 0
		for end < len(s) && count < n {
			_, size := utf8.DecodeRuneInString(s[end:])
			end += size
			count++
		}
		out = append(out, s[:end])
		s = s[end:]
	}
	return out
}

type mockStream struct {
	ctx    context.Context
	clock  platform.Clock
	delay  time.Duration
	chunks []string
	next   int
	cur    string
	err    error
	done   bool
	resp   Response
	// final is the error the stream ends with after its last chunk: a
	// scripted refusal or max_tokens stop.
	final error
}

func (s *mockStream) Next() bool {
	if s.done {
		return false
	}
	if err := s.ctx.Err(); err != nil {
		s.err, s.done = err, true
		return false
	}
	if s.next >= len(s.chunks) {
		s.err, s.done = s.final, true
		return false
	}
	if s.next > 0 && s.delay > 0 {
		if err := s.clock.Sleep(s.ctx, s.delay); err != nil {
			s.err, s.done = err, true
			return false
		}
	}
	s.cur = s.chunks[s.next]
	s.next++
	return true
}

func (s *mockStream) Delta() string { return s.cur }

func (s *mockStream) Err() error { return s.err }

func (s *mockStream) Response() Response {
	if !s.done || s.err != nil || s.next < len(s.chunks) {
		return Response{}
	}
	return s.resp
}

func (s *mockStream) Close() error {
	s.done = true
	return nil
}
