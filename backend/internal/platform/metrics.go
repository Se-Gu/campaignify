package platform

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Metrics holds every application metric (architecture §6.6). They are
// defined in one place so names and labels cannot drift between packages.
type Metrics struct {
	// Messages counts messages reaching a status. Labels: channel, status
	// (sending, retrying, sent, failed, dropped).
	Messages *prometheus.CounterVec
	// ProviderResponses counts provider outcomes. Label code: the HTTP status
	// ("202", "429", ...) or ProviderCodeTimeout / ProviderCodeConnection.
	ProviderResponses *prometheus.CounterVec
	// Retries counts retries scheduled by the worker. Label reason: one of
	// the RetryReason* constants.
	Retries *prometheus.CounterVec
	// RateLimitWait observes how long a worker waited for a rate-limit token.
	RateLimitWait prometheus.Histogram
	// QueueDepth is the number of messages per channel not yet final
	// (queued, sending, retrying).
	QueueDepth *prometheus.GaugeVec
	// LLMRequests counts generation attempts. Labels: kind (segment,
	// content), outcome (one of the LLMOutcome* constants).
	LLMRequests *prometheus.CounterVec
	// LLMValidationFailures counts validation errors in model output.
	// Labels: kind, rule (the validation error code).
	LLMValidationFailures *prometheus.CounterVec
}

// Label values.
const (
	ProviderCodeTimeout    = "timeout"
	ProviderCodeConnection = "connection_error"

	RetryReasonThrottled   = "throttled"    // 429, or 503 with Retry-After
	RetryReasonServerError = "server_error" // 5xx without Retry-After
	RetryReasonAmbiguous   = "ambiguous"    // timeout or connection lost after the request was written
	RetryReasonConnection  = "connection"   // connection failed before the request was written

	LLMOutcomeOK        = "ok"
	LLMOutcomeInvalid   = "invalid"
	LLMOutcomeRefusal   = "refusal"
	LLMOutcomeMaxTokens = "max_tokens"
	LLMOutcomeError     = "error"
)

// NewMetrics registers every metric on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Messages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "messages_total", Help: "Messages reaching a status, by channel and status.",
		}, []string{"channel", "status"}),
		ProviderResponses: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "provider_responses_total", Help: "Provider outcomes by HTTP status or transport error.",
		}, []string{"code"}),
		Retries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "retries_total", Help: "Retries scheduled, by reason.",
		}, []string{"reason"}),
		RateLimitWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "ratelimit_wait_seconds", Help: "Time spent waiting for a rate-limit token.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		}),
		QueueDepth: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "queue_depth", Help: "Messages not yet final, by channel.",
		}, []string{"channel"}),
		LLMRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_requests_total", Help: "LLM generation attempts by kind and outcome.",
		}, []string{"kind", "outcome"}),
		LLMValidationFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_validation_failures_total", Help: "Validation errors in model output, by kind and rule.",
		}, []string{"kind", "rule"}),
	}
	reg.MustRegister(m.Messages, m.ProviderResponses, m.Retries, m.RateLimitWait,
		m.QueueDepth, m.LLMRequests, m.LLMValidationFailures)
	return m
}

// NewRegistry returns a registry with the Go and process collectors and the
// application metrics. Serve it with promhttp.HandlerFor.
func NewRegistry() (*prometheus.Registry, *Metrics) {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return reg, NewMetrics(reg)
}
