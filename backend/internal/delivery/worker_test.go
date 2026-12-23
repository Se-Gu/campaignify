package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
	"github.com/Se-Gu/campaignify/backend/internal/ratelimit"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// ---- test doubles -------------------------------------------------------

// engine renders {{name}} placeholders by plain substitution.
type engine struct{}

func (engine) Decode([]byte, content.PlaceholderLengths) (content.Content, validation.Errors) {
	return content.Content{}, nil
}
func (engine) Validate(content.Content, content.PlaceholderLengths) validation.Errors { return nil }
func (engine) Measure(content.Content, content.PlaceholderLengths) content.Measurement {
	return content.Measurement{}
}
func (engine) Render(template string, v content.Vars) string {
	for k, val := range v {
		template = strings.ReplaceAll(template, "{{"+k+"}}", val)
	}
	return template
}
func (e engine) RenderEmailHTML(subject, body string, v content.Vars) string {
	return "<h1>" + e.Render(subject, v) + "</h1><p>" + e.Render(body, v) + "</p>"
}
func (engine) OutputSchema() map[string]any { return nil }

// fakeLimiter grants every token at once and records what the worker asked.
type fakeLimiter struct {
	mu        sync.Mutex
	waitErr   error
	pausedErr error
	paused    map[channel.Channel]time.Time
	waits     map[channel.Channel]int
	pauses    []pauseCall
	// onWait runs inside Wait, before it returns.
	onWait func()
}

type pauseCall struct {
	Channel channel.Channel
	Until   time.Time
}

func newFakeLimiter() *fakeLimiter {
	return &fakeLimiter{paused: map[channel.Channel]time.Time{}, waits: map[channel.Channel]int{}}
}

func (l *fakeLimiter) Wait(_ context.Context, ch channel.Channel) error {
	l.mu.Lock()
	l.waits[ch]++
	err, hook := l.waitErr, l.onWait
	l.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (l *fakeLimiter) Pause(_ context.Context, ch channel.Channel, until time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pauses = append(l.pauses, pauseCall{ch, until})
	if until.After(l.paused[ch]) { // only ever extends, like the real one
		l.paused[ch] = until
	}
	return nil
}

func (l *fakeLimiter) PausedUntil(_ context.Context, ch channel.Channel) (time.Time, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pausedErr != nil {
		return time.Time{}, false, l.pausedErr
	}
	until, ok := l.paused[ch]
	return until, ok, nil
}

func (l *fakeLimiter) Ready(context.Context) error { return nil }

func (l *fakeLimiter) setPause(ch channel.Channel, until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paused[ch] = until
}

func (l *fakeLimiter) waitCount(ch channel.Channel) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waits[ch]
}

func (l *fakeLimiter) pauseCalls() []pauseCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]pauseCall(nil), l.pauses...)
}

var _ ratelimit.Limiter = (*fakeLimiter)(nil)

// request is what the provider stand-in saw.
type request struct {
	Path string
	Key  string
	Body string
}

type step func(w http.ResponseWriter, r *http.Request)

// provider is a scripted stand-in: request i gets steps[i], and requests past
// the script are accepted.
type provider struct {
	*httptest.Server
	mu    sync.Mutex
	steps []step
	reqs  []request
}

func newProvider(t *testing.T, steps ...step) *provider {
	t.Helper()
	p := &provider{steps: steps}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		i := len(p.reqs)
		p.reqs = append(p.reqs, request{Path: r.URL.Path, Key: r.Header.Get(providerapi.HeaderIdempotencyKey), Body: string(body)})
		p.mu.Unlock()
		if i < len(p.steps) {
			p.steps[i](w, r)
			return
		}
		accept(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *provider) requests() []request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]request(nil), p.reqs...)
}

func accept(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(providerapi.Accepted{ID: "prov-1", Status: "accepted"})
}

// respond answers with status, an error body and optional headers
// ("Name", "value", ...).
func respond(status int, headers ...string) step {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(providerapi.Error{Error: providerapi.ErrorDetail{Code: "scripted", Message: "scripted"}})
	}
}

// dropAfterRead closes the connection once the request was fully read: the
// accept-then-drop fault, from the worker's side.
func dropAfterRead(w http.ResponseWriter, _ *http.Request) {
	c, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		c.Close()
	}
}

// ---- harness ------------------------------------------------------------

var t0 = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

type env struct {
	t        *testing.T
	pool     *pgxpool.Pool
	prov     *provider
	lim      *fakeLimiter
	clock    *platform.FakeClock
	metrics  *platform.Metrics
	deps     Deps
	worker   *sendWorker
	campaign uuid.UUID
	nextUser int64
}

// newEnv wires a worker to a real database, the scripted provider, a fake
// limiter and a fake clock at t0. The HTTP client opens a connection per
// request: net/http replays an idempotent request when a reused connection
// dies, which would make the script and the request count disagree.
func newEnv(t *testing.T, steps ...step) *env {
	t.Helper()
	e := &env{
		t:       t,
		pool:    testenv.DB(t),
		prov:    newProvider(t, steps...),
		lim:     newFakeLimiter(),
		clock:   platform.NewFakeClock(t0),
		metrics: platform.NewMetrics(prometheus.NewRegistry()),
	}
	e.deps = Deps{
		Pool:        e.pool,
		HTTP:        &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}},
		ProviderURL: e.prov.URL,
		Content:     engine{},
		Clock:       e.clock,
		Log:         slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug})),
		Metrics:     e.metrics,
		Limiter:     e.lim,
		Rand:        func() float64 { return 0.5 },
	}
	e.worker = newSendWorker(e.deps, retryPolicy{})
	e.campaign = e.insertCampaign("Hi {{first_name}}", "Hello {{first_name}}", "Welcome to {{city}}")
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *env) insertCampaign(sms, subject, body string) uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	err := e.pool.QueryRow(context.Background(), `
		INSERT INTO campaigns (brief, status, approved_version, approved_at, sms_template, email_subject, email_body)
		VALUES ('test brief', 'sending', 1, now(), $1, $2, $3) RETURNING id`, sms, subject, body).Scan(&id)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// addMessage inserts a reachable user and a message for them on ch, in the
// given status, due before deadline. It returns the message ID.
func (e *env) addMessage(ch channel.Channel, status string, deadline time.Time) uuid.UUID {
	e.t.Helper()
	return e.addMessageIn(e.campaign, ch, status, deadline)
}

