// Package mockprovider plays the external SMS/email vendor (architecture §8).
// It imports only the wire contract (providerapi), never our delivery code.
//
// What it simulates, per request and in this order:
//
//  1. 400 for a missing key or an invalid body (no fault draws);
//  2. seeded faults: latency (with spikes), then 5xx, else 429 with a
//     Retry-After that alternates delta-seconds and an HTTP date, else
//     accept-then-drop;
//  3. 422 for a reused key with a different payload;
//  4. the per-channel ceiling: at most RateCeiling accepted requests in any
//     sliding one-second window, otherwise 429 "rate_limited" and a counted
//     rate violation;
//  5. idempotency: a new key is one delivery, a repeated key replays the
//     recorded response;
//  6. accept-then-drop: the delivery is recorded and the connection is closed
//     without a response, so the sender must retry with the same key.
//
// Faults reproduce from FaultConfig.Seed: every valid request draws the same
// fixed number of values from one seeded generator, under the provider lock,
// so the same sequential request order gives the same outcomes. Concurrent
// requests draw in arrival order, which the scheduler decides.
package mockprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// maxRequestBody bounds a send request.
const maxRequestBody = 64 << 10

// defaultCeiling applies when the config carries no ceiling.
const defaultCeiling = 100

// FaultConfigFrom converts the environment's fault profile to the wire form.
func FaultConfigFrom(c platform.MockProviderConfig) providerapi.FaultConfig {
	return providerapi.FaultConfig{
		Seed:           c.Seed,
		LatencyMS:      int(c.Latency.Milliseconds()),
		SpikeRate:      c.SpikeRate,
		SpikeLatencyMS: int(c.SpikeLatency.Milliseconds()),
		ErrorRate:      c.ErrorRate,
		ThrottleRate:   c.ThrottleRate,
		DropRate:       c.DropRate,
		RetryAfterMS:   int(c.RetryAfter.Milliseconds()),
		RateCeiling:    c.RateCeiling,
	}
}

// response is a recorded reply, replayed verbatim for a repeated key.
type response struct {
	status int
	body   []byte
}

// keyed is what the provider remembers per idempotency key.
type keyed struct {
	fingerprint string // channel + payload
	resp        response
}

type channelState struct {
	stats   providerapi.ChannelStats
	window  []time.Time // accept times within the last second
	payload map[string]string
}

// Provider is the mock provider. It is an http.Handler; all state is in
// memory and guarded by one mutex (a test double, not a throughput target).
type Provider struct {
	clock platform.Clock
	mux   *http.ServeMux

	mu         sync.Mutex
	cfg        providerapi.FaultConfig
	keys       map[string]keyed
	deliveries []providerapi.Delivery
	channels   map[channel.Channel]*channelState
	nextID     int64
	rng        *rand.Rand // seeded from cfg.Seed; used only under mu
	throttles  int        // injected 429s so far; picks the Retry-After format
}

// New returns a provider starting with cfg.
func New(cfg providerapi.FaultConfig, clock platform.Clock) *Provider {
	p := &Provider{clock: clock, cfg: cfg, mux: http.NewServeMux()}
	p.resetLocked()
	p.mux.HandleFunc("POST "+providerapi.PathSMS, func(w http.ResponseWriter, r *http.Request) { p.send(w, r, channel.SMS) })
	p.mux.HandleFunc("POST "+providerapi.PathEmail, func(w http.ResponseWriter, r *http.Request) { p.send(w, r, channel.Email) })
	p.mux.HandleFunc("GET "+providerapi.PathAdminStats, p.stats)
	p.mux.HandleFunc("GET "+providerapi.PathAdminDeliveries, p.listDeliveries)
	p.mux.HandleFunc("GET "+providerapi.PathAdminConfig, p.getConfig)
	p.mux.HandleFunc("POST "+providerapi.PathAdminConfig, p.setConfig)
	p.mux.HandleFunc("POST "+providerapi.PathAdminReset, p.reset)
	return p
}

// ServeHTTP implements http.Handler.
func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) { p.mux.ServeHTTP(w, r) }

