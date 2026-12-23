package adversarial

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/delivery"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
	"github.com/Se-Gu/campaignify/backend/internal/ratelimit"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// Retry-After garbage, end to end (delivery-reliability.md: "Parse both
// formats. Handle invalid, negative and past values safely, and cap absurd
// ones."). The parser is unexported, so a real delivery worker (River, Valkey
// rate limiter, Postgres) is pointed at an httptest provider whose first answer
// is a 429 with the header under test and whose second answer is a 202.
//
// For each header the test asserts, from outside:
//   - the worker did not crash and did not wait unbounded: the job's next run
//     (river_job.scheduled_at) is inside the window the header allows, and a
//     shared channel pause, if one was set, ends inside it too;
//   - it did not send twice: the provider saw exactly two requests, one 429
//     and one 202, and accepted exactly one delivery;
//   - both requests carried the same Idempotency-Key (the message ID) and the
//     same body.
//
// Clock: the worker gets platform.RealClock, and the provider derives its
// HTTP dates from the same clock. A frozen FakeClock cannot be used: the
// channel pause lives in Valkey and the retry in River, both on wall time, so
// a clock that never advances would never see the pause expire. Waiting is on
// conditions (provider requests, river_job state, message status), never on a
// fixed sleep.

const (
	raCap    = 4 * time.Second // RETRY_AFTER_CAP for these tests
	raSlack  = 2 * time.Second // scheduling and I/O allowance on every bound
	raBackof = 250 * time.Millisecond
)

// retryAfterCase is one header value and what the worker may do about it.
type retryAfterCase struct {
	name string
	// header returns the Retry-After value, computed at the moment of the
	// 429. omit sends no header at all.
	header func(now time.Time) string
	omit   bool
	// minWait and maxWait bound how long after the 429 the job may next run.
	minWait, maxWait time.Duration
}

func retryAfterCases() []retryAfterCase {
	ignored := func(name, v string) retryAfterCase {
		// A value that is not a usable Retry-After is ignored: the normal
		// backoff (at most raBackof) applies.
		return retryAfterCase{name: name, header: func(time.Time) string { return v }, minWait: 0, maxWait: raSlack}
	}
	capped := func(name string, h func(time.Time) string) retryAfterCase {
		return retryAfterCase{name: name, header: h, minWait: raCap - 500*time.Millisecond, maxWait: raCap + raSlack}
	}
	soon := func(name string, h func(time.Time) string, d time.Duration) retryAfterCase {
		return retryAfterCase{name: name, header: h, minWait: d - 500*time.Millisecond, maxWait: d + raSlack}
	}
	// An HTTP date has one-second resolution: "now + d" formatted as a date
	// lands between d-1s and d after now, and honouring it means waiting
	// until that date, so the floor is d-1s (less a little scheduling slack).
	dated := func(name string, h func(time.Time) string, d time.Duration) retryAfterCase {
		return retryAfterCase{name: name, header: h, minWait: d - time.Second - 100*time.Millisecond, maxWait: d + raSlack}
	}
	return []retryAfterCase{
		// Both valid formats.
		soon("delta_seconds", func(time.Time) string { return "2" }, 2*time.Second),
		dated("http_date_imf_fixdate", func(now time.Time) string { return now.Add(3 * time.Second).UTC().Format(http.TimeFormat) }, 3*time.Second),
		dated("http_date_rfc850", func(now time.Time) string {
			return now.Add(3 * time.Second).UTC().Format("Monday, 02-Jan-06 15:04:05 GMT")
		}, 3*time.Second),
		dated("http_date_asctime", func(now time.Time) string { return now.Add(3 * time.Second).UTC().Format("Mon Jan _2 15:04:05 2006") }, 3*time.Second),

		// Retry now.
		{name: "zero", header: func(time.Time) string { return "0" }, minWait: 0, maxWait: raSlack},
		{name: "past_http_date", header: func(time.Time) string { return "Sun, 06 Nov 1994 08:49:37 GMT" }, minWait: 0, maxWait: raSlack},
		{name: "http_date_one_second_ago", header: func(now time.Time) string { return now.Add(-time.Second).UTC().Format(http.TimeFormat) }, minWait: 0, maxWait: raSlack},

		// Garbage that must be ignored or treated as "now", never as a wait.
		{name: "negative", header: func(time.Time) string { return "-5" }, minWait: 0, maxWait: raSlack},
		{name: "huge_negative", header: func(time.Time) string { return "-99999999999999999999" }, minWait: 0, maxWait: raSlack},
		ignored("empty", ""),
		{name: "header_missing", omit: true, minWait: 0, maxWait: raSlack},
		ignored("words", "soon"),
		ignored("seconds_with_unit", "2 seconds"),
		ignored("fraction", "3.5"),
		ignored("exponent", "1e9"),
		ignored("hex", "0x10"),
		ignored("arabic_indic_digits", "٣"),
		ignored("sql", "1; DROP TABLE messages"),
		ignored("almost_a_date", "Sun, 31 Feb 2099 08:49:37 GMT"),

		// Absurd waits are capped at RETRY_AFTER_CAP, not obeyed.
		capped("huge_seconds", func(time.Time) string { return "99999999999" }),
		capped("ten_years_seconds", func(time.Time) string { return "315360000" }),
		capped("int64_overflow", func(time.Time) string { return "99999999999999999999999" }),
		capped("far_future_http_date", func(time.Time) string { return "Fri, 31 Dec 2099 23:59:59 GMT" }),
		capped("year_9999_http_date", func(time.Time) string { return "Fri, 31 Dec 9999 23:59:59 GMT" }),
	}
}