func (e *env) addMessageIn(campaign uuid.UUID, ch channel.Channel, status string, deadline time.Time) uuid.UUID {
	e.t.Helper()
	e.nextUser++
	n := e.nextUser
	phone, email := fmt.Sprintf("+90555%07d", n), fmt.Sprintf("user%d@example.test", n)
	e.exec(`INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		gdpr_optin, sms_optin, email_optin)
		VALUES ($1, 'Ada', 'Lovelace', $2, $3, 'Istanbul', 'TR', 'tr', 'female', true, true, true)`, n, email, phone)
	recipient := phone
	if ch == channel.Email {
		recipient = email
	}
	var id uuid.UUID
	err := e.pool.QueryRow(context.Background(), `
		INSERT INTO messages (campaign_id, user_id, channel, recipient, status, deadline_at, drop_reason, sent_at)
		VALUES ($1, $2, $3, $4, $5, $6,
		        CASE WHEN $5 = 'dropped' THEN 'consent_revoked' END,
		        CASE WHEN $5 = 'sent' THEN now() END)
		RETURNING id`, campaign, n, string(ch), recipient, status, deadline).Scan(&id)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) defaultDeadline() time.Time { return t0.Add(time.Hour) }

func (e *env) job(id uuid.UUID, attempt, maxAttempts int) *river.Job[jobs.SendMessage] {
	return &river.Job[jobs.SendMessage]{
		JobRow: &rivertype.JobRow{ID: 1, Kind: (jobs.SendMessage{}).Kind(), Attempt: attempt, MaxAttempts: maxAttempts},
		Args:   jobs.SendMessage{MessageID: id},
	}
}

// work runs one attempt of the worker directly.
func (e *env) work(id uuid.UUID, attempt, maxAttempts int) error {
	e.t.Helper()
	return e.worker.Work(context.Background(), e.job(id, attempt, maxAttempts))
}

type row struct {
	Status     string
	DropReason *string
	LastError  *string
	HTTPStatus *int
	Attempts   int
	SentAt     *time.Time
	ProviderID *string
}

func (e *env) message(id uuid.UUID) row {
	e.t.Helper()
	var r row
	err := e.pool.QueryRow(context.Background(), `
		SELECT status, drop_reason, last_error, last_http_status, attempts, sent_at, provider_message_id
		  FROM messages WHERE id = $1`, id).
		Scan(&r.Status, &r.DropReason, &r.LastError, &r.HTTPStatus, &r.Attempts, &r.SentAt, &r.ProviderID)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (r row) lastError() string {
	if r.LastError == nil {
		return ""
	}
	return *r.LastError
}

// result classifies what Work returned the way River reads it.
type result struct {
	Kind   string // "done", "snooze", "cancel", "retry"
	Snooze time.Duration
	Err    error
}

func classify(err error) result {
	var sn *rivertype.JobSnoozeError
	var ce *rivertype.JobCancelError
	switch {
	case err == nil:
		return result{Kind: "done"}
	case errors.As(err, &sn):
		return result{Kind: "snooze", Snooze: sn.Duration, Err: err}
	case errors.As(err, &ce):
		return result{Kind: "cancel", Err: err}
	default:
		return result{Kind: "retry", Err: err}
	}
}

func httpDate(d time.Duration) string { return t0.Add(d).UTC().Format(http.TimeFormat) }

// ---- every outcome path -------------------------------------------------

// Each provider answer leads to one place (architecture §6.3): the message
// status, what River is told, whether the channel is paused, and whether the
// ambiguity is recorded.
func TestOutcomePaths(t *testing.T) {
	tests := []struct {
		name       string
		step       step
		wantKind   string
		wantSnooze time.Duration
		wantStatus string
		wantHTTP   int
		wantPause  time.Duration // 0: no pause expected
		wantAmbig  bool
		wantRetry  string // retries_total reason, if any
	}{
		{"500 is retried with our backoff", respond(500), "retry", 0, "retrying", 500, 0, false, platform.RetryReasonServerError},
		{"502", respond(502), "retry", 0, "retrying", 502, 0, false, platform.RetryReasonServerError},
		{"503 without Retry-After is a plain retry", respond(503), "retry", 0, "retrying", 503, 0, false, platform.RetryReasonServerError},
		{"429 with seconds pauses the channel and snoozes", respond(429, "Retry-After", "7"), "snooze", 7 * time.Second, "retrying", 429, 7 * time.Second, false, platform.RetryReasonThrottled},
		{"429 with an HTTP date", respond(429, "Retry-After", httpDate(30*time.Second)), "snooze", 30 * time.Second, "retrying", 429, 30 * time.Second, false, platform.RetryReasonThrottled},
		{"503 with Retry-After snoozes", respond(503, "Retry-After", "4"), "snooze", 4 * time.Second, "retrying", 503, 4 * time.Second, false, platform.RetryReasonThrottled},
		{"429 with a past date means now: a short snooze, no pause", respond(429, "Retry-After", httpDate(-time.Hour)), "snooze", minSnooze, "retrying", 429, 0, false, platform.RetryReasonThrottled},
		{"429 with a negative value means now", respond(429, "Retry-After", "-10"), "snooze", minSnooze, "retrying", 429, 0, false, platform.RetryReasonThrottled},
		{"429 with a huge value is capped at 5 minutes", respond(429, "Retry-After", "999999"), "snooze", 5 * time.Minute, "retrying", 429, 5 * time.Minute, false, platform.RetryReasonThrottled},
		{"429 with garbage is a plain retry", respond(429, "Retry-After", "soon"), "retry", 0, "retrying", 429, 0, false, platform.RetryReasonThrottled},
		{"400 is permanent", respond(400), "cancel", 0, "failed", 400, 0, false, ""},
		{"404 is permanent", respond(404), "cancel", 0, "failed", 404, 0, false, ""},
		{"422 key reuse is permanent", respond(422), "cancel", 0, "failed", 422, 0, false, ""},
		{"a drop after the request was written is ambiguous", dropAfterRead, "retry", 0, "retrying", 0, 0, true, platform.RetryReasonAmbiguous},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, tt.step)
			id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())

			res := classify(e.work(id, 1, 5))
			if res.Kind != tt.wantKind || res.Snooze != tt.wantSnooze {
				t.Fatalf("River was told %q (snooze %v, err %v), want %q (snooze %v)", res.Kind, res.Snooze, res.Err, tt.wantKind, tt.wantSnooze)
			}
			m := e.message(id)
			if m.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q (last_error %q)", m.Status, tt.wantStatus, m.lastError())
			}
			if tt.wantHTTP == 0 && m.HTTPStatus != nil {
				t.Errorf("last_http_status = %d, want NULL (no response arrived)", *m.HTTPStatus)
			}
			if tt.wantHTTP != 0 && (m.HTTPStatus == nil || *m.HTTPStatus != tt.wantHTTP) {
				t.Errorf("last_http_status = %v, want %d", m.HTTPStatus, tt.wantHTTP)
			}
			if m.lastError() == "" {
				t.Error("last_error is empty, want the reason")
			}
			if got := strings.Contains(m.lastError(), AmbiguousNote); got != tt.wantAmbig {
				t.Errorf("last_error %q: mentions ambiguity = %v, want %v", m.lastError(), got, tt.wantAmbig)
			}
			if m.SentAt != nil || m.ProviderID != nil {
				t.Errorf("a message that was not accepted has sent_at %v provider id %v", m.SentAt, m.ProviderID)
			}

			pauses := e.lim.pauseCalls()
			switch {
			case tt.wantPause == 0 && len(pauses) != 0:
				t.Errorf("unexpected pause: %+v", pauses)
			case tt.wantPause != 0 && (len(pauses) != 1 || pauses[0].Channel != channel.SMS || !pauses[0].Until.Equal(t0.Add(tt.wantPause))):
				t.Errorf("pauses = %+v, want one on sms until %v", pauses, t0.Add(tt.wantPause))
			}

			reqs := e.prov.requests()
			if len(reqs) != 1 || reqs[0].Key != id.String() || reqs[0].Path != providerapi.PathSMS {
				t.Errorf("provider saw %+v, want one SMS request keyed %s", reqs, id)
			}
			if tt.wantRetry != "" {
				if got := testutil.ToFloat64(e.metrics.Retries.WithLabelValues(tt.wantRetry)); got != 1 {
					t.Errorf("retries_total{reason=%q} = %v, want 1", tt.wantRetry, got)
				}
			}
			if tt.wantKind == "cancel" {
				if got := testutil.ToFloat64(e.metrics.Messages.WithLabelValues("sms", "failed")); got != 1 {
					t.Errorf("messages_total{failed} = %v, want 1", got)
				}
			}
		})
	}
}

