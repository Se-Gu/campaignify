package reliability

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/delivery"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
	"github.com/Se-Gu/campaignify/backend/internal/ratelimit"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// fastConfig is a worker configuration with small backoffs and timeouts so a
// test finishes in seconds. River itself promotes retried and snoozed jobs on
// its scheduler tick (a few seconds, not configurable), so a retry costs one
// tick whatever BackoffBase says; the generous waits below allow for that.
//
// RatePerSecond is 90, a little under the default 95, so that scheduling
// jitter between a grant and its arrival at the provider cannot, by itself,
// push a one-second window over 100 and make the rate test flaky.
func fastConfig() platform.DeliveryConfig {
	return platform.DeliveryConfig{
		ProviderTimeout:  2 * time.Second,
		RatePerSecond:    90,
		MaxAttempts:      8,
		Deadline:         time.Hour,
		BackoffBase:      20 * time.Millisecond,
		BackoffCap:       250 * time.Millisecond,
		RetryAfterCap:    5 * time.Minute,
		Concurrency:      8,
		JobTimeout:       4 * time.Second,
		RescueAfter:      6 * time.Second,
		FinaliseInterval: time.Hour,
	}
}

// env is one test's world: a fresh database, a Valkey prefix, the recording
// mock provider and the worker instances.
type env struct {
	t        *testing.T
	pool     *pgxpool.Pool
	rdb      *redis.Client
	prefix   string
	cfg      platform.DeliveryConfig
	prov     *provider
	lim      ratelimit.Limiter // the test's own view of the shared limiter state
	inserter *river.Client[pgx.Tx]
	workers  []*worker
}

func newEnv(t *testing.T, faults providerapi.FaultConfig, cfg platform.DeliveryConfig) *env {
	t.Helper()
	if faults.RateCeiling == 0 {
		faults.RateCeiling = 100
	}
	pool := testenv.DB(t)
	rdb, prefix := testenv.Valkey(t)
	prov := newProvider(t, faults)
	cfg.ProviderURL = prov.srv.URL

	lim, err := ratelimit.New(rdb, ratelimit.Options{Prefix: prefix, RatePerSecond: cfg.RatePerSecond})
	if err != nil {
		t.Fatalf("ratelimit.New: %v", err)
	}
	// An insert-only client, so tests can enqueue before any worker runs.
	// MaxAttempts at insert time comes from the inserting client's config.
	inserter, err := river.NewClient(riverpgxv5.New(pool), &river.Config{MaxAttempts: cfg.MaxAttempts})
	if err != nil {
		t.Fatalf("river insert client: %v", err)
	}
	return &env{t: t, pool: pool, rdb: rdb, prefix: prefix, cfg: cfg, prov: prov, lim: lim, inserter: inserter}
}

// worker is one worker process: its own pool, limiter instance, HTTP
// transport and River client.
type worker struct {
	id     string
	client *river.Client[pgx.Tx]
	once   sync.Once
	t      *testing.T
}

// startWorkers starts n worker instances, w0 .. w(n-1), all running now.
func (e *env) startWorkers(n int) []*worker {
	e.t.Helper()
	var out []*worker
	for i := 0; i < n; i++ {
		out = append(out, e.startWorker(fmt.Sprintf("w%d", i)))
	}
	return out
}

func (e *env) startWorker(id string) *worker {
	t := e.t
	t.Helper()
	pcfg := e.pool.Config()
	pcfg.MaxConns = 12
	pool, err := pgxpool.NewWithConfig(context.Background(), pcfg)
	if err != nil {
		t.Fatalf("worker %s pool: %v", id, err)
	}
	lim, err := ratelimit.New(e.rdb, ratelimit.Options{Prefix: e.prefix, RatePerSecond: e.cfg.RatePerSecond})
	if err != nil {
		t.Fatalf("worker %s limiter: %v", id, err)
	}
	transport := &http.Transport{MaxIdleConnsPerHost: 64}
	deps := newDeps(depsInput{
		pool:        pool,
		httpClient:  &http.Client{Timeout: e.cfg.ProviderTimeout, Transport: taggingTransport{id: id, base: transport}},
		providerURL: e.prov.srv.URL,
		log:         slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})),
		metrics:     platform.NewMetrics(prometheus.NewRegistry()),
	}, lim)
	riverCfg, err := delivery.NewClientConfig(e.cfg, deps)
	if err != nil {
		t.Fatalf("worker %s config: %v", id, err)
	}
	riverCfg.TestOnly = true
	client, err := river.NewClient(riverpgxv5.New(pool), riverCfg)
	if err != nil {
		t.Fatalf("worker %s river client: %v", id, err)
	}
	if err := client.Start(context.Background()); err != nil {
		t.Fatalf("worker %s start: %v", id, err)
	}
	w := &worker{id: id, client: client, t: t}
	t.Cleanup(func() {
		w.kill()
		transport.CloseIdleConnections()
		pool.Close()
	})
	e.workers = append(e.workers, w)
	return w
}