// seedLocked restarts the fault sequence from the configured seed.
func (p *Provider) seedLocked() {
	p.rng = rand.New(rand.NewPCG(uint64(p.cfg.Seed), 0x9e3779b97f4a7c15))
	p.throttles = 0
}

func (p *Provider) resetLocked() {
	p.seedLocked()
	p.keys = map[string]keyed{}
	p.deliveries = nil
	p.nextID = 0
	p.channels = map[channel.Channel]*channelState{}
	for _, ch := range channel.All() {
		p.channels[ch] = &channelState{payload: map[string]string{}}
	}
}

// faultPlan is what the seeded generator decided for one request.
type faultPlan struct {
	delay       time.Duration
	failStatus  int // 500, 503 or 429 (injected); 0 for none
	throttleSeq int // which injected 429 this is (0-based)
	retryAfter  time.Duration
	drop        bool
}

// planLocked draws the faults for one request. It always consumes the same
// five values, whatever the outcome, so one request's result never shifts
// the draws of the next.
func (p *Provider) planLocked() faultPlan {
	uSpike, uErr, uKind, uThrottle, uDrop := p.rng.Float64(), p.rng.Float64(), p.rng.Float64(), p.rng.Float64(), p.rng.Float64()
	c := p.cfg
	plan := faultPlan{
		delay:      time.Duration(c.LatencyMS) * time.Millisecond,
		retryAfter: time.Duration(c.RetryAfterMS) * time.Millisecond,
	}
	if uSpike < c.SpikeRate {
		plan.delay = time.Duration(c.SpikeLatencyMS) * time.Millisecond
	}
	switch {
	case uErr < c.ErrorRate:
		plan.failStatus = http.StatusInternalServerError
		if uKind >= 0.5 {
			plan.failStatus = http.StatusServiceUnavailable
		}
	case uThrottle < c.ThrottleRate:
		plan.failStatus = http.StatusTooManyRequests
		plan.throttleSeq = p.throttles
		p.throttles++
	default:
		plan.drop = uDrop < c.DropRate
	}
	return plan
}

type outcomeKind int

const (
	outcomeAccepted outcomeKind = iota
	outcomeDropped
	outcomeKeyReused
	outcomeRateLimited
)

// outcome is the result of the stateful part of a send, decided under the lock.
type outcome struct {
	kind       outcomeKind
	resp       response
	replay     bool
	retryAfter int // seconds, for outcomeRateLimited
}

func (p *Provider) send(w http.ResponseWriter, r *http.Request, ch channel.Channel) {
	key := strings.TrimSpace(r.Header.Get(providerapi.HeaderIdempotencyKey))
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing_idempotency_key", "the Idempotency-Key header is required")
		return
	}
	d, err := decodeSend(r, ch)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	// Read what is left of the body, so closing the connection later (a
	// drop) does not turn into a reset for the client.
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxRequestBody))
	d.Channel = string(ch)
	d.IdempotencyKey = key
	fp := fingerprint(d)

	p.mu.Lock()
	plan := p.planLocked()
	p.mu.Unlock()

	if plan.delay > 0 {
		if err := p.clock.Sleep(r.Context(), plan.delay); err != nil {
			return // the client gave up; nothing was recorded
		}
	}
	switch plan.failStatus {
	case http.StatusTooManyRequests:
		w.Header().Set(providerapi.HeaderRetryAfter, retryAfterValue(plan.throttleSeq, plan.retryAfter, p.clock.Now()))
		writeError(w, http.StatusTooManyRequests, "throttled", "injected fault: too many requests")
		return
	case http.StatusInternalServerError:
		writeError(w, http.StatusInternalServerError, "internal", "injected fault: internal error")
		return
	case http.StatusServiceUnavailable:
		if secs := ceilSeconds(plan.retryAfter); secs > 0 {
			w.Header().Set(providerapi.HeaderRetryAfter, strconv.FormatInt(secs, 10))
		}
		writeError(w, http.StatusServiceUnavailable, "unavailable", "injected fault: service unavailable")
		return
	}

	out := p.admit(ch, key, fp, d, plan.drop)
	switch out.kind {
	case outcomeKeyReused:
		writeError(w, http.StatusUnprocessableEntity, "idempotency_key_reused",
			"this Idempotency-Key was used with a different request")
	case outcomeRateLimited:
		w.Header().Set(providerapi.HeaderRetryAfter, strconv.Itoa(out.retryAfter))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "rate_violation: the per-second ceiling for this channel was reached")
	case outcomeDropped:
		dropConnection(w)
	default:
		if out.replay {
			w.Header().Set(providerapi.HeaderReplayed, "true")
		}
		writeRaw(w, out.resp)
	}
}