// A connection that never opened is a plain retry: the provider cannot have
// the message, so it is not marked ambiguous.
func TestConnectionRefusedIsRetryableButNotAmbiguous(t *testing.T) {
	e := newEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.deps.ProviderURL = "http://" + ln.Addr().String()
	ln.Close()
	e.worker = newSendWorker(e.deps, retryPolicy{})
	id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())

	res := classify(e.work(id, 1, 5))
	if res.Kind != "retry" {
		t.Fatalf("River was told %q (%v), want a retry", res.Kind, res.Err)
	}
	m := e.message(id)
	if m.Status != "retrying" || m.lastError() == "" || strings.Contains(m.lastError(), AmbiguousNote) {
		t.Errorf("status %q last_error %q: want retrying, not ambiguous", m.Status, m.lastError())
	}
	if got := testutil.ToFloat64(e.metrics.ProviderResponses.WithLabelValues(platform.ProviderCodeConnection)); got != 1 {
		t.Errorf("provider_responses_total{connection_error} = %v, want 1", got)
	}
	if got := testutil.ToFloat64(e.metrics.Retries.WithLabelValues(platform.RetryReasonConnection)); got != 1 {
		t.Errorf("retries_total{connection} = %v, want 1", got)
	}
}

// A timeout after the request was written is ambiguous too.
func TestTimeoutAfterWriteIsAmbiguous(t *testing.T) {
	release := make(chan struct{})
	slow := func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	e := newEnv(t, slow)
	t.Cleanup(func() { close(release) })
	e.deps.HTTP = &http.Client{Timeout: 200 * time.Millisecond, Transport: &http.Transport{DisableKeepAlives: true}}
	e.worker = newSendWorker(e.deps, retryPolicy{})
	id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())

	if res := classify(e.work(id, 1, 5)); res.Kind != "retry" {
		t.Fatalf("River was told %q (%v), want a retry", res.Kind, res.Err)
	}
	m := e.message(id)
	if m.Status != "retrying" || !strings.Contains(m.lastError(), AmbiguousNote) {
		t.Errorf("status %q last_error %q: want retrying with the ambiguity noted", m.Status, m.lastError())
	}
	if got := testutil.ToFloat64(e.metrics.ProviderResponses.WithLabelValues(platform.ProviderCodeTimeout)); got != 1 {
		t.Errorf("provider_responses_total{timeout} = %v, want 1", got)
	}
}

// The same message ID is the idempotency key on every attempt, whatever went
// wrong before, and the last attempt ends failed.
func TestSameKeyOnEveryAttemptAndLastAttemptFails(t *testing.T) {
	e := newEnv(t, respond(500), dropAfterRead, respond(503))
	id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())

	for attempt := 1; attempt <= 3; attempt++ {
		res := classify(e.work(id, attempt, 3))
		want := "retry"
		if attempt == 3 {
			want = "cancel"
		}
		if res.Kind != want {
			t.Fatalf("attempt %d: River was told %q (%v), want %q", attempt, res.Kind, res.Err, want)
		}
		if m := e.message(id); m.Attempts != attempt {
			t.Errorf("after attempt %d: attempts = %d", attempt, m.Attempts)
		}
	}
	reqs := e.prov.requests()
	if len(reqs) != 3 {
		t.Fatalf("provider saw %d requests, want 3", len(reqs))
	}
	for i, r := range reqs {
		if r.Key != id.String() {
			t.Errorf("request %d key = %q, want the message ID %s", i, r.Key, id)
		}
	}
	m := e.message(id)
	if m.Status != "failed" || !strings.Contains(m.lastError(), "attempts used up") {
		t.Errorf("status %q last_error %q, want failed with attempts used up", m.Status, m.lastError())
	}
	// The last error was a 503, not ambiguous: no claim that the provider
	// may have the message.
	if strings.Contains(m.lastError(), AmbiguousNote) {
		t.Errorf("last_error %q claims ambiguity after a plain 503", m.lastError())
	}
}