// kill stops the worker hard: the contexts of its running jobs are cancelled
// at once, so requests in flight are abandoned, as when a process dies. Safe
// to call twice.
func (w *worker) kill() {
	w.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := w.client.StopAndCancel(ctx); err != nil {
			w.t.Logf("worker %s: stop: %v", w.id, err)
		}
	})
}

// taggingTransport adds the worker's name to every request.
type taggingTransport struct {
	id   string
	base http.RoundTripper
}

func (tt taggingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.Header.Set(workerHeader, tt.id)
	return tt.base.RoundTrip(r2)
}

// ---------------------------------------------------------------- data

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// seedUsers inserts users 1..n, all consenting, with valid phone and email.
func (e *env) seedUsers(n int) {
	e.t.Helper()
	e.exec(`INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
	                           gdpr_optin, sms_optin, email_optin)
	        SELECT g, 'User' || g, 'Test', 'user' || g || '@example.test', '+9055500' || lpad(g::text, 6, '0'),
	               'Istanbul', 'TR', 'tr', 'female', true, true, true
	          FROM generate_series(1, $1::int) g`, n)
}

// newCampaign inserts an approved (sending) campaign.
func (e *env) newCampaign() uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	err := e.pool.QueryRow(context.Background(), `
		INSERT INTO campaigns (brief, status, approved_version, approved_at, sms_template, email_subject, email_body)
		VALUES ('reliability suite', 'sending', 1, now(), 'Hi {{first_name}}', 'Hello {{first_name}}', 'Welcome to {{city}}')
		RETURNING id`).Scan(&id)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// insertMessages creates one queued message per user in [from, to] on ch and
// returns their IDs. No job exists for them yet.
func (e *env) insertMessages(camp uuid.UUID, ch channel.Channel, from, to int) []uuid.UUID {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `
		INSERT INTO messages (campaign_id, user_id, channel, recipient, status, deadline_at)
		SELECT $1::uuid, u.id, $2::text, CASE WHEN $2::text = 'sms' THEN u.phone_number ELSE u.email END,
		       'queued', now() + interval '1 hour'
		  FROM users u WHERE u.id BETWEEN $3::bigint AND $4::bigint
		 ORDER BY u.id
		RETURNING id`, camp, string(ch), from, to)
	if err != nil {
		e.t.Fatalf("insert messages: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		e.t.Fatalf("read message ids: %v", err)
	}
	return ids
}

// enqueueJobs inserts copies send jobs for each message, as approval would
// (copies > 1 models a job that runs twice: a duplicate enqueue, or a rescue
// racing the first run).
func (e *env) enqueueJobs(ch channel.Channel, ids []uuid.UUID, copies int) {
	e.t.Helper()
	var params []river.InsertManyParams
	for c := 0; c < copies; c++ {
		for _, id := range ids {
			params = append(params, jobs.SendMessageParams(id, ch))
		}
	}
	if _, err := e.inserter.InsertMany(context.Background(), params); err != nil {
		e.t.Fatalf("insert jobs: %v", err)
	}
}

// enqueue creates messages for users [from, to] on ch and one job each.
func (e *env) enqueue(camp uuid.UUID, ch channel.Channel, from, to int) []uuid.UUID {
	e.t.Helper()
	ids := e.insertMessages(camp, ch, from, to)
	e.enqueueJobs(ch, ids, 1)
	return ids
}

type msg struct {
	ID         uuid.UUID
	UserID     int64
	Channel    channel.Channel
	Recipient  string
	Status     string
	DropReason string
	LastError  string
	Attempts   int
}