// admit is the stateful part of a send. Everything from the key lookup to
// the insert happens under one lock, so concurrent requests with one key
// make exactly one delivery.
func (p *Provider) admit(ch channel.Channel, key, fp string, d providerapi.Delivery, drop bool) outcome {
	p.mu.Lock()
	defer p.mu.Unlock()
	cs := p.channels[ch]
	now := p.clock.Now()

	prev, seen := p.keys[key]
	if seen && prev.fingerprint != fp {
		return outcome{kind: outcomeKeyReused}
	}

	ceiling := p.cfg.RateCeiling
	if ceiling <= 0 {
		ceiling = defaultCeiling
	}
	pruneWindow(cs, now)
	if len(cs.window) >= ceiling {
		cs.stats.RateViolations++
		wait := cs.window[0].Add(time.Second).Sub(now)
		return outcome{kind: outcomeRateLimited, retryAfter: int(max(ceilSeconds(wait), 1))}
	}

	resp := prev.resp
	if !seen {
		p.nextID++
		d.ID = fmt.Sprintf("pm_%08d", p.nextID)
		d.AcceptedAt = now
		body, _ := json.Marshal(providerapi.Accepted{ID: d.ID, Status: "accepted"})
		resp = response{status: http.StatusAccepted, body: body}
		p.keys[key] = keyed{fingerprint: fp, resp: resp}
		p.deliveries = append(p.deliveries, d)

		cs.stats.UniqueDeliveries++
		pk := payloadKey(d)
		if other, dup := cs.payload[pk]; dup && other != key {
			cs.stats.DuplicateDeliveries++
		} else if !dup {
			cs.payload[pk] = key
		}
	}

	// The provider handled the request, so it counts toward the ceiling and
	// the measured peak even when the response is then dropped.
	cs.window = append(cs.window, now)
	if n := int64(len(cs.window)); n > cs.stats.MaxObservedRate {
		cs.stats.MaxObservedRate = n
	}
	if drop {
		cs.stats.Dropped++
		return outcome{kind: outcomeDropped}
	}
	cs.stats.Accepted++
	if seen {
		cs.stats.Replays++
	}
	return outcome{kind: outcomeAccepted, resp: resp, replay: seen}
}

// pruneWindow forgets accept times older than one second.
func pruneWindow(cs *channelState, now time.Time) {
	cutoff := now.Add(-time.Second)
	i := 0
	for i < len(cs.window) && !cs.window[i].After(cutoff) {
		i++
	}
	cs.window = cs.window[i:]
}

// dropConnection closes the connection without writing a response, after the
// delivery was recorded: the lost-response case. Hijacking is the real thing;
// aborting the handler is the fallback where hijacking is not available.
func dropConnection(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

// ceilSeconds rounds d up to whole seconds (never negative).
func ceilSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64((d + time.Second - 1) / time.Second)
}

// retryAfterValue is the Retry-After of the n-th injected 429: delta-seconds
// for even n, an HTTP date for odd n. Both mean "not before now+d" rounded up
// to a whole second, because the HTTP date has no sub-second part.
func retryAfterValue(n int, d time.Duration, now time.Time) string {
	if n%2 == 0 {
		return strconv.FormatInt(ceilSeconds(d), 10)
	}
	t := now.Add(d)
	if whole := t.Truncate(time.Second); whole.Before(t) {
		t = whole.Add(time.Second)
	}
	return t.UTC().Format(http.TimeFormat)
}