// Attempts used up after an ambiguous error: failed, and the note says the
// provider may have accepted the message (D6). Never resent under a new key.
func TestLastAttemptAmbiguousEndsFailedWithNote(t *testing.T) {
	e := newEnv(t, respond(500), dropAfterRead)
	id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())

	if res := classify(e.work(id, 1, 2)); res.Kind != "retry" {
		t.Fatalf("attempt 1: %q (%v)", res.Kind, res.Err)
	}
	res := classify(e.work(id, 2, 2))
	if res.Kind != "cancel" {
		t.Fatalf("last attempt: River was told %q (%v), want a cancel", res.Kind, res.Err)
	}
	m := e.message(id)
	if m.Status != "failed" || !strings.Contains(m.lastError(), AmbiguousNote) || !strings.Contains(m.lastError(), "attempts used up") {
		t.Errorf("status %q last_error %q, want failed, attempts used up, ambiguity noted", m.Status, m.lastError())
	}
	if m.SentAt != nil {
		t.Error("a failed message has sent_at")
	}
	for _, r := range e.prov.requests() {
		if r.Key != id.String() {
			t.Errorf("a request used key %q, want %s", r.Key, id)
		}
	}
}

// ---- snooze, pause, deadline --------------------------------------------

// A 429 on the very last attempt still snoozes: a snooze uses no attempt, so
// the message is not failed for being throttled.
func TestSnoozeUsesNoAttemptEvenOnTheLast(t *testing.T) {
	e := newEnv(t, respond(429, "Retry-After", "3"))
	id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())

	res := classify(e.work(id, 5, 5))
	if res.Kind != "snooze" || res.Snooze != 3*time.Second {
		t.Fatalf("River was told %q %v (%v), want a 3 s snooze", res.Kind, res.Snooze, res.Err)
	}
	if m := e.message(id); m.Status != "retrying" {
		t.Errorf("status = %q, want retrying", m.Status)
	}
}

// A snooze that would end at or after the deadline fails the message now
// instead of waiting for a send that can no longer happen.
func TestSnoozeStopsAtTheDeadline(t *testing.T) {
	e := newEnv(t, respond(429, "Retry-After", "10"))
	id := e.addMessage(channel.SMS, "queued", t0.Add(5*time.Second))

	res := classify(e.work(id, 1, 5))
	if res.Kind != "cancel" {
		t.Fatalf("River was told %q (%v), want a cancel", res.Kind, res.Err)
	}
	m := e.message(id)
	if m.Status != "failed" || !strings.Contains(m.lastError(), "deadline") || !strings.Contains(m.lastError(), "429") {
		t.Errorf("status %q last_error %q, want failed at the deadline naming the 429", m.Status, m.lastError())
	}
	// The pause is still set: other messages must not hammer the provider.
	if p := e.lim.pauseCalls(); len(p) != 1 {
		t.Errorf("pauses = %+v, want the Retry-After pause to be set", p)
	}
}

// A job that wakes up after its deadline fails without touching the provider.
func TestPastDeadlineFailsWithoutSending(t *testing.T) {
	e := newEnv(t)
	id := e.addMessage(channel.SMS, "queued", t0.Add(time.Minute))
	e.clock.Advance(time.Minute) // now == deadline

	res := classify(e.work(id, 1, 5))
	if res.Kind != "cancel" {
		t.Fatalf("River was told %q (%v), want a cancel", res.Kind, res.Err)
	}
	if m := e.message(id); m.Status != "failed" || !strings.Contains(m.lastError(), "deadline") {
		t.Errorf("status %q last_error %q", m.Status, m.lastError())
	}
	if n := len(e.prov.requests()); n != 0 {
		t.Errorf("provider saw %d requests after the deadline, want 0", n)
	}
	if n := e.lim.waitCount(channel.SMS); n != 0 {
		t.Errorf("took %d tokens for a message past its deadline", n)
	}
}

// The deadline note keeps the ambiguity of the earlier attempt.
func TestDeadlineAfterAmbiguousAttemptKeepsTheNote(t *testing.T) {
	e := newEnv(t, dropAfterRead)
	id := e.addMessage(channel.SMS, "queued", t0.Add(time.Hour))
	if res := classify(e.work(id, 1, 5)); res.Kind != "retry" {
		t.Fatalf("attempt 1: %q (%v)", res.Kind, res.Err)
	}
	e.clock.Advance(2 * time.Hour)
	if res := classify(e.work(id, 2, 5)); res.Kind != "cancel" {
		t.Fatalf("after the deadline: %q (%v)", res.Kind, res.Err)
	}
	m := e.message(id)
	if m.Status != "failed" || !strings.Contains(m.lastError(), "deadline") || !strings.Contains(m.lastError(), AmbiguousNote) {
		t.Errorf("status %q last_error %q, want the deadline and the ambiguity", m.Status, m.lastError())
	}
	if n := len(e.prov.requests()); n != 1 {
		t.Errorf("provider saw %d requests, want only the first", n)
	}
}

// While the channel is paused a job sends nothing and takes no token: it
// snoozes until the pause ends. After the pause it sends.
func TestPausedChannelSnoozesThenSends(t *testing.T) {
	e := newEnv(t, respond(500), respond(500)) // the email, then the sms after the pause
	id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())
	e.lim.setPause(channel.SMS, t0.Add(20*time.Second))

	res := classify(e.work(id, 1, 5))
	if res.Kind != "snooze" || res.Snooze != 20*time.Second {
		t.Fatalf("River was told %q %v (%v), want a 20 s snooze", res.Kind, res.Snooze, res.Err)
	}
	if m := e.message(id); m.Status != "retrying" || m.Attempts != 0 {
		t.Errorf("status %q attempts %d, want retrying with no attempt recorded", m.Status, m.Attempts)
	}
	if n := len(e.prov.requests()); n != 0 {
		t.Fatalf("provider saw %d requests during the pause, want 0", n)
	}
	if n := e.lim.waitCount(channel.SMS); n != 0 {
		t.Errorf("took %d tokens during the pause, want 0", n)
	}

	// Another channel is not paused.
	other := e.addMessage(channel.Email, "queued", e.defaultDeadline())
	if res := classify(e.work(other, 1, 5)); res.Kind != "retry" {
		t.Errorf("email while sms is paused: River was told %q (%v), want it to be sent (the script answers 500)", res.Kind, res.Err)
	}

	e.clock.Advance(20 * time.Second)
	if res := classify(e.work(id, 1, 5)); res.Kind != "retry" {
		t.Fatalf("after the pause: River was told %q (%v), want the send to happen (the script answers 500)", res.Kind, res.Err)
	}
	if n := e.lim.waitCount(channel.SMS); n != 1 {
		t.Errorf("tokens taken after the pause = %d, want 1", n)
	}
}

