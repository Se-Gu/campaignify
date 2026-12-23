// Package platform holds what every binary shares: configuration, the clock,
// logging, metrics, the Valkey client and the health endpoints.
//
// Contract file (Wave 0): frozen after Gate 0.
package platform

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is read from the environment once, at start-up. Every value has a
// default, so `docker compose up` works with no .env file. The defaults
// assume the compose service names (postgres, valkey, mockprovider).
type Config struct {
	HTTPAddr    string     // HTTP_ADDR; the default is per binary
	LogLevel    slog.Level // LOG_LEVEL: debug|info|warn|error (default info)
	DatabaseURL string     // DATABASE_URL
	ValkeyAddr  string     // VALKEY_ADDR

	LLM          LLMConfig
	Content      ContentConfig
	Delivery     DeliveryConfig
	Seed         SeedConfig
	MockProvider MockProviderConfig
}

// LLM provider names.
const (
	LLMProviderMock      = "mock"
	LLMProviderAnthropic = "anthropic"
)

// LLMConfig configures the llm.Client (architecture §7.4, §7.6).
type LLMConfig struct {
	// Provider is "mock" or "anthropic". LLM_PROVIDER overrides; otherwise
	// it is "anthropic" when ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN is
	// set, else "mock".
	Provider string
	APIKey   Secret // ANTHROPIC_API_KEY, sent as x-api-key; never logged
	// AuthToken is sent as "Authorization: Bearer" instead of an API key
	// (ANTHROPIC_AUTH_TOKEN), as an Anthropic-compatible gateway such as
	// OpenRouter expects (D27). Set one of the two.
	AuthToken Secret
	// BaseURL points the client at an Anthropic-compatible endpoint
	// (ANTHROPIC_BASE_URL, e.g. https://openrouter.ai/api); empty means
	// Anthropic's own API.
	BaseURL string
	Model   string        // ANTHROPIC_MODEL (default claude-opus-5-5)
	Effort  string        // ANTHROPIC_EFFORT: low|medium|high|xhigh|max (default medium)
	Timeout time.Duration // LLM_TIMEOUT: bounds one generation attempt (default 120s)
	// MockChunkDelay is the pause between the mock's text chunks
	// (MOCK_LLM_CHUNK_DELAY, default 25ms). Tests set 0.
	MockChunkDelay time.Duration
}

// ContentConfig configures the copy validator (architecture §7.3).
type ContentConfig struct {
	// URLAllowlist holds the domains whose URLs copy may contain
	// (URL_ALLOWLIST, comma-separated; default empty: no URLs at all).
	URLAllowlist []string
}

// DeliveryConfig configures the worker (architecture §6.2–§6.4, D5).
type DeliveryConfig struct {
	ProviderURL     string        // PROVIDER_URL
	ProviderTimeout time.Duration // PROVIDER_TIMEOUT (default 10s)
	RatePerSecond   int           // RATE_LIMIT_PER_SECOND: 1..100 (default 95)
	MaxAttempts     int           // SEND_MAX_ATTEMPTS (default 5)
	Deadline        time.Duration // SEND_DEADLINE: from approval (default 1h)
	BackoffBase     time.Duration // BACKOFF_BASE (default 1s)
	BackoffCap      time.Duration // BACKOFF_CAP (default 60s)
	RetryAfterCap   time.Duration // RETRY_AFTER_CAP (default 5m)
	Concurrency     int           // WORKER_CONCURRENCY: per queue, per process (default 10)
	JobTimeout      time.Duration // JOB_TIMEOUT (default 30s)
	// RescueAfter is River's RescueStuckJobsAfter (RESCUE_STUCK_AFTER,
	// default 60s). It must exceed JobTimeout.
	RescueAfter      time.Duration
	FinaliseInterval time.Duration // FINALISE_INTERVAL (default 2s)
}

// SeedConfig configures the deterministic seed (architecture §2, D13).
type SeedConfig struct {
	Users int   // SEED_USERS (default 5000)
	Seed  int64 // SEED (default 42)
}

// MockProviderConfig is the mock provider's starting fault profile
// (architecture §8). The defaults give a visibly imperfect but fast demo.
type MockProviderConfig struct {
	Seed         int64         // MOCK_SEED (default 1)
	Latency      time.Duration // MOCK_LATENCY (default 20ms)
	SpikeRate    float64       // MOCK_SPIKE_RATE (default 0.01)
	SpikeLatency time.Duration // MOCK_SPIKE_LATENCY (default 800ms)
	ErrorRate    float64       // MOCK_ERROR_RATE: 5xx (default 0.02)
	ThrottleRate float64       // MOCK_THROTTLE_RATE: 429 (default 0.002)
	DropRate     float64       // MOCK_DROP_RATE: accept, then drop the connection (default 0.005)
	RetryAfter   time.Duration // MOCK_RETRY_AFTER: value sent with a 429 (default 1s)
	RateCeiling  int           // MOCK_RATE_CEILING: per channel per second (default 100)
}