func decodeSend(r *http.Request, ch channel.Channel) (providerapi.Delivery, error) {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody))
	dec.DisallowUnknownFields()
	var d providerapi.Delivery
	switch ch {
	case channel.SMS:
		var req providerapi.SMSRequest
		if err := dec.Decode(&req); err != nil {
			return d, fmt.Errorf("body: %w", err)
		}
		d.CampaignID, d.To, d.Body = req.CampaignID, req.To, req.Body
	default:
		var req providerapi.EmailRequest
		if err := dec.Decode(&req); err != nil {
			return d, fmt.Errorf("body: %w", err)
		}
		if strings.TrimSpace(req.Subject) == "" {
			return d, errors.New("subject is required")
		}
		d.CampaignID, d.To, d.Subject, d.Body = req.CampaignID, req.To, req.Subject, req.Body
	}
	if strings.TrimSpace(d.CampaignID) == "" {
		return d, errors.New("campaign_id is required")
	}
	if strings.TrimSpace(d.To) == "" {
		return d, errors.New("to is required")
	}
	if strings.TrimSpace(d.Body) == "" {
		return d, errors.New("body is required")
	}
	return d, nil
}

// fingerprint identifies a request for idempotency: channel and payload.
func fingerprint(d providerapi.Delivery) string {
	return hash(d.Channel, d.CampaignID, d.To, d.Subject, d.Body)
}

// payloadKey identifies one message for the duplicate-delivery oracle: the
// campaign and the recipient (the channel is implied by the per-channel map).
// The copy is left out on purpose: a re-rendered body under a new key is
// still the same message reaching the same person twice.
func payloadKey(d providerapi.Delivery) string { return hash(d.CampaignID, d.To) }

func hash(parts ...string) string {
	h := sha256.New()
	for _, s := range parts {
		fmt.Fprintf(h, "%d:%s\x00", len(s), s)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (p *Provider) stats(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	s := providerapi.Stats{SMS: p.channels[channel.SMS].stats, Email: p.channels[channel.Email].stats}
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, s)
}

func (p *Provider) listDeliveries(w http.ResponseWriter, r *http.Request) {
	filter := r.URL.Query().Get("channel")
	if filter != "" && !channel.Channel(filter).Valid() {
		writeError(w, http.StatusBadRequest, "invalid_request", "channel must be sms or email")
		return
	}
	p.mu.Lock()
	out := providerapi.Deliveries{Deliveries: []providerapi.Delivery{}}
	for _, d := range p.deliveries {
		if filter == "" || d.Channel == filter {
			out.Deliveries = append(out.Deliveries, d)
		}
	}
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (p *Provider) getConfig(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	c := p.cfg
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, c)
}

func (p *Provider) setConfig(w http.ResponseWriter, r *http.Request) {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxRequestBody))
	dec.DisallowUnknownFields()
	var c providerapi.FaultConfig
	if err := dec.Decode(&c); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("body: %v", err))
		return
	}
	if err := validateConfig(c); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	p.mu.Lock()
	p.cfg = c
	p.seedLocked() // new faults start a new reproducible sequence
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, c)
}

func validateConfig(c providerapi.FaultConfig) error {
	var errs []error
	for name, rate := range map[string]float64{
		"spike_rate": c.SpikeRate, "error_rate": c.ErrorRate,
		"throttle_rate": c.ThrottleRate, "drop_rate": c.DropRate,
	} {
		if rate < 0 || rate > 1 {
			errs = append(errs, fmt.Errorf("%s must be between 0 and 1", name))
		}
	}
	if c.LatencyMS < 0 || c.SpikeLatencyMS < 0 || c.RetryAfterMS < 0 {
		errs = append(errs, errors.New("durations must not be negative"))
	}
	if c.RateCeiling < 1 {
		errs = append(errs, errors.New("rate_ceiling must be at least 1"))
	}
	return errors.Join(errs...)
}

// reset forgets every key, delivery and counter and restarts the fault
// sequence from the seed; the config stays.
func (p *Provider) reset(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	p.resetLocked()
	p.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func writeRaw(w http.ResponseWriter, r response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(r.status)
	_, _ = w.Write(r.body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeRaw(w, response{status: status, body: append(b, '\n')})
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, providerapi.Error{Error: providerapi.ErrorDetail{Code: code, Message: msg}})
}
