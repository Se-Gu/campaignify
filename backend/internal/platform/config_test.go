package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(kv map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := kv[k]; return v, ok }
}

func TestLoadDefaultsWorkWithNoEnvironment(t *testing.T) {
	c, err := LoadFrom(env(nil), ":8080")
	if err != nil {
		t.Fatalf("defaults must be valid: %v", err)
	}
	if c.LLM.Provider != LLMProviderMock {
		t.Errorf("no key: provider = %q, want mock", c.LLM.Provider)
	}
	if c.LLM.Model != "claude-opus-5-5" || c.LLM.Effort != "medium" {
		t.Errorf("model/effort = %q/%q", c.LLM.Model, c.LLM.Effort)
	}
	d := c.Delivery
	if d.RatePerSecond != 95 || d.MaxAttempts != 5 || d.Deadline != time.Hour ||
		d.BackoffBase != time.Second || d.BackoffCap != time.Minute || d.RetryAfterCap != 5*time.Minute ||
		d.JobTimeout != 30*time.Second || d.RescueAfter != time.Minute {
		t.Errorf("delivery defaults differ from D5/§6.2: %+v", d)
	}
	if c.HTTPAddr != ":8080" || c.ValkeyAddr != "valkey:6379" {
		t.Errorf("addr defaults: %q %q", c.HTTPAddr, c.ValkeyAddr)
	}
	if len(c.Content.URLAllowlist) != 0 {
		t.Errorf("URL allowlist must default to empty, got %v", c.Content.URLAllowlist)
	}
}

func TestLoadPicksAnthropicWhenKeyIsSet(t *testing.T) {
	c, err := LoadFrom(env(map[string]string{"ANTHROPIC_API_KEY": "sk-test-not-real"}), ":1")
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.Provider != LLMProviderAnthropic {
		t.Errorf("provider = %q, want anthropic", c.LLM.Provider)
	}
	c, err = LoadFrom(env(map[string]string{"ANTHROPIC_API_KEY": "sk-test-not-real", "LLM_PROVIDER": "mock"}), ":1")
	if err != nil || c.LLM.Provider != LLMProviderMock {
		t.Errorf("LLM_PROVIDER=mock must override the key: %q, %v", c.LLM.Provider, err)
	}
}

func TestLoadGatewayWithBearerToken(t *testing.T) {
	c, err := LoadFrom(env(map[string]string{
		"ANTHROPIC_AUTH_TOKEN": "or-test-not-real",
		"ANTHROPIC_BASE_URL":   "https://openrouter.ai/api",
	}), ":1")
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.Provider != LLMProviderAnthropic || c.LLM.BaseURL != "https://openrouter.ai/api" || c.LLM.APIKey.IsSet() {
		t.Errorf("provider %q, base %q, api key set %v; want anthropic via the gateway with only the token",
			c.LLM.Provider, c.LLM.BaseURL, c.LLM.APIKey.IsSet())
	}
}

func TestLoadOverrides(t *testing.T) {
	c, err := LoadFrom(env(map[string]string{
		"RATE_LIMIT_PER_SECOND": "50", "SEND_DEADLINE": "90s", "URL_ALLOWLIST": " Example.com, ,shop.test ",
		"LOG_LEVEL": "debug", "MOCK_DROP_RATE": "0.5",
	}), ":1")
	if err != nil {
		t.Fatal(err)
	}
	if c.Delivery.RatePerSecond != 50 || c.Delivery.Deadline != 90*time.Second {
		t.Errorf("overrides not applied: %+v", c.Delivery)
	}
	if got := strings.Join(c.Content.URLAllowlist, ","); got != "example.com,shop.test" {
		t.Errorf("allowlist = %q", got)
	}
	if c.LogLevel != slog.LevelDebug || c.MockProvider.DropRate != 0.5 {
		t.Errorf("level %v drop %v", c.LogLevel, c.MockProvider.DropRate)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	cases := map[string]map[string]string{
		"rate above the case limit":          {"RATE_LIMIT_PER_SECOND": "101"},
		"rate zero":                          {"RATE_LIMIT_PER_SECOND": "0"},
		"not a number":                       {"SEND_MAX_ATTEMPTS": "five"},
		"bad duration":                       {"SEND_DEADLINE": "an hour"},
		"negative duration":                  {"BACKOFF_BASE": "-1s"},
		"rescue not after job timeout":       {"RESCUE_STUCK_AFTER": "30s"},
		"cap below base":                     {"BACKOFF_BASE": "2s", "BACKOFF_CAP": "1s"},
		"unknown provider":                   {"LLM_PROVIDER": "openai"},
		"anthropic without key":              {"LLM_PROVIDER": "anthropic"},
		"unknown effort":                     {"ANTHROPIC_EFFORT": "extreme"},
		"probability out of range":           {"MOCK_ERROR_RATE": "1.5"},
		"job timeout below provider timeout": {"JOB_TIMEOUT": "5s"},
		"key and token both set":             {"ANTHROPIC_API_KEY": "a", "ANTHROPIC_AUTH_TOKEN": "b"},
		"base URL without scheme":            {"ANTHROPIC_BASE_URL": "openrouter.ai/api"},
		"base URL other scheme":              {"ANTHROPIC_BASE_URL": "ftp://openrouter.ai/api"},
	}
	for name, kv := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadFrom(env(kv), ":1"); err == nil {
				t.Fatalf("expected an error for %v", kv)
			}
		})
	}
}

func TestSecretNeverPrints(t *testing.T) {
	const key = "sk-ant-secret-value"
	c, err := LoadFrom(env(map[string]string{"ANTHROPIC_API_KEY": key, "ANTHROPIC_EFFORT": "bogus"}), ":1")
	if err == nil {
		t.Fatal("expected an effort error")
	}
	var buf bytes.Buffer
	log := NewLogger(&buf, slog.LevelDebug, "test")
	log.Info("config", slog.Any("config", c), slog.Any("key", c.LLM.APIKey))
	js, _ := json.Marshal(struct{ K Secret }{c.LLM.APIKey})
	for where, s := range map[string]string{
		"error": err.Error(), "log": buf.String(), "json": string(js), "%v": c.LLM.APIKey.String(),
	} {
		if strings.Contains(s, key) {
			t.Errorf("the API key leaked into the %s output", where)
		}
	}
	if c.LLM.APIKey.Reveal() != key {
		t.Error("Reveal must return the value")
	}
}

func TestFakeClock(t *testing.T) {
	start := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	c := NewFakeClock(start)
	if err := c.Sleep(context.Background(), 3*time.Second); err != nil {
		t.Fatal(err)
	}
	c.Advance(2 * time.Second)
	if got := c.Now().Sub(start); got != 5*time.Second {
		t.Errorf("elapsed = %v, want 5s", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Sleep(ctx, time.Hour); err == nil {
		t.Error("Sleep on a cancelled context must fail")
	}
	if got := c.Now().Sub(start); got != 5*time.Second {
		t.Errorf("a cancelled Sleep must not advance the clock, elapsed = %v", got)
	}
}
