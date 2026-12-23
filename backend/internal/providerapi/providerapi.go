// Package providerapi is the wire contract of the SMS/email provider: what
// the worker sends and what the mock provider serves (architecture §8). It is
// a leaf package, so the mock provider, which plays an external vendor, does
// not import our delivery code.
//
// Contract file (Wave 0): frozen after Gate 0.
package providerapi

import "time"

// Endpoints.
const (
	PathSMS        = "/v1/sms"
	PathEmail      = "/v1/email"
	PathAdminStats = "/admin/stats"
	// GET lists recorded deliveries; ?channel=sms|email filters.
	PathAdminDeliveries = "/admin/deliveries"
	PathAdminConfig     = "/admin/config"
	PathAdminReset      = "/admin/reset"
)

// Headers.
const (
	// HeaderIdempotencyKey is required on every send; the worker sets it to
	// the message ID and reuses it on every retry.
	HeaderIdempotencyKey = "Idempotency-Key"
	// HeaderReplayed is "true" on a response replayed for a repeated key.
	HeaderReplayed = "Idempotent-Replayed"
	// HeaderRetryAfter accompanies every 429 (and may accompany a 503):
	// delta-seconds or an HTTP-date.
	HeaderRetryAfter = "Retry-After"
)

// SMSRequest is the body of POST /v1/sms.
type SMSRequest struct {
	CampaignID string `json:"campaign_id"` // lets the mock detect duplicates (see ChannelStats)
	To         string `json:"to"`          // E.164
	Body       string `json:"body"`        // rendered text
}

// EmailRequest is the body of POST /v1/email.
type EmailRequest struct {
	CampaignID string `json:"campaign_id"`
	To         string `json:"to"`
	Subject    string `json:"subject"`
	Body       string `json:"body"` // rendered HTML
}

// Accepted is the 202 response to a send (also replayed for a repeated key).
type Accepted struct {
	ID     string `json:"id"`     // provider message ID
	Status string `json:"status"` // always "accepted"
}

// Error is the body of every non-2xx response.
type Error struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail codes: "invalid_request" (400), "missing_idempotency_key"
// (400), "idempotency_key_reused" (422: same key, different payload),
// "rate_limited" (429), "throttled" (429, injected fault),
// "internal" (500), "unavailable" (503).
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ChannelStats is the oracle the tests assert against: what the provider
// really received.
type ChannelStats struct {
	// Accepted counts 2xx responses, replays included.
	Accepted int64 `json:"accepted"`
	// UniqueDeliveries counts distinct idempotency keys that were accepted.
	UniqueDeliveries int64 `json:"unique_deliveries"`
	// Replays counts responses replayed for a repeated key.
	Replays int64 `json:"replays"`
	// DuplicateDeliveries counts the same message, meaning the same campaign
	// and recipient on this channel, accepted under two different keys. It
	// must always be 0. Two campaigns sending identical copy to one person
	// are two messages, not a duplicate.
	DuplicateDeliveries int64 `json:"duplicate_deliveries"`
	// MaxObservedRate is the highest number of accepted sends in any sliding
	// one-second window.
	MaxObservedRate int64 `json:"max_observed_rate"`
	// RateViolations counts requests rejected because the ceiling was hit.
	RateViolations int64 `json:"rate_violations"`
	// Dropped counts accept-then-drop faults (recorded, no response sent).
	Dropped int64 `json:"dropped"`
}

// Stats is the body of GET /admin/stats.
type Stats struct {
	SMS   ChannelStats `json:"sms"`
	Email ChannelStats `json:"email"`
}

// Delivery is one accepted send, as recorded by the provider.
type Delivery struct {
	ID             string    `json:"id"`
	Channel        string    `json:"channel"`
	IdempotencyKey string    `json:"idempotency_key"`
	CampaignID     string    `json:"campaign_id"`
	To             string    `json:"to"`
	Subject        string    `json:"subject,omitempty"`
	Body           string    `json:"body"`
	AcceptedAt     time.Time `json:"accepted_at"`
}

// Deliveries is the body of GET /admin/deliveries.
type Deliveries struct {
	Deliveries []Delivery `json:"deliveries"`
}

// FaultConfig is the body of POST /admin/config and the fault settings the
// mock starts with (from platform.MockProviderConfig). Rates are
// probabilities in [0, 1]; durations are in milliseconds on the wire.
type FaultConfig struct {
	Seed           int64   `json:"seed"`
	LatencyMS      int     `json:"latency_ms"`
	SpikeRate      float64 `json:"spike_rate"`
	SpikeLatencyMS int     `json:"spike_latency_ms"`
	ErrorRate      float64 `json:"error_rate"`
	ThrottleRate   float64 `json:"throttle_rate"`
	DropRate       float64 `json:"drop_rate"`
	RetryAfterMS   int     `json:"retry_after_ms"`
	RateCeiling    int     `json:"rate_ceiling"`
}
