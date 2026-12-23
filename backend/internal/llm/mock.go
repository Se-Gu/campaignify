package llm

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// MockModel is the model ID the mock reports and generations record.
const MockModel = "mock"

// mockChunkRunes is how many code points each streamed chunk carries,
// roughly the size of a real text delta.
const mockChunkRunes = 18

// Wave 1 mock: whatever the brief, it answers with one fixed, valid output
// per task, written for the case's sample brief ("İstanbul'da son 30 günde
// sepete ürün ekleyip satın almayan kullanıcılara %20 indirim"). The output
// is raw JSON text, so callers run their real decoding and validation on it.
// The keyword planner and scripted faults come later (architecture §7.6).
const (
	mockSegmentJSON = `{"segment_name":"İstanbul sepeti terk edenler","groups_operator":"and","groups":[{"operator":"and","conditions":[` +
		`{"type":"attribute_text","attribute":"city","operator":"is","values":["İstanbul"]},` +
		`{"type":"event","event":"item_added_to_cart","count_operator":"gte","count":1,"in_the_last_days":30},` +
		`{"type":"event","event":"purchase","count_operator":"eq","count":0,"in_the_last_days":30}]}],` +
		`"assumptions":["\"Sepete ürün ekleyip satın almayan\" was read as: added to cart at least once and purchased nothing, both in the last 30 days."],` +
		`"unsupported":[]}`

	mockContentJSON = `{"sms":"{{first_name|Değerli müşterimiz}}, sepetindeki ürünler seni bekliyor! Bugüne özel %20 indirimle siparişini tamamla.",` +
		`"email_subject":"{{first_name|Merhaba}}, sepetin için %20 indirim seni bekliyor",` +
		`"email_body":"Merhaba {{first_name|değerli müşterimiz}},\n\nSepetine eklediğin ürünler hâlâ seni bekliyor. Bugüne özel %20 indirimle siparişini tamamlayabilirsin.\n\nİndirim ödeme adımında otomatik olarak uygulanır.\n\nSevgiler,\nMağaza ekibi"}`
)

// Mock is the in-process Client used when no API key is set and in every
// test. Its pacing goes through the injected clock, so tests with a
// FakeClock run instantly.
type Mock struct {
	clock platform.Clock
	delay time.Duration
}

var _ Client = (*Mock)(nil)

// NewMock returns a mock that pauses chunkDelay between streamed chunks
// (platform.LLMConfig.MockChunkDelay).
func NewMock(clock platform.Clock, chunkDelay time.Duration) *Mock {
	return &Mock{clock: clock, delay: chunkDelay}
}

func (m *Mock) Model() string { return MockModel }

func (m *Mock) Complete(ctx context.Context, req Request) (Response, error) {
	text, err := mockOutput(req)
	if err != nil {
		return Response{}, err
	}
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	return Response{Text: text, Model: MockModel, Usage: mockUsage(req, text)}, nil
}

func (m *Mock) Stream(ctx context.Context, req Request) (Stream, error) {
	text, err := mockOutput(req)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &mockStream{
		ctx: ctx, clock: m.clock, delay: m.delay,
		chunks: splitRunes(text, mockChunkRunes),
		resp:   Response{Text: text, Model: MockModel, Usage: mockUsage(req, text)},
	}, nil
}

// mockOutput checks the request the way the real API would reject it, then
// picks the fixed output for the task.
func mockOutput(req Request) (string, error) {
	if n := len(req.Messages); n == 0 || req.Messages[n-1].Role != RoleUser {
		return "", errors.New("llm mock: the last message must be the user's (no assistant prefill)")
	}
	switch req.Task {
	case TaskSegment:
		return mockSegmentJSON, nil
	case TaskContent:
		return mockContentJSON, nil
	}
	return "", fmt.Errorf("llm mock: unknown task %q", req.Task)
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
		s.done = true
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
