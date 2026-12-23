package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
)

// A fake key: these tests never reach the real API.
const testKey = "sk-ant-test-not-a-real-key"

func anthropicConfig() platform.LLMConfig {
	return platform.LLMConfig{
		Provider: platform.LLMProviderAnthropic,
		APIKey:   platform.Secret(testKey),
		Model:    "claude-test-model", // proves the model comes from config
		Effort:   "high",              // not the default, so it must be sent explicitly
	}
}

// fakeAPI replays one hand-written response in the Messages API's documented
// format and keeps the request body it received.
type fakeAPI struct {
	status int
	body   string
	// contentType defaults to application/json; streams use text/event-stream.
	contentType string

	mu      sync.Mutex
	calls   int
	path    string
	keyOK   bool
	auth    string // the Authorization header
	apiKey  string // the X-Api-Key header
	request map[string]any
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls++
	f.path = r.URL.Path
	// SDK v2.27 sends WithAPIKey as "Authorization: Bearer <key>"; older
	// versions used X-Api-Key. Either way the configured key must arrive.
	f.keyOK = r.Header.Get("X-Api-Key") == testKey || r.Header.Get("Authorization") == "Bearer "+testKey
	f.auth, f.apiKey = r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
	f.request = nil
	_ = json.Unmarshal(raw, &f.request)
	f.mu.Unlock()
	ct := f.contentType
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, f.body)
}

func newFakeAPI(t *testing.T, status int, body string) (*fakeAPI, *llm.Anthropic) {
	t.Helper()
	f := &fakeAPI{status: status, body: body}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	client := llm.NewAnthropic(anthropicConfig(), option.WithBaseURL(srv.URL+"/"), option.WithMaxRetries(0))
	return f, client
}

func messageJSON(stopReason, text string) string {
	b, _ := json.Marshal(map[string]any{
		"id": "msg_test", "type": "message", "role": "assistant", "model": "claude-test-model-20261201",
		"content": []any{
			map[string]any{"type": "thinking", "thinking": "Reading the brief.", "signature": "sig"},
			map[string]any{"type": "text", "text": text},
		},
		"stop_reason": stopReason, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 321, "output_tokens": 54},
	})
	return string(b)
}

const ruleText = `{"segment_name":"İstanbul","groups_operator":"and","groups":[{"operator":"and","conditions":[{"type":"attribute_text","attribute":"city","operator":"is","values":["İstanbul"]}]}],"assumptions":[],"unsupported":[]}`

func segmentRequest() llm.Request {
	return llm.Request{
		Task:      llm.TaskSegment,
		System:    "the system prompt",
		Messages:  []llm.Message{{Role: llm.RoleUser, Text: "<brief>\nİstanbul\n</brief>"}},
		Schema:    segment.NewEngine().OutputSchema(),
		MaxTokens: 8000,
	}
}