// A pause set by another worker while this one waited for its token is
// honoured before the request goes out.
func TestPauseSetWhileWaitingForATokenIsHonoured(t *testing.T) {
	e := newEnv(t)
	id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())
	e.lim.onWait = func() { e.lim.setPause(channel.SMS, t0.Add(9*time.Second)) }

	res := classify(e.work(id, 1, 5))
	if res.Kind != "snooze" || res.Snooze != 9*time.Second {
		t.Fatalf("River was told %q %v (%v), want a 9 s snooze", res.Kind, res.Snooze, res.Err)
	}
	if n := len(e.prov.requests()); n != 0 {
		t.Errorf("provider saw %d requests, want 0", n)
	}
	if m := e.message(id); m.Status != "retrying" {
		t.Errorf("status = %q, want retrying", m.Status)
	}
}

// A pause longer than the time left before the deadline ends the message.
func TestPauseBeyondTheDeadlineFails(t *testing.T) {
	e := newEnv(t)
	id := e.addMessage(channel.SMS, "queued", t0.Add(30*time.Second))
	e.lim.setPause(channel.SMS, t0.Add(60*time.Second))

	if res := classify(e.work(id, 1, 5)); res.Kind != "cancel" {
		t.Fatalf("River was told %q (%v), want a cancel", res.Kind, res.Err)
	}
	if m := e.message(id); m.Status != "failed" || !strings.Contains(m.lastError(), "deadline") {
		t.Errorf("status %q last_error %q", m.Status, m.lastError())
	}
	if n := len(e.prov.requests()); n != 0 {
		t.Errorf("provider saw %d requests, want 0", n)
	}
}

// Fail closed: when the limiter cannot be reached nothing is sent, and the
// message loses no attempt (it snoozes).
func TestLimiterUnavailableFailsClosed(t *testing.T) {
	for name, set := range map[string]func(*fakeLimiter){
		"token":       func(l *fakeLimiter) { l.waitErr = fmt.Errorf("%w: boom", ratelimit.ErrUnavailable) },
		"pause check": func(l *fakeLimiter) { l.pausedErr = fmt.Errorf("%w: boom", ratelimit.ErrUnavailable) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			set(e.lim)
			id := e.addMessage(channel.SMS, "queued", e.defaultDeadline())

			res := classify(e.work(id, 1, 5))
			if res.Kind != "snooze" || res.Snooze != limiterRetryDelay {
				t.Fatalf("River was told %q %v (%v), want a %v snooze", res.Kind, res.Snooze, res.Err, limiterRetryDelay)
			}
			if n := len(e.prov.requests()); n != 0 {
				t.Errorf("provider saw %d requests with the limiter down, want 0", n)
			}
			if m := e.message(id); m.Status == "sent" || m.Status == "failed" {
				t.Errorf("status = %q, want it to stay open", m.Status)
			}
		})
	}
}

// ---- final messages, drops, render --------------------------------------

// A rerun of a message that is already final sends nothing and changes
// nothing.
func TestRerunOfAFinalMessageSendsNothing(t *testing.T) {
	for _, status := range []string{"sent", "failed", "dropped"} {
		t.Run(status, func(t *testing.T) {
			e := newEnv(t)
			id := e.addMessage(channel.SMS, status, e.defaultDeadline())
			before := e.message(id)

			if res := classify(e.work(id, 1, 5)); res.Kind != "done" {
				t.Fatalf("River was told %q (%v), want the job to complete", res.Kind, res.Err)
			}
			if n := len(e.prov.requests()); n != 0 {
				t.Errorf("provider saw %d requests for a %s message", n, status)
			}
			if n := e.lim.waitCount(channel.SMS); n != 0 {
				t.Errorf("took %d tokens for a %s message", n, status)
			}
			after := e.message(id)
			if after.Status != before.Status || after.Attempts != before.Attempts {
				t.Errorf("a %s message changed: %+v -> %+v", status, before, after)
			}
		})
	}
}

// A job whose message does not exist is cancelled, not retried.
func TestMissingMessageCancelsTheJob(t *testing.T) {
	e := newEnv(t)
	if res := classify(e.work(uuid.New(), 1, 5)); res.Kind != "cancel" {
		t.Errorf("River was told %q (%v), want a cancel", res.Kind, res.Err)
	}
}

// A copy that cannot be sent as rendered ends failed and never reaches the
// provider. This was the Gate 1 gap: it used to leave the message sending.
func TestUnrenderableCopyFailsTheMessage(t *testing.T) {
	long := strings.Repeat("ş", content.MaxSMS+1) // code points, not bytes
	tests := []struct {
		name string
		ch   channel.Channel
		sms  string
		subj string
		want string
	}{
		{"SMS over 160 code points", channel.SMS, long, "s", "161 characters"},
		{"empty SMS", channel.SMS, "  ", "s", "empty"},
		{"subject over 80 code points", channel.Email, "x", strings.Repeat("ş", content.MaxSubject+1), "81 characters"},
		{"empty subject", channel.Email, "x", " ", "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			campaign := e.insertCampaign(tt.sms, tt.subj, "body")
			id := e.addMessageIn(campaign, tt.ch, "queued", e.defaultDeadline())

			if res := classify(e.work(id, 1, 5)); res.Kind != "cancel" {
				t.Fatalf("River was told %q (%v), want a cancel", res.Kind, res.Err)
			}
			m := e.message(id)
			if m.Status != "failed" || !strings.Contains(m.lastError(), tt.want) {
				t.Errorf("status %q last_error %q, want failed mentioning %q", m.Status, m.lastError(), tt.want)
			}
			if n := len(e.prov.requests()); n != 0 {
				t.Errorf("provider saw %d requests, want 0", n)
			}
		})
	}
}

