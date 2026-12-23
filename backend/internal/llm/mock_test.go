package llm_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
)

var t0 = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func request(task llm.Task) llm.Request {
	return llm.Request{Task: task, System: "system", Messages: []llm.Message{{Role: llm.RoleUser, Text: "<brief>x</brief>"}}}
}

// The mock's chunks are valid UTF-8 pieces that reassemble into JSON that
// the real decoders accept, and the pacing goes through the injected clock.
func TestMockStreamReassemblesIntoValidOutput(t *testing.T) {
	const delay = 25 * time.Millisecond
	for _, task := range []llm.Task{llm.TaskSegment, llm.TaskContent} {
		t.Run(string(task), func(t *testing.T) {
			clock := platform.NewFakeClock(t0)
			m := llm.NewMock(clock, delay)
			s, err := m.Stream(context.Background(), request(task))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var chunks []string
			for s.Next() {
				if !utf8.ValidString(s.Delta()) {
					t.Errorf("chunk %d splits a character: %q", len(chunks), s.Delta())
				}
				chunks = append(chunks, s.Delta())
			}
			if err := s.Err(); err != nil {
				t.Fatal(err)
			}
			if len(chunks) < 2 {
				t.Fatalf("got %d chunk(s); the mock must stream", len(chunks))
			}
			text := strings.Join(chunks, "")
			resp := s.Response()
			if resp.Text != text || resp.Model != llm.MockModel {
				t.Fatalf("Response() = %q (model %q), want the joined chunks", resp.Text, resp.Model)
			}
			if got, want := clock.Now().Sub(t0), time.Duration(len(chunks)-1)*delay; got != want {
				t.Errorf("clock advanced %v, want %v (one delay between chunks)", got, want)
			}

			switch task {
			case llm.TaskSegment:
				if _, errs := segment.NewEngine().Decode([]byte(text)); len(errs) > 0 {
					t.Fatalf("segment output does not validate: %v\n%s", errs, text)
				}
			case llm.TaskContent:
				lengths := content.PlaceholderLengths{"first_name": 20, "last_name": 20, "city": 20}
				if _, errs := content.NewEngine(nil).Decode([]byte(text), lengths); len(errs) > 0 {
					t.Fatalf("content output does not validate: %v\n%s", errs, text)
				}
			}

			full, err := m.Complete(context.Background(), request(task))
			if err != nil || full.Text != text {
				t.Errorf("Complete = %q, %v; want the streamed text", full.Text, err)
			}
		})
	}
}

func TestMockStreamStopsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s, err := llm.NewMock(platform.NewFakeClock(t0), time.Millisecond).Stream(ctx, request(llm.TaskContent))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.Next() {
		t.Fatal("no first chunk")
	}
	cancel()
	if s.Next() {
		t.Fatal("Next returned a chunk after cancellation")
	}
	if !errors.Is(s.Err(), context.Canceled) {
		t.Fatalf("Err = %v, want context.Canceled", s.Err())
	}
	if s.Response().Text != "" {
		t.Error("Response is set after a failed stream")
	}
}

// The real API rejects a trailing assistant message (no prefill); so does
// the mock, so the bug shows up in tests.
func TestMockRejectsAssistantPrefill(t *testing.T) {
	req := request(llm.TaskSegment)
	req.Messages = append(req.Messages, llm.Message{Role: llm.RoleAssistant, Text: "{"})
	if _, err := llm.NewMock(platform.NewFakeClock(t0), 0).Complete(context.Background(), req); err == nil {
		t.Fatal("Complete accepted a trailing assistant message")
	}
}