// A gateway (D27): ANTHROPIC_BASE_URL is where the call goes, and
// ANTHROPIC_AUTH_TOKEN is sent as a Bearer token with no X-Api-Key.
func TestAnthropicGatewayUsesBaseURLAndBearerToken(t *testing.T) {
	f := &fakeAPI{status: http.StatusOK, body: messageJSON("end_turn", ruleText)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cfg := anthropicConfig()
	cfg.APIKey = ""
	cfg.AuthToken = platform.Secret("gateway-token-not-real")
	cfg.BaseURL = srv.URL + "/gateway/api"
	client := llm.NewAnthropic(cfg, option.WithMaxRetries(0))
	if _, err := client.Complete(context.Background(), segmentRequest()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path != "/gateway/api/v1/messages" {
		t.Errorf("path = %q, want /gateway/api/v1/messages", f.path)
	}
	if f.auth != "Bearer gateway-token-not-real" || f.apiKey != "" {
		t.Errorf("Authorization %q, X-Api-Key %q; want only the Bearer token", f.auth, f.apiKey)
	}
}

// The request carries the configured model and effort, adaptive thinking,
// the rule's output schema and nothing the API rejects on current models;
// the response's text block (not the thinking) comes back with usage.
func TestAnthropicCompleteSendsTheConfiguredRequest(t *testing.T) {
	f, client := newFakeAPI(t, http.StatusOK, messageJSON("end_turn", ruleText))
	resp, err := client.Complete(context.Background(), segmentRequest())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != ruleText || resp.Model != "claude-test-model-20261201" || resp.Usage != (llm.Usage{InputTokens: 321, OutputTokens: 54}) {
		t.Fatalf("response = %+v", resp)
	}
	if client.Model() != "claude-test-model" {
		t.Errorf("Model() = %q", client.Model())
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls != 1 || !strings.HasSuffix(f.path, "/v1/messages") {
		t.Fatalf("%d call(s) to %q, want one to /v1/messages", f.calls, f.path)
	}
	if !f.keyOK {
		t.Error("the configured API key was not sent (X-Api-Key or Authorization: Bearer)")
	}
	req := f.request
	if req["model"] != "claude-test-model" {
		t.Errorf("model = %v", req["model"])
	}
	if req["max_tokens"] != float64(8000) {
		t.Errorf("max_tokens = %v", req["max_tokens"])
	}
	if th, _ := req["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Errorf("thinking = %v, want adaptive", req["thinking"])
	}
	oc, _ := req["output_config"].(map[string]any)
	if oc["effort"] != "high" {
		t.Errorf("output_config.effort = %v, want high", oc["effort"])
	}
	format, _ := oc["format"].(map[string]any)
	if format["type"] != "json_schema" {
		t.Errorf("output_config.format.type = %v", format["type"])
	}
	var wantSchema any
	b, _ := json.Marshal(segment.NewEngine().OutputSchema())
	_ = json.Unmarshal(b, &wantSchema)
	if !reflect.DeepEqual(format["schema"], wantSchema) {
		t.Errorf("output_config.format.schema differs from segment.Engine.OutputSchema()")
	}
	for _, banned := range []string{"temperature", "top_p", "top_k", "tools", "tool_choice"} {
		if _, ok := req[banned]; ok {
			t.Errorf("request carries %q", banned)
		}
	}
	sys, _ := req["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["text"] != "the system prompt" {
		t.Errorf("system = %v", req["system"])
	}
	msgs, _ := req["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
		t.Errorf("messages = %v, want one user message (no prefill)", req["messages"])
	}
}

// Refusal and max_tokens are typed errors; their text is only Partial and
// never comes back as a Response to parse.
func TestAnthropicStopReasonsAreTypedErrors(t *testing.T) {
	for _, tc := range []struct {
		stop string
		want llm.StopReason
	}{
		{"refusal", llm.StopRefusal},
		{"max_tokens", llm.StopMaxTokens},
		{"model_context_window_exceeded", llm.StopMaxTokens},
	} {
		t.Run(tc.stop, func(t *testing.T) {
			_, client := newFakeAPI(t, http.StatusOK, messageJSON(tc.stop, `{"segment_name":"yar`))
			resp, err := client.Complete(context.Background(), segmentRequest())
			var stop *llm.StopError
			if !errors.As(err, &stop) || stop.Reason != tc.want {
				t.Fatalf("err = %v, want a %s stop", err, tc.want)
			}
			if resp.Text != "" || stop.Partial != `{"segment_name":"yar` || stop.Usage.OutputTokens != 54 {
				t.Fatalf("resp = %+v, stop = %+v", resp, stop)
			}
		})
	}
}

func TestAnthropicUnexpectedStopReasonIsAnError(t *testing.T) {
	_, client := newFakeAPI(t, http.StatusOK, messageJSON("schema_enforcement_failed", ruleText))
	resp, err := client.Complete(context.Background(), segmentRequest())
	var stop *llm.StopError
	if err == nil || errors.As(err, &stop) || resp.Text != "" {
		t.Fatalf("resp = %+v, err = %v; want a plain error and no text", resp, err)
	}
}

// An API error comes back as an error that does not carry the key.
func TestAnthropicAPIErrorDoesNotLeakTheKey(t *testing.T) {
	body := `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`
	_, client := newFakeAPI(t, http.StatusUnauthorized, body)
	_, err := client.Complete(context.Background(), segmentRequest())
	if err == nil {
		t.Fatal("no error for a 401")
	}
	if strings.Contains(err.Error(), testKey) {
		t.Fatal("the error message contains the API key")
	}
}

func TestAnthropicRefusesPrefillWithoutCallingTheAPI(t *testing.T) {
	f, client := newFakeAPI(t, http.StatusOK, messageJSON("end_turn", ruleText))
	req := segmentRequest()
	req.Messages = append(req.Messages, llm.Message{Role: llm.RoleAssistant, Text: "{"})
	if _, err := client.Complete(context.Background(), req); err == nil {
		t.Fatal("a trailing assistant message was accepted")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls != 0 {
		t.Fatalf("the API was called %d time(s)", f.calls)
	}
}

// With a key set, New returns the API client instead of refusing to start
// (found at Gate 1); without one it returns the mock.
func TestNewSelectsTheClientByProvider(t *testing.T) {
	clock := platform.NewFakeClock(t0)
	c, err := llm.New(anthropicConfig(), clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.(*llm.Anthropic); !ok || c.Model() != "claude-test-model" {
		t.Fatalf("New(anthropic) = %T (model %q)", c, c.Model())
	}

	c, err = llm.New(platform.LLMConfig{Provider: platform.LLMProviderMock}, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.(*llm.Mock); !ok {
		t.Fatalf("New(mock) = %T", c)
	}

	noKey := anthropicConfig()
	noKey.APIKey = ""
	if _, err := llm.New(noKey, clock); err == nil {
		t.Fatal("New(anthropic) without a key succeeded")
	}
}
