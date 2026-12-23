// Package mockprovider plays the external SMS/email vendor (architecture §8).
// It imports only the wire contract (providerapi), never our delivery code.
//
// Wave 1: endpoints, required Idempotency-Key with replay, and the admin
// oracle. Faults (latency, 5xx, 429, accept-then-drop) and the rate ceiling
// come in Wave 5; the fault config is stored and served but not applied yet.
package mockprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// maxRequestBody bounds a send request.
const maxRequestBody = 64 << 10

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

func (p *Provider) resetLocked() {
	p.keys = map[string]keyed{}
	p.deliveries = nil
	p.nextID = 0
	p.channels = map[channel.Channel]*channelState{}
	for _, ch := range channel.All() {
		p.channels[ch] = &channelState{payload: map[string]string{}}
	}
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
	d.Channel = string(ch)
	d.IdempotencyKey = key
	fp := fingerprint(d)

	p.mu.Lock()
	defer p.mu.Unlock()
	cs := p.channels[ch]
	now := p.clock.Now()

	if prev, ok := p.keys[key]; ok {
		if prev.fingerprint != fp {
			writeError(w, http.StatusUnprocessableEntity, "idempotency_key_reused",
				"this Idempotency-Key was used with a different request")
			return
		}
		cs.stats.Replays++
		p.countAccepted(cs, now)
		w.Header().Set(providerapi.HeaderReplayed, "true")
		writeRaw(w, prev.resp)
		return
	}

	// A new key: a new delivery.
	p.nextID++
	d.ID = fmt.Sprintf("pm_%08d", p.nextID)
	d.AcceptedAt = now
	body, _ := json.Marshal(providerapi.Accepted{ID: d.ID, Status: "accepted"})
	resp := response{status: http.StatusAccepted, body: body}
	p.keys[key] = keyed{fingerprint: fp, resp: resp}
	p.deliveries = append(p.deliveries, d)

	cs.stats.UniqueDeliveries++
	pk := payloadKey(d)
	if other, seen := cs.payload[pk]; seen && other != key {
		cs.stats.DuplicateDeliveries++
	} else if !seen {
		cs.payload[pk] = key
	}
	p.countAccepted(cs, now)
	writeRaw(w, resp)
}

// countAccepted records one 2xx and updates the sliding one-second maximum.
func (p *Provider) countAccepted(cs *channelState, now time.Time) {
	cs.stats.Accepted++
	cutoff := now.Add(-time.Second)
	i := 0
	for i < len(cs.window) && !cs.window[i].After(cutoff) {
		i++
	}
	cs.window = append(cs.window[i:], now)
	if n := int64(len(cs.window)); n > cs.stats.MaxObservedRate {
		cs.stats.MaxObservedRate = n
	}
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

// reset forgets every key, delivery and counter; the config stays.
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
