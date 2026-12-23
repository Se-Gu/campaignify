package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
)

// sseEvent is one server-sent event in the Messages API's documented format.
func sseEvent(name string, data any) string {
	b, _ := json.Marshal(data)
	return fmt.Sprintf("event: %s\ndata: %s\n\n", name, b)
}

// streamBody replays a thinking block, then the text deltas, then the final
// message_delta with stopReason. withStop=false cuts the stream before
// message_stop, as a dropped connection would.
func streamBody(stopReason string, texts []string, withStop bool) string {
	var b strings.Builder
	b.WriteString("event: ping\ndata: {\"type\": \"ping\"}\n\n")
	b.WriteString(sseEvent("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_test", "type": "message", "role": "assistant", "model": "claude-test-model-20261201",
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 321, "output_tokens": 1},
	}}))
	b.WriteString(sseEvent("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
		"content_block": map[string]any{"type": "thinking", "thinking": "", "signature": ""}}))
	b.WriteString(sseEvent("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "thinking_delta", "thinking": "Reading the brief."}}))
	b.WriteString(sseEvent("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "signature_delta", "signature": "sig"}}))
	b.WriteString(sseEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}))
	b.WriteString(sseEvent("content_block_start", map[string]any{"type": "content_block_start", "index": 1,
		"content_block": map[string]any{"type": "text", "text": ""}}))
	for _, text := range texts {
		b.WriteString(sseEvent("content_block_delta", map[string]any{"type": "content_block_delta", "index": 1,
			"delta": map[string]any{"type": "text_delta", "text": text}}))
	}
	b.WriteString(sseEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": 1}))
	b.WriteString(sseEvent("message_delta", map[string]any{"type": "message_delta",
		"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 54}}))
	if withStop {
		b.WriteString(sseEvent("message_stop", map[string]any{"type": "message_stop"}))
	}
	return b.String()
}

func newFakeStreamAPI(t *testing.T, status int, body string) (*fakeAPI, *llm.Anthropic) {
	t.Helper()
	f := &fakeAPI{status: status, body: body, contentType: "text/event-stream"}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, llm.NewAnthropic(anthropicConfig(), option.WithBaseURL(srv.URL+"/"), option.WithMaxRetries(0))
}

func contentRequest() llm.Request {
	return llm.Request{
		Task:      llm.TaskContent,
		System:    "the content prompt",
		Messages:  []llm.Message{{Role: llm.RoleUser, Text: "<segment>\nCity is İstanbul\n</segment>\n\n<brief>\nİstanbul\n</brief>"}},
		Schema:    content.NewEngine(nil).OutputSchema(),
		MaxTokens: 8000,
	}
}

// drain reads a stream to its end.
func drain(s llm.Stream) []string {
	var deltas []string
	for s.Next() {
		deltas = append(deltas, s.Delta())
	}
	return deltas
}

var textDeltas = []string{`{"sms":"Merha`, `ba Şu`, `le","email_subject":"Hi","email_body":"Body"}`}

// The streaming request is the same shape as Complete's (configured model
// and effort, adaptive thinking, the content schema, no sampling knobs, no
// prefill) plus stream:true. Only text deltas come out, in order; thinking
// never does. The final Response carries the joined text, model and usage.
func TestAnthropicStreamYieldsTextDeltasInOrder(t *testing.T) {
	f, client := newFakeStreamAPI(t, http.StatusOK, streamBody("end_turn", textDeltas, true))
	s, err := client.Stream(context.Background(), contentRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got := drain(s)
	if !reflect.DeepEqual(got, textDeltas) {
		t.Fatalf("deltas = %q, want %q", got, textDeltas)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	resp := s.Response()
	if resp.Text != strings.Join(textDeltas, "") || resp.Model != "claude-test-model-20261201" ||
		resp.Usage != (llm.Usage{InputTokens: 321, OutputTokens: 54}) {
		t.Fatalf("response = %+v", resp)
	}
	if s.Next() {
		t.Error("Next returned true after the end")
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls != 1 || !strings.HasSuffix(f.path, "/v1/messages") || !f.keyOK {
		t.Fatalf("calls = %d, path = %q, keyOK = %v", f.calls, f.path, f.keyOK)
	}
	req := f.request
	if req["stream"] != true || req["model"] != "claude-test-model" || req["max_tokens"] != float64(8000) {
		t.Errorf("stream/model/max_tokens = %v/%v/%v", req["stream"], req["model"], req["max_tokens"])
	}
	if th, _ := req["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Errorf("thinking = %v, want adaptive", req["thinking"])
	}
	oc, _ := req["output_config"].(map[string]any)
	if oc["effort"] != "high" {
		t.Errorf("output_config.effort = %v, want high", oc["effort"])
	}
	format, _ := oc["format"].(map[string]any)
	var wantSchema any
	b, _ := json.Marshal(content.NewEngine(nil).OutputSchema())
	_ = json.Unmarshal(b, &wantSchema)
	if format["type"] != "json_schema" || !reflect.DeepEqual(format["schema"], wantSchema) {
		t.Errorf("output_config.format = %v, want the content schema", format)
	}
	for _, banned := range []string{"temperature", "top_p", "top_k", "tools", "tool_choice"} {
		if _, ok := req[banned]; ok {
			t.Errorf("request carries %q", banned)
		}
	}
	msgs, _ := req["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
		t.Errorf("messages = %v, want one user message (no prefill)", req["messages"])
	}
}

// A refusal, max_tokens or a full context window at the end of the stream is
// a typed error: the text that was streamed is only Partial, and Response is
// empty, so the caller cannot mistake it for complete output.
func TestAnthropicStreamStopReasonsAreTypedErrors(t *testing.T) {
	for _, tc := range []struct {
		stop string
		want llm.StopReason
	}{
		{"refusal", llm.StopRefusal},
		{"max_tokens", llm.StopMaxTokens},
		{"model_context_window_exceeded", llm.StopMaxTokens},
	} {
		t.Run(tc.stop, func(t *testing.T) {
			_, client := newFakeStreamAPI(t, http.StatusOK, streamBody(tc.stop, textDeltas[:2], true))
			s, err := client.Stream(context.Background(), contentRequest())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			got := drain(s)
			if !reflect.DeepEqual(got, textDeltas[:2]) {
				t.Fatalf("deltas = %q", got)
			}
			var stop *llm.StopError
			if !errors.As(s.Err(), &stop) || stop.Reason != tc.want {
				t.Fatalf("Err = %v, want a %s stop", s.Err(), tc.want)
			}
			if stop.Partial != strings.Join(textDeltas[:2], "") || stop.Usage.OutputTokens != 54 {
				t.Errorf("stop = %+v", stop)
			}
			if s.Response().Text != "" {
				t.Error("Response holds text after a stop")
			}
		})
	}
}

func TestAnthropicStreamUnexpectedStopReasonIsAnError(t *testing.T) {
	_, client := newFakeStreamAPI(t, http.StatusOK, streamBody("schema_enforcement_failed", textDeltas, true))
	s, _ := client.Stream(context.Background(), contentRequest())
	defer s.Close()
	drain(s)
	var stop *llm.StopError
	if s.Err() == nil || errors.As(s.Err(), &stop) || s.Response().Text != "" {
		t.Fatalf("Err = %v, response = %+v; want a plain error and no text", s.Err(), s.Response())
	}
}

// A connection that closes before message_stop is an error, even when the
// text looks complete: it is never reported as a normal end.
func TestAnthropicStreamCutBeforeMessageStopIsAnError(t *testing.T) {
	_, client := newFakeStreamAPI(t, http.StatusOK, streamBody("end_turn", textDeltas, false))
	s, _ := client.Stream(context.Background(), contentRequest())
	defer s.Close()
	if got := drain(s); len(got) != len(textDeltas) {
		t.Fatalf("deltas = %q", got)
	}
	var stop *llm.StopError
	if s.Err() == nil || errors.As(s.Err(), &stop) || s.Response().Text != "" {
		t.Fatalf("Err = %v, response = %+v; want an error and no text", s.Err(), s.Response())
	}
}

// An HTTP error shows up as the stream's error, without the key in it.
func TestAnthropicStreamAPIErrorDoesNotLeakTheKey(t *testing.T) {
	body := `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`
	f, client := newFakeStreamAPI(t, http.StatusUnauthorized, body)
	f.contentType = "application/json"
	s, err := client.Stream(context.Background(), contentRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if drain(s) != nil {
		t.Fatal("deltas from a 401")
	}
	if s.Err() == nil || strings.Contains(s.Err().Error(), testKey) {
		t.Fatalf("Err = %v; want an error without the key", s.Err())
	}
}

func TestAnthropicStreamRefusesPrefillWithoutCallingTheAPI(t *testing.T) {
	f, client := newFakeStreamAPI(t, http.StatusOK, streamBody("end_turn", textDeltas, true))
	req := contentRequest()
	req.Messages = append(req.Messages, llm.Message{Role: llm.RoleAssistant, Text: "{"})
	if _, err := client.Stream(context.Background(), req); err == nil {
		t.Fatal("a trailing assistant message was accepted")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls != 0 {
		t.Fatalf("the API was called %d time(s)", f.calls)
	}
}