func (e *env) messages(camp uuid.UUID) []msg {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `
		SELECT id, user_id, channel, recipient, status, coalesce(drop_reason, ''), coalesce(last_error, ''), attempts
		  FROM messages WHERE campaign_id = $1 ORDER BY user_id, channel`, camp)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []msg
	for rows.Next() {
		var m msg
		var ch string
		if err := rows.Scan(&m.ID, &m.UserID, &ch, &m.Recipient, &m.Status, &m.DropReason, &m.LastError, &m.Attempts); err != nil {
			e.t.Fatal(err)
		}
		m.Channel = channel.Channel(ch)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) countStatus(camp uuid.UUID, status string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM messages WHERE campaign_id = $1 AND status = $2`, camp, status).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// ---------------------------------------------------------------- waiting

// waitFor polls cond every 25 ms until it holds. It synchronises on a
// condition with a timeout, never on a fixed sleep.
func waitFor(t testing.TB, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// waitAllFinal waits until the campaign has exactly want messages and every
// one is sent, failed or dropped.
func (e *env) waitAllFinal(camp uuid.UUID, want int, timeout time.Duration) {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var total, open int
		err := e.pool.QueryRow(context.Background(), `
			SELECT count(*), count(*) FILTER (WHERE status NOT IN ('sent', 'failed', 'dropped'))
			  FROM messages WHERE campaign_id = $1`, camp).Scan(&total, &open)
		if err == nil && total == want && open == 0 {
			return
		}
		if time.Now().After(deadline) {
			hist := map[string]int{}
			for _, m := range e.messages(camp) {
				hist[m.Status]++
			}
			e.t.Fatalf("timed out after %s: %d messages (want %d), by status %v; provider saw %d send requests",
				timeout, total, want, hist, len(e.prov.records(nil)))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ---------------------------------------------------------------- provider oracle

var httpClient = &http.Client{Timeout: 10 * time.Second}

func (e *env) get(path string, into any) {
	e.t.Helper()
	resp, err := httpClient.Get(e.prov.srv.URL + path)
	if err != nil {
		e.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("GET %s: status %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		e.t.Fatalf("GET %s: decode: %v", path, err)
	}
}

func (e *env) providerStats() providerapi.Stats {
	e.t.Helper()
	var s providerapi.Stats
	e.get(providerapi.PathAdminStats, &s)
	return s
}

func (e *env) providerDeliveries() []providerapi.Delivery {
	e.t.Helper()
	var d providerapi.Deliveries
	e.get(providerapi.PathAdminDeliveries, &d)
	return d.Deliveries
}

func channelStats(s providerapi.Stats, ch channel.Channel) providerapi.ChannelStats {
	if ch == channel.SMS {
		return s.SMS
	}
	return s.Email
}

// deliveriesByKey indexes what the provider accepted by idempotency key, and
// fails the test when one key was recorded twice or one message (campaign,
// channel, recipient) was recorded under two keys: a duplicate delivery.
func (e *env) deliveriesByKey() map[string]providerapi.Delivery {
	e.t.Helper()
	byKey := map[string]providerapi.Delivery{}
	byMessage := map[string]string{}
	for _, d := range e.providerDeliveries() {
		if _, dup := byKey[d.IdempotencyKey]; dup {
			e.t.Errorf("DUPLICATE: key %s recorded twice at the provider", d.IdempotencyKey)
		}
		byKey[d.IdempotencyKey] = d
		mk := d.CampaignID + "|" + d.Channel + "|" + d.To
		if other, dup := byMessage[mk]; dup && other != d.IdempotencyKey {
			e.t.Errorf("DUPLICATE: %s %s reached twice, under keys %s and %s", d.Channel, d.To, other, d.IdempotencyKey)
		}
		byMessage[mk] = d.IdempotencyKey
	}
	for _, ch := range channel.All() {
		if n := channelStats(e.providerStats(), ch).DuplicateDeliveries; n != 0 {
			e.t.Errorf("provider oracle: %d duplicate deliveries on %s, want 0", n, ch)
		}
	}
	return byKey
}

// assertSentMatchesProvider checks, for every message that is sent, that the
// provider holds exactly one delivery under its ID, to its recipient and
// campaign, and that the provider holds nothing else.
func (e *env) assertSentMatchesProvider(camp uuid.UUID, msgs []msg) {
	e.t.Helper()
	byKey := e.deliveriesByKey()
	sent := 0
	for _, m := range msgs {
		if m.Status != "sent" {
			continue
		}
		sent++
		d, ok := byKey[m.ID.String()]
		switch {
		case !ok:
			e.t.Errorf("message %s (%s) is sent but the provider has no delivery for it", m.ID, m.Channel)
		case d.To != m.Recipient || d.CampaignID != camp.String() || d.Channel != string(m.Channel):
			e.t.Errorf("message %s: provider delivery %+v does not match recipient %s on %s", m.ID, d, m.Recipient, m.Channel)
		}
	}
	if len(byKey) != sent {
		e.t.Errorf("provider holds %d deliveries, but %d messages are sent", len(byKey), sent)
	}
}

// requestsByKey groups send requests by idempotency key.
func (p *provider) requestsByKey() map[string][]record {
	out := map[string][]record{}
	for _, r := range p.records(nil) {
		out[r.Key] = append(out[r.Key], r)
	}
	return out
}

func describe(recs []record) string {
	var parts []string
	for _, r := range recs {
		parts = append(parts, fmt.Sprintf("%s#%d@%s→%d", r.Worker, r.Seq, r.At.Format("05.000"), r.Status))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}