// Secret is a string that never prints. Use Reveal at the one place that
// needs the value.
type Secret string

func (s Secret) String() string {
	if s == "" {
		return ""
	}
	return "[redacted]"
}

// LogValue implements slog.LogValuer.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText keeps the value out of JSON and text encodings.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// Reveal returns the secret value.
func (s Secret) Reveal() string { return string(s) }

// IsSet reports whether the secret has a value.
func (s Secret) IsSet() bool { return s != "" }

// Load reads the configuration from the process environment.
func Load(defaultHTTPAddr string) (Config, error) {
	return LoadFrom(os.LookupEnv, defaultHTTPAddr)
}

// LoadFrom reads the configuration through lookup, which tests replace.
func LoadFrom(lookup func(string) (string, bool), defaultHTTPAddr string) (Config, error) {
	r := reader{lookup: lookup}
	c := Config{
		HTTPAddr:    r.str("HTTP_ADDR", defaultHTTPAddr),
		LogLevel:    r.level("LOG_LEVEL", slog.LevelInfo),
		DatabaseURL: r.str("DATABASE_URL", "postgres://campaignify:campaignify@postgres:5432/campaignify?sslmode=disable"),
		ValkeyAddr:  r.str("VALKEY_ADDR", "valkey:6379"),
		LLM: LLMConfig{
			APIKey:         Secret(r.str("ANTHROPIC_API_KEY", "")),
			AuthToken:      Secret(r.str("ANTHROPIC_AUTH_TOKEN", "")),
			BaseURL:        r.str("ANTHROPIC_BASE_URL", ""),
			Model:          r.str("ANTHROPIC_MODEL", "claude-opus-5-5"),
			Effort:         r.str("ANTHROPIC_EFFORT", "medium"),
			Timeout:        r.dur("LLM_TIMEOUT", 120*time.Second),
			MockChunkDelay: r.dur("MOCK_LLM_CHUNK_DELAY", 25*time.Millisecond),
		},
		Content: ContentConfig{URLAllowlist: r.list("URL_ALLOWLIST")},
		Delivery: DeliveryConfig{
			ProviderURL:      r.str("PROVIDER_URL", "http://mockprovider:8090"),
			ProviderTimeout:  r.dur("PROVIDER_TIMEOUT", 10*time.Second),
			RatePerSecond:    r.int("RATE_LIMIT_PER_SECOND", 95),
			MaxAttempts:      r.int("SEND_MAX_ATTEMPTS", 5),
			Deadline:         r.dur("SEND_DEADLINE", time.Hour),
			BackoffBase:      r.dur("BACKOFF_BASE", time.Second),
			BackoffCap:       r.dur("BACKOFF_CAP", time.Minute),
			RetryAfterCap:    r.dur("RETRY_AFTER_CAP", 5*time.Minute),
			Concurrency:      r.int("WORKER_CONCURRENCY", 10),
			JobTimeout:       r.dur("JOB_TIMEOUT", 30*time.Second),
			RescueAfter:      r.dur("RESCUE_STUCK_AFTER", time.Minute),
			FinaliseInterval: r.dur("FINALISE_INTERVAL", 2*time.Second),
		},
		Seed: SeedConfig{
			Users: r.int("SEED_USERS", 5000),
			Seed:  r.int64("SEED", 42),
		},
		MockProvider: MockProviderConfig{
			Seed:         r.int64("MOCK_SEED", 1),
			Latency:      r.dur("MOCK_LATENCY", 20*time.Millisecond),
			SpikeRate:    r.float("MOCK_SPIKE_RATE", 0.01),
			SpikeLatency: r.dur("MOCK_SPIKE_LATENCY", 800*time.Millisecond),
			ErrorRate:    r.float("MOCK_ERROR_RATE", 0.02),
			ThrottleRate: r.float("MOCK_THROTTLE_RATE", 0.002),
			DropRate:     r.float("MOCK_DROP_RATE", 0.005),
			RetryAfter:   r.dur("MOCK_RETRY_AFTER", time.Second),
			RateCeiling:  r.int("MOCK_RATE_CEILING", 100),
		},
	}

	provider := r.str("LLM_PROVIDER", "")
	switch {
	case provider == LLMProviderMock || provider == LLMProviderAnthropic:
		c.LLM.Provider = provider
	case provider != "":
		r.fail("LLM_PROVIDER", provider, "want mock or anthropic")
	case c.LLM.APIKey.IsSet() || c.LLM.AuthToken.IsSet():
		c.LLM.Provider = LLMProviderAnthropic
	default:
		c.LLM.Provider = LLMProviderMock
	}
	if c.LLM.Provider == LLMProviderAnthropic && !c.LLM.APIKey.IsSet() && !c.LLM.AuthToken.IsSet() {
		r.errs = append(r.errs, errors.New("LLM_PROVIDER=anthropic needs ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN"))
	}
	r.check(!(c.LLM.APIKey.IsSet() && c.LLM.AuthToken.IsSet()), "set ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN, not both")
	if c.LLM.BaseURL != "" {
		if u, err := url.Parse(c.LLM.BaseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			r.fail("ANTHROPIC_BASE_URL", c.LLM.BaseURL, "want an http(s) URL such as https://openrouter.ai/api")
		}
	}
	switch c.LLM.Effort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		r.fail("ANTHROPIC_EFFORT", c.LLM.Effort, "want low, medium, high, xhigh or max")
	}

	d := c.Delivery
	r.check(d.RatePerSecond >= 1 && d.RatePerSecond <= 100, "RATE_LIMIT_PER_SECOND must be between 1 and 100")
	r.check(d.MaxAttempts >= 1, "SEND_MAX_ATTEMPTS must be at least 1")
	r.check(d.Concurrency >= 1, "WORKER_CONCURRENCY must be at least 1")
	r.check(d.BackoffBase > 0 && d.BackoffCap >= d.BackoffBase, "BACKOFF_BASE must be positive and BACKOFF_CAP at least BACKOFF_BASE")
	r.check(d.RescueAfter > d.JobTimeout, "RESCUE_STUCK_AFTER must exceed JOB_TIMEOUT (River requires it)")
	r.check(d.Deadline > 0 && d.ProviderTimeout > 0 && d.JobTimeout > d.ProviderTimeout,
		"SEND_DEADLINE and PROVIDER_TIMEOUT must be positive, and JOB_TIMEOUT must exceed PROVIDER_TIMEOUT")
	r.check(c.Seed.Users >= 1, "SEED_USERS must be at least 1")
	m := c.MockProvider
	for name, rate := range map[string]float64{
		"MOCK_SPIKE_RATE": m.SpikeRate, "MOCK_ERROR_RATE": m.ErrorRate,
		"MOCK_THROTTLE_RATE": m.ThrottleRate, "MOCK_DROP_RATE": m.DropRate,
	} {
		r.check(rate >= 0 && rate <= 1, name+" must be between 0 and 1")
	}
	r.check(m.RateCeiling >= 1, "MOCK_RATE_CEILING must be at least 1")

	return c, errors.Join(r.errs...)
}