// An SMS of exactly 160 code points is sent (the boundary is inclusive).
func TestSMSAtTheLimitIsSent(t *testing.T) {
	e := newEnv(t, respond(500))
	campaign := e.insertCampaign(strings.Repeat("ş", content.MaxSMS), "s", "b")
	id := e.addMessageIn(campaign, channel.SMS, "queued", e.defaultDeadline())
	if res := classify(e.work(id, 1, 5)); res.Kind != "retry" {
		t.Fatalf("River was told %q (%v); the request should have gone out (the script answers 500)", res.Kind, res.Err)
	}
	if n := len(e.prov.requests()); n != 1 {
		t.Errorf("provider saw %d requests, want 1", n)
	}
}

// The request carries the rendered text for this recipient.
func TestRequestIsRenderedForTheRecipient(t *testing.T) {
	e := newEnv(t, respond(500), respond(500))
	sms := e.addMessage(channel.SMS, "queued", e.defaultDeadline())
	mail := e.addMessage(channel.Email, "queued", e.defaultDeadline())
	e.work(sms, 1, 5)
	e.work(mail, 1, 5)

	reqs := e.prov.requests()
	if len(reqs) != 2 {
		t.Fatalf("provider saw %d requests, want 2", len(reqs))
	}
	var s providerapi.SMSRequest
	if err := json.Unmarshal([]byte(reqs[0].Body), &s); err != nil {
		t.Fatal(err)
	}
	if s.Body != "Hi Ada" || s.CampaignID != e.campaign.String() || !strings.HasPrefix(s.To, "+90555") {
		t.Errorf("sms request = %+v", s)
	}
	var m providerapi.EmailRequest
	if err := json.Unmarshal([]byte(reqs[1].Body), &m); err != nil {
		t.Fatal(err)
	}
	if m.Subject != "Hello Ada" || m.Body != "<h1>Hello Ada</h1><p>Welcome to Istanbul</p>" || !strings.HasSuffix(m.To, "@example.test") {
		t.Errorf("email request = %+v", m)
	}
}

// ---- campaign completion ------------------------------------------------

// Messages that fail end up final, so their campaign completes (the Gate 1
// carried item: before, a failed send stayed sending forever).
func TestCampaignCompletesWhenEveryMessageIsFinalIncludingFailures(t *testing.T) {
	e := newEnv(t, respond(400), respond(400))
	a := e.addMessage(channel.SMS, "queued", e.defaultDeadline())
	b := e.addMessage(channel.Email, "queued", e.defaultDeadline())
	ctx := context.Background()

	n, err := FinaliseCampaigns(ctx, e.pool, t0)
	if err != nil || n != 0 {
		t.Fatalf("with queued messages: completed %d, err %v; want 0", n, err)
	}
	e.work(a, 1, 5)
	if n, err := FinaliseCampaigns(ctx, e.pool, t0); err != nil || n != 0 {
		t.Fatalf("with one message still queued: completed %d, err %v; want 0", n, err)
	}
	e.work(b, 1, 5)
	for _, id := range []uuid.UUID{a, b} {
		if m := e.message(id); m.Status != "failed" {
			t.Fatalf("message %s status %q, want failed", id, m.Status)
		}
	}
	if n, err := FinaliseCampaigns(ctx, e.pool, t0.Add(time.Second)); err != nil || n != 1 {
		t.Fatalf("after every message failed: completed %d, err %v; want 1", n, err)
	}
	var status string
	if err := e.pool.QueryRow(ctx, `SELECT status FROM campaigns WHERE id = $1`, e.campaign).Scan(&status); err != nil || status != "completed" {
		t.Errorf("campaign status %q (err %v), want completed", status, err)
	}
}

// A message whose River job was discarded without Work running (a worker
// killed on its last attempt) is failed by the sweep, so its campaign can
// complete. Live jobs and final messages are left alone.
func TestAbandonedMessagesAreFailedBySweep(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	client, err := river.NewClient(riverpgxv5.New(e.pool), &river.Config{}) // insert-only
	if err != nil {
		t.Fatal(err)
	}
	insertJob := func(id uuid.UUID, state string) {
		t.Helper()
		row, err := client.Insert(ctx, jobs.SendMessage{MessageID: id}, &river.InsertOpts{Queue: string(channel.SMS)})
		if err != nil {
			t.Fatal(err)
		}
		if state != "available" {
			e.exec(`UPDATE river_job SET state = $2::river_job_state, finalized_at = now() WHERE id = $1`, row.Job.ID, state)
		}
	}
	discarded := e.addMessage(channel.SMS, "sending", e.defaultDeadline())
	cancelled := e.addMessage(channel.SMS, "retrying", e.defaultDeadline())
	live := e.addMessage(channel.SMS, "retrying", e.defaultDeadline())
	sent := e.addMessage(channel.SMS, "sent", e.defaultDeadline())
	insertJob(discarded, "discarded")
	insertJob(cancelled, "cancelled")
	insertJob(live, "available")
	insertJob(sent, "discarded")
	// A retried job: an old discarded one and a live one. The live one wins.
	insertJob(live, "discarded")

	failed, err := FailAbandonedMessages(ctx, e.pool, t0)
	if err != nil {
		t.Fatal(err)
	}
	if failed[channel.SMS] != 2 {
		t.Errorf("failed = %v, want 2 on sms", failed)
	}
	for _, id := range []uuid.UUID{discarded, cancelled} {
		if m := e.message(id); m.Status != "failed" || !strings.Contains(m.lastError(), AmbiguousNote) {
			t.Errorf("message %s: status %q last_error %q, want failed with the note", id, m.Status, m.lastError())
		}
	}
	if m := e.message(live); m.Status != "retrying" {
		t.Errorf("a message with a live job: status %q, want retrying", m.Status)
	}
	if m := e.message(sent); m.Status != "sent" {
		t.Errorf("a sent message: status %q, want sent", m.Status)
	}
	// Idempotent.
	if again, err := FailAbandonedMessages(ctx, e.pool, t0); err != nil || len(again) != 0 {
		t.Errorf("second run: %v, %v; want nothing", again, err)
	}
}

// ---- with a real River client -------------------------------------------