// recordedRequest is one request the provider saw.
type recordedRequest struct {
	At     time.Time
	Key    string
	Path   string
	Body   string
	Status int
}

// raProvider answers the first request with a 429 and every later one with
// a 202, and records what it was sent.
type raProvider struct {
	srv *httptest.Server

	mu       sync.Mutex
	reqs     []recordedRequest
	accepted map[string]int // idempotency key -> number of 202s
}

func newRAProvider(t *testing.T, c retryAfterCase, clock platform.Clock) *raProvider {
	p := &raProvider{accepted: map[string]int{}}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		now := clock.Now()
		p.mu.Lock()
		n := len(p.reqs)
		rec := recordedRequest{At: now, Key: r.Header.Get(providerapi.HeaderIdempotencyKey), Path: r.URL.Path, Body: string(body)}
		w.Header().Set("Content-Type", "application/json")
		if n == 0 {
			rec.Status = http.StatusTooManyRequests
			if !c.omit {
				w.Header()["Retry-After"] = []string{c.header(now)} // may be empty: Set would also send it
			}
			p.reqs = append(p.reqs, rec)
			p.mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(providerapi.Error{Error: providerapi.ErrorDetail{Code: "throttled", Message: "slow down"}})
			return
		}
		rec.Status = http.StatusAccepted
		p.accepted[rec.Key]++
		p.reqs = append(p.reqs, rec)
		p.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(providerapi.Accepted{ID: "prov-" + uuid.NewString(), Status: "accepted"})
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *raProvider) requests() []recordedRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]recordedRequest(nil), p.reqs...)
}

// waitUntil polls cond every 25 ms until it holds or the timeout passes.
func waitUntil(t testing.TB, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// raSlots bounds how many of these cases hold a database, a Valkey prefix and
// a worker at once, so that the suite cannot exhaust Postgres connections when
// other packages' tests run in parallel with it.
var raSlots = make(chan struct{}, 3)

func TestRetryAfterGarbageNeverCrashesDelaysUnboundedOrDuplicates(t *testing.T) {
	t.Parallel()
	for _, tc := range retryAfterCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raSlots <- struct{}{}
			defer func() { <-raSlots }()
			runRetryAfterCase(t, tc)
		})
	}
}