// LogValue implements slog.LogValuer: the effective configuration without
// the API key's value.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("http_addr", c.HTTPAddr),
		slog.String("llm_provider", c.LLM.Provider),
		slog.String("llm_model", c.LLM.Model),
		slog.String("llm_effort", c.LLM.Effort),
		slog.Bool("anthropic_api_key_set", c.LLM.APIKey.IsSet()),
		slog.Int("rate_per_second", c.Delivery.RatePerSecond),
		slog.Int("max_attempts", c.Delivery.MaxAttempts),
		slog.Duration("deadline", c.Delivery.Deadline),
	)
}

type reader struct {
	lookup func(string) (string, bool)
	errs   []error
}

func (r *reader) str(key, def string) string {
	if v, ok := r.lookup(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func (r *reader) list(key string) []string {
	var out []string
	for _, p := range strings.Split(r.str(key, ""), ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (r *reader) int(key string, def int) int {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.fail(key, v, "want an integer")
		return def
	}
	return n
}

func (r *reader) int64(key string, def int64) int64 {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		r.fail(key, v, "want an integer")
		return def
	}
	return n
}

func (r *reader) float(key string, def float64) float64 {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		r.fail(key, v, "want a number")
		return def
	}
	return f
}

func (r *reader) dur(key string, def time.Duration) time.Duration {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		r.fail(key, v, "want a non-negative duration such as 500ms or 2s")
		return def
	}
	return d
}

func (r *reader) level(key string, def slog.Level) slog.Level {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	var l slog.Level
	if err := l.UnmarshalText([]byte(v)); err != nil {
		r.fail(key, v, "want debug, info, warn or error")
		return def
	}
	return l
}

// fail records a bad value. The value is echoed, so never call it for a
// secret.
func (r *reader) fail(key, value, want string) {
	r.errs = append(r.errs, fmt.Errorf("%s=%q: %s", key, value, want))
}

func (r *reader) check(ok bool, msg string) {
	if !ok {
		r.errs = append(r.errs, errors.New(msg))
	}
}