type clientEnv struct {
	*env
	client *river.Client[pgx.Tx]
	events <-chan *river.Event
}

// startClient runs a real River client over e's worker dependencies.
func startClient(t *testing.T, e *env, cfg platform.DeliveryConfig) *clientEnv {
	t.Helper()
	cfg.Concurrency, cfg.JobTimeout, cfg.RescueAfter, cfg.FinaliseInterval = 2, 10*time.Second, time.Minute, time.Hour
	rcfg, err := NewClientConfig(cfg, e.deps)
	if err != nil {
		t.Fatal(err)
	}
	rcfg.TestOnly = true
	client, err := river.NewClient(riverpgxv5.New(e.pool), rcfg)
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := client.Subscribe(river.EventKindJobCompleted, river.EventKindJobCancelled, river.EventKindJobFailed, river.EventKindJobSnoozed)
	t.Cleanup(cancel)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(stop)
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		if err := client.Stop(sctx); err != nil {
			t.Logf("stop river: %v", err)
		}
	})
	return &clientEnv{env: e, client: client, events: events}
}

func (c *clientEnv) enqueue(id uuid.UUID, ch channel.Channel) {
	c.t.Helper()
	if _, err := c.client.Insert(context.Background(), jobs.SendMessage{MessageID: id}, &river.InsertOpts{Queue: string(ch)}); err != nil {
		c.t.Fatal(err)
	}
}

// waitFor returns the first send-job event of the given kind. Other events
// (the retries in between) are collected in seen.
func (c *clientEnv) waitFor(kind river.EventKind) (*river.Event, []river.EventKind) {
	c.t.Helper()
	var seen []river.EventKind
	timeout := time.After(30 * time.Second)
	for {
		select {
		case ev := <-c.events:
			if ev.Job.Kind != (jobs.SendMessage{}).Kind() {
				continue
			}
			if ev.Kind == kind {
				return ev, seen
			}
			seen = append(seen, ev.Kind)
		case <-timeout:
			c.t.Fatalf("timed out waiting for %s (saw %v)", kind, seen)
			return nil, seen
		}
	}
}

// Consent revoked after the job was enqueued: the message is dropped, the job
// completes, and the provider receives nothing (D7).
func TestRevokedConsentIsDroppedAndNothingIsSent(t *testing.T) {
	tests := []struct {
		name       string
		ch         channel.Channel
		revoke     string
		wantReason string
	}{
		{"sms opt-in revoked", channel.SMS, `sms_optin = false`, DropConsentRevoked},
		{"email opt-in revoked", channel.Email, `email_optin = false`, DropConsentRevoked},
		{"gdpr opt-in revoked blocks every channel", channel.SMS, `gdpr_optin = false`, DropConsentRevoked},
		{"the address is gone", channel.SMS, `phone_number = NULL`, DropAddressInvalid},
		{"the address is malformed", channel.Email, `email = 'not-an-address'`, DropAddressInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			c := startClient(t, e, platform.DeliveryConfig{MaxAttempts: 3})
			id := e.addMessage(tt.ch, "queued", e.defaultDeadline())
			e.exec(`UPDATE users SET `+tt.revoke+` WHERE id = $1`, e.nextUser)

			c.enqueue(id, tt.ch)
			c.waitFor(river.EventKindJobCompleted)

			m := e.message(id)
			if m.Status != "dropped" || m.DropReason == nil || *m.DropReason != tt.wantReason {
				t.Errorf("status %q drop_reason %v, want dropped (%s)", m.Status, m.DropReason, tt.wantReason)
			}
			if n := len(e.prov.requests()); n != 0 {
				t.Errorf("provider received %d requests for a dropped message, want 0", n)
			}
			if got := testutil.ToFloat64(e.metrics.Messages.WithLabelValues(string(tt.ch), "dropped")); got != 1 {
				t.Errorf("messages_total{dropped} = %v, want 1", got)
			}
		})
	}
}