func runRetryAfterCase(t *testing.T, tc retryAfterCase) {
	ctx := context.Background()
	pool := testenv.DB(t)
	rdb, prefix := testenv.Valkey(t)
	clock := platform.RealClock()
	prov := newRAProvider(t, tc, clock)

	cfg := platform.DeliveryConfig{
		ProviderURL:      prov.srv.URL,
		ProviderTimeout:  2 * time.Second,
		RatePerSecond:    90,
		MaxAttempts:      8,
		Deadline:         time.Hour,
		BackoffBase:      20 * time.Millisecond,
		BackoffCap:       raBackof,
		RetryAfterCap:    raCap,
		Concurrency:      2,
		JobTimeout:       4 * time.Second,
		RescueAfter:      6 * time.Second,
		FinaliseInterval: time.Hour,
	}
	lim, err := ratelimit.New(rdb, ratelimit.Options{Prefix: prefix, RatePerSecond: cfg.RatePerSecond})
	if err != nil {
		t.Fatal(err)
	}

	// Data: one reachable user, one approved campaign, one queued SMS.
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		                   gdpr_optin, sms_optin, email_optin)
		VALUES (1, 'Ayşe', 'Yılmaz', 'a@example.com', '+905551110001', 'İstanbul', 'TR', 'tr', 'female', true, true, true)`); err != nil {
		t.Fatal(err)
	}
	var campaignID, messageID uuid.UUID
	if err := pool.QueryRow(ctx, `
		INSERT INTO campaigns (brief, status, approved_version, approved_at, sms_template, email_subject, email_body)
		VALUES ('retry-after', 'sending', 1, now(), 'Merhaba {{first_name}}', 'Konu', 'Govde') RETURNING id`).Scan(&campaignID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO messages (campaign_id, user_id, channel, recipient, status, deadline_at)
		VALUES ($1, 1, 'sms', '+905551110001', 'queued', now() + interval '1 hour') RETURNING id`, campaignID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}

	// The worker, as cmd/worker builds it.
	wpcfg := pool.Config()
	wpcfg.MaxConns = 5
	wpool, err := pgxpool.NewWithConfig(ctx, wpcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wpool.Close)
	deps := delivery.Deps{
		Pool:        wpool,
		HTTP:        &http.Client{Timeout: cfg.ProviderTimeout},
		ProviderURL: prov.srv.URL,
		Content:     content.NewEngine(nil),
		Clock:       clock,
		Log:         slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})),
		Metrics:     platform.NewMetrics(prometheus.NewRegistry()),
		Limiter:     lim,
	}
	riverCfg, err := delivery.NewClientConfig(cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	riverCfg.TestOnly = true
	worker, err := river.NewClient(riverpgxv5.New(wpool), riverCfg)
	if err != nil {
		t.Fatal(err)
	}
	inserter, err := river.NewClient(riverpgxv5.New(pool), &river.Config{MaxAttempts: cfg.MaxAttempts})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inserter.InsertMany(ctx, []river.InsertManyParams{jobs.SendMessageParams(messageID, channel.SMS)}); err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = worker.StopAndCancel(sctx)
	})

	// 1. The 429 arrives.
	var first recordedRequest
	waitUntil(t, 30*time.Second, "the first request (the 429) to reach the provider", func() bool {
		r := prov.requests()
		if len(r) == 0 {
			return false
		}
		first = r[0]
		return true
	})
	if first.Status != http.StatusTooManyRequests {
		t.Fatalf("first request answered %d, want 429", first.Status)
	}

	// 2. The job's next run is scheduled. Its original scheduled_at was the
	//    insert time, before the 429; the retry sets it at or after.
	var scheduled time.Time
	waitUntil(t, 30*time.Second, "the job to be rescheduled after the 429", func() bool {
		var at time.Time
		err := pool.QueryRow(ctx, `
			SELECT scheduled_at FROM river_job WHERE kind = 'send_message' AND args->>'message_id' = $1`,
			messageID.String()).Scan(&at)
		if err != nil || at.Before(first.At) {
			return false
		}
		scheduled = at
		return true
	})
	wait := scheduled.Sub(first.At)
	t.Logf("Retry-After %q: next run %s after the 429 (allowed %s..%s)", describeHeader(tc, first.At), wait.Round(time.Millisecond), tc.minWait, tc.maxWait)
	if wait < tc.minWait {
		t.Errorf("next run is %s after the 429, earlier than the %s the header asks for: Retry-After was not honoured", wait, tc.minWait)
	}
	if wait > tc.maxWait {
		t.Errorf("next run is %s after the 429, later than the %s allowed: the wait is unbounded or the cap (%s) is not applied", wait, tc.maxWait, raCap)
	}

	// 3. The shared channel pause, if any, is bounded the same way.
	if until, paused, err := lim.PausedUntil(ctx, channel.SMS); err != nil {
		t.Fatal(err)
	} else if paused && until.Sub(first.At) > tc.maxWait {
		t.Errorf("sms channel paused until %s after the 429, more than the %s allowed", until.Sub(first.At), tc.maxWait)
	}

	// 4. The message is retried, accepted once, and finally sent.
	waitUntil(t, 90*time.Second, "the message to be sent after the retry", func() bool {
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM messages WHERE id = $1`, messageID).Scan(&status); err != nil {
			return false
		}
		return status == "sent"
	})
	reqs := prov.requests()
	if len(reqs) != 2 {
		t.Fatalf("the provider saw %d requests, want exactly 2 (the 429, then one retry): %+v", len(reqs), reqs)
	}
	for i, r := range reqs {
		if r.Key != messageID.String() {
			t.Errorf("request %d carried Idempotency-Key %q, want the message ID %s on every attempt", i, r.Key, messageID)
		}
		if r.Path != providerapi.PathSMS {
			t.Errorf("request %d went to %s", i, r.Path)
		}
	}
	if reqs[0].Body != reqs[1].Body {
		t.Errorf("the retry changed the payload:\n first: %s\nretry: %s", reqs[0].Body, reqs[1].Body)
	}
	prov.mu.Lock()
	accepted := fmt.Sprint(prov.accepted)
	acceptedOnce := len(prov.accepted) == 1 && prov.accepted[messageID.String()] == 1
	prov.mu.Unlock()
	if !acceptedOnce {
		t.Errorf("the provider accepted %s, want exactly one acceptance of key %s", accepted, messageID)
	}
	if retry := reqs[1].At.Sub(reqs[0].At); retry < tc.minWait-time.Second {
		t.Errorf("the retry reached the provider %s after the 429, before the %s the header asks for", retry, tc.minWait)
	}
}

func describeHeader(tc retryAfterCase, now time.Time) string {
	if tc.omit {
		return "(absent)"
	}
	return tc.header(now)
}