// The other channel of a user who only revoked one is still sent.
func TestRevokingOneChannelDoesNotDropTheOther(t *testing.T) {
	e := newEnv(t)
	c := startClient(t, e, platform.DeliveryConfig{MaxAttempts: 3})
	campaign := e.campaign
	e.nextUser = 0
	sms := e.addMessageIn(campaign, channel.SMS, "queued", e.defaultDeadline())
	// Same user, second channel: add the email message by hand.
	var mail uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `
		INSERT INTO messages (campaign_id, user_id, channel, recipient, status, deadline_at)
		SELECT $1::uuid, id, 'email', email, 'queued', $2::timestamptz FROM users WHERE id = $3 RETURNING id`,
		campaign, e.defaultDeadline(), e.nextUser).Scan(&mail); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE users SET sms_optin = false WHERE id = $1`, e.nextUser)

	c.enqueue(sms, channel.SMS)
	c.enqueue(mail, channel.Email)
	for i := 0; i < 2; i++ {
		c.waitFor(river.EventKindJobCompleted)
	}
	if m := e.message(sms); m.Status != "dropped" {
		t.Errorf("sms status %q, want dropped", m.Status)
	}
	if m := e.message(mail); m.Status != "sent" {
		t.Errorf("email status %q, want sent", m.Status)
	}
	reqs := e.prov.requests()
	if len(reqs) != 1 || reqs[0].Path != providerapi.PathEmail {
		t.Errorf("provider saw %+v, want only the email", reqs)
	}
}

// End to end through River: a 5xx, then a drop after the write, then success.
// Every request carries the message ID as key, the retries run at our
// backoff (a millisecond here), and the message ends sent with the attempts
// River counted.
func TestRetriesThroughRiverReuseTheKeyAndEndSent(t *testing.T) {
	e := newEnv(t, respond(500), dropAfterRead)
	e.clock = nil
	e.deps.Clock = platform.RealClock() // River schedules retries on the wall clock
	e.worker = newSendWorker(e.deps, retryPolicy{})
	c := startClient(t, e, platform.DeliveryConfig{
		MaxAttempts: 5, BackoffBase: time.Millisecond, BackoffCap: 4 * time.Millisecond, RetryAfterCap: time.Minute,
	})
	deadline := time.Now().Add(time.Hour)
	id := e.addMessage(channel.SMS, "queued", deadline)

	c.enqueue(id, channel.SMS)
	c.waitFor(river.EventKindJobCompleted)

	m := e.message(id)
	if m.Status != "sent" || m.Attempts != 3 || m.SentAt == nil || m.ProviderID == nil || *m.ProviderID != "prov-1" {
		t.Errorf("message = %+v, want sent on attempt 3 with the provider ID", m)
	}
	if m.HTTPStatus == nil || *m.HTTPStatus != http.StatusAccepted {
		t.Errorf("last_http_status = %v, want 202", m.HTTPStatus)
	}
	reqs := e.prov.requests()
	if len(reqs) != 3 {
		t.Fatalf("provider saw %d requests, want 3", len(reqs))
	}
	for i, r := range reqs {
		if r.Key != id.String() {
			t.Errorf("request %d key %q, want %s", i, r.Key, id)
		}
	}
}

// End to end through River: a 429 snoozes the job (an event of its own, no
// failure) and it succeeds after the pause. Retry-After 0 means "now", so the
// test needs no waiting beyond the minimum snooze.
func TestThrottleSnoozesThroughRiverAndEndsSent(t *testing.T) {
	e := newEnv(t, respond(429, "Retry-After", "0"))
	e.deps.Clock = platform.RealClock()
	e.worker = newSendWorker(e.deps, retryPolicy{})
	c := startClient(t, e, platform.DeliveryConfig{MaxAttempts: 2})
	id := e.addMessage(channel.SMS, "queued", time.Now().Add(time.Hour))

	c.enqueue(id, channel.SMS)
	_, seen := c.waitFor(river.EventKindJobCompleted)

	if m := e.message(id); m.Status != "sent" {
		t.Errorf("status = %q, want sent", m.Status)
	}
	snoozed := 0
	for _, k := range seen {
		switch k {
		case river.EventKindJobSnoozed:
			snoozed++
		case river.EventKindJobFailed, river.EventKindJobCancelled:
			t.Errorf("unexpected %s event: a throttle is not a failure", k)
		}
	}
	if snoozed != 1 {
		t.Errorf("snooze events = %d, want 1 (events %v)", snoozed, seen)
	}
	// Only 2 attempts are allowed, and the snooze did not use one.
	if m := e.message(id); m.Attempts != 1 {
		t.Errorf("attempts = %d, want 1: a snooze uses no attempt", m.Attempts)
	}
	if reqs := e.prov.requests(); len(reqs) != 2 || reqs[0].Key != reqs[1].Key {
		t.Errorf("provider saw %+v, want two requests with one key", reqs)
	}
}

// A permanent rejection through River cancels the job and the message ends
// failed; a duplicate job for it afterwards sends nothing.
func TestPermanentFailureThroughRiver(t *testing.T) {
	e := newEnv(t, respond(400))
	c := startClient(t, e, platform.DeliveryConfig{MaxAttempts: 5})
	id := e.addMessage(channel.Email, "queued", e.defaultDeadline())

	c.enqueue(id, channel.Email)
	c.waitFor(river.EventKindJobCancelled)
	if m := e.message(id); m.Status != "failed" || m.HTTPStatus == nil || *m.HTTPStatus != 400 {
		t.Fatalf("message = %+v, want failed on a 400", m)
	}

	c.enqueue(id, channel.Email) // a rerun
	c.waitFor(river.EventKindJobCompleted)
	if n := len(e.prov.requests()); n != 1 {
		t.Errorf("provider saw %d requests, want 1: the rerun must send nothing", n)
	}
}

// Ten jobs for ten messages, run by two concurrent workers over one River
// queue: each message is sent exactly once under its own key.
func TestEveryMessageIsSentOnceByConcurrentWorkers(t *testing.T) {
	e := newEnv(t)
	c := startClient(t, e, platform.DeliveryConfig{MaxAttempts: 3})
	const n = 10
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = e.addMessage(channel.SMS, "queued", e.defaultDeadline())
		c.enqueue(ids[i], channel.SMS)
	}
	var done atomic.Int32
	for done.Load() < n {
		c.waitFor(river.EventKindJobCompleted)
		done.Add(1)
	}
	keys := map[string]int{}
	for _, r := range e.prov.requests() {
		keys[r.Key]++
	}
	if len(keys) != n {
		t.Errorf("provider saw %d distinct keys, want %d", len(keys), n)
	}
	for _, id := range ids {
		if keys[id.String()] != 1 {
			t.Errorf("message %s sent %d times, want 1", id, keys[id.String()])
		}
		if m := e.message(id); m.Status != "sent" {
			t.Errorf("message %s status %q", id, m.Status)
		}
	}
}

// NextRetry schedules at the injected clock plus the jittered backoff, so a
// test can predict it exactly.
func TestNextRetryUsesTheInjectedClockAndRandomSource(t *testing.T) {
	e := newEnv(t)
	job := e.job(uuid.New(), 3, 5) // third attempt just failed: ceiling 4 s
	if got, want := e.worker.NextRetry(job), t0.Add(2*time.Second); !got.Equal(want) {
		t.Errorf("NextRetry = %v, want %v (random 0.5 of a 4 s ceiling)", got, want)
	}
	e.clock.Advance(time.Hour)
	if got, want := e.worker.NextRetry(job), t0.Add(time.Hour+2*time.Second); !got.Equal(want) {
		t.Errorf("NextRetry after the clock moved = %v, want %v", got, want)
	}
	// Without a random source the worker uses its own and stays in bounds.
	d := e.deps
	d.Rand = nil
	w := newSendWorker(d, retryPolicy{})
	for i := 0; i < 100; i++ {
		got := w.NextRetry(job).Sub(e.clock.Now())
		if got < 0 || got >= 4*time.Second {
			t.Fatalf("default random source gave %v, want [0, 4s)", got)
		}
	}
}

func TestDepsValidateRequiresLimiter(t *testing.T) {
	e := newEnv(t)
	d := e.deps
	d.Limiter = nil
	if _, err := NewClientConfig(platform.DeliveryConfig{Concurrency: 1}, d); err == nil || !strings.Contains(err.Error(), "Limiter") {
		t.Errorf("err = %v, want a Limiter error", err)
	}
	d = e.deps
	d.Rand = nil // optional
	if _, err := NewClientConfig(platform.DeliveryConfig{Concurrency: 1}, d); err != nil {
		t.Errorf("Rand is optional: %v", err)
	}
}
