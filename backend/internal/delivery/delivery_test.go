package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/delivery"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/mockprovider"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// fakeEngine renders {{name}} placeholders by plain substitution; the real
// engine is wired at Gate 1 and tested in package content.
type fakeEngine struct{}

func (fakeEngine) Decode([]byte, content.PlaceholderLengths) (content.Content, validation.Errors) {
	return content.Content{}, nil
}
func (fakeEngine) Validate(content.Content, content.PlaceholderLengths) validation.Errors { return nil }
func (fakeEngine) Measure(content.Content, content.PlaceholderLengths) content.Measurement {
	return content.Measurement{}
}
func (fakeEngine) Render(template string, v content.Vars) string {
	for k, val := range v {
		template = strings.ReplaceAll(template, "{{"+k+"}}", val)
	}
	return template
}
func (e fakeEngine) RenderEmailHTML(subject, body string, v content.Vars) string {
	return "<h1>" + e.Render(subject, v) + "</h1><p>" + e.Render(body, v) + "</p>"
}
func (fakeEngine) OutputSchema() map[string]any { return nil }

// grantAll is a Limiter that never waits and never pauses; the real one is
// tested in package ratelimit and in the reliability suite.
type grantAll struct{}

func (grantAll) Wait(context.Context, channel.Channel) error { return nil }
func (grantAll) Pause(context.Context, channel.Channel, time.Time) error {
	return nil
}
func (grantAll) PausedUntil(context.Context, channel.Channel) (time.Time, bool, error) {
	return time.Time{}, false, nil
}
func (grantAll) Ready(context.Context) error { return nil }

var t0 = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

type fixture struct {
	pool     *pgxpool.Pool
	provider *httptest.Server
	client   *river.Client[pgx.Tx]
	events   <-chan *river.Event
}

// start runs a real River client against a fresh database and an in-process
// mock provider.
func start(t *testing.T) *fixture {
	t.Helper()
	pool := testenv.DB(t)
	provider := httptest.NewServer(mockprovider.New(providerapi.FaultConfig{RateCeiling: 100}, platform.NewFakeClock(t0)))
	t.Cleanup(provider.Close)

	deps := delivery.Deps{
		Pool:        pool,
		HTTP:        &http.Client{Timeout: 5 * time.Second},
		ProviderURL: provider.URL,
		Content:     fakeEngine{},
		Clock:       platform.NewFakeClock(t0),
		Log:         slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug})),
		Metrics:     platform.NewMetrics(prometheus.NewRegistry()),
		Limiter:     grantAll{},
	}
	cfg, err := delivery.NewClientConfig(platform.DeliveryConfig{
		Concurrency:      2,
		MaxAttempts:      3,
		JobTimeout:       10 * time.Second,
		RescueAfter:      time.Minute,
		FinaliseInterval: time.Hour, // the finaliser is tested directly below
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TestOnly = true
	client, err := river.NewClient(riverpgxv5.New(pool), cfg)
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := client.Subscribe(river.EventKindJobCompleted, river.EventKindJobFailed, river.EventKindJobCancelled)
	t.Cleanup(cancel)
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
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
	return &fixture{pool: pool, provider: provider, client: client, events: events}
}

// waitSendCompleted waits until n send_message jobs completed. Any failed or
// cancelled send job fails the test: on the happy path none may happen.
func (f *fixture) waitSendCompleted(t *testing.T, n int) {
	t.Helper()
	timeout := time.After(30 * time.Second)
	for done := 0; done < n; {
		select {
		case ev := <-f.events:
			if ev.Job.Kind != (jobs.SendMessage{}).Kind() {
				continue
			}
			if ev.Kind != river.EventKindJobCompleted {
				t.Fatalf("send job %d: event %s, errors %v", ev.Job.ID, ev.Kind, ev.Job.Errors)
			}
			done++
		case <-timeout:
			t.Fatalf("timed out: %d of %d send jobs completed", done, n)
		}
	}
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func insertUser(t *testing.T, pool *pgxpool.Pool, id int64, first string) {
	t.Helper()
	// Reachable on both channels: the worker re-checks consent and address
	// before every send. User 1 is +905550000001 and ada@example.test.
	exec(t, pool, `INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		gdpr_optin, sms_optin, email_optin)
		VALUES ($1, $2, 'Lovelace', $3, $4, 'Istanbul', 'TR', 'tr', 'female', true, true, true)`,
		id, first, strings.ToLower(first)+"@example.test", fmt.Sprintf("+90555%07d", id))
}

func insertCampaign(t *testing.T, pool *pgxpool.Pool, status string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	var approved *int
	if status == "sending" {
		v := 1
		approved = &v
	}
	err := pool.QueryRow(context.Background(), `
		INSERT INTO campaigns (brief, status, approved_version, approved_at,
		                       sms_template, email_subject, email_body)
		VALUES ('test brief', $1, $2, CASE WHEN $2::int IS NULL THEN NULL ELSE now() END,
		        'Hi {{first_name}}', 'Hello {{first_name}}', 'Welcome to {{city}}')
		RETURNING id`, status, approved).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// insertMessage inserts a message row directly in a given status (the
// trigger guards updates only).
func insertMessage(t *testing.T, pool *pgxpool.Pool, campaign uuid.UUID, user int64, ch channel.Channel, recipient, status string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(context.Background(), `
		INSERT INTO messages (campaign_id, user_id, channel, recipient, status, deadline_at, drop_reason, sent_at)
		VALUES ($1, $2, $3, $4, $5, now() + interval '1 hour',
		        CASE WHEN $5 = 'dropped' THEN 'consent_revoked' END,
		        CASE WHEN $5 = 'sent' THEN now() END)
		RETURNING id`, campaign, user, string(ch), recipient, status).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func providerStats(t *testing.T, srv *httptest.Server) providerapi.Stats {
	t.Helper()
	resp, err := srv.Client().Get(srv.URL + providerapi.PathAdminStats)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var s providerapi.Stats
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func providerDeliveries(t *testing.T, srv *httptest.Server) []providerapi.Delivery {
	t.Helper()
	resp, err := srv.Client().Get(srv.URL + providerapi.PathAdminDeliveries)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var d providerapi.Deliveries
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		t.Fatal(err)
	}
	return d.Deliveries
}

// A queued message ends sent, rendered for its recipient, and the provider
// records exactly one delivery for it under the message ID as key. A second
// job for the same, already sent message completes without sending again.
func TestQueuedMessageEndsSentWithOneDelivery(t *testing.T) {
	f := start(t)
	ctx := context.Background()
	insertUser(t, f.pool, 1, "Ada")
	campaign := insertCampaign(t, f.pool, "sending")
	smsID := insertMessage(t, f.pool, campaign, 1, channel.SMS, "+905550000001", "queued")
	emailID := insertMessage(t, f.pool, campaign, 1, channel.Email, "ada@example.test", "queued")

	for id, ch := range map[uuid.UUID]channel.Channel{smsID: channel.SMS, emailID: channel.Email} {
		if _, err := f.client.Insert(ctx, jobs.SendMessage{MessageID: id}, &river.InsertOpts{Queue: string(ch)}); err != nil {
			t.Fatal(err)
		}
	}
	f.waitSendCompleted(t, 2)

	for _, id := range []uuid.UUID{smsID, emailID} {
		var (
			status, providerID string
			sentAt             *time.Time
			attempts           int
			httpStatus         *int
		)
		err := f.pool.QueryRow(ctx, `SELECT status, coalesce(provider_message_id, ''), sent_at, attempts, last_http_status
			FROM messages WHERE id = $1`, id).Scan(&status, &providerID, &sentAt, &attempts, &httpStatus)
		if err != nil {
			t.Fatal(err)
		}
		if status != "sent" || providerID == "" || sentAt == nil || attempts != 1 || httpStatus == nil || *httpStatus != http.StatusAccepted {
			t.Errorf("message %s: status %q provider id %q sent_at %v attempts %d http %v",
				id, status, providerID, sentAt, attempts, httpStatus)
		}
	}

	stats := providerStats(t, f.provider)
	for name, cs := range map[string]providerapi.ChannelStats{"sms": stats.SMS, "email": stats.Email} {
		if cs.Accepted != 1 || cs.UniqueDeliveries != 1 || cs.Replays != 0 || cs.DuplicateDeliveries != 0 {
			t.Errorf("%s stats = %+v, want exactly one delivery", name, cs)
		}
	}
	byKey := map[string]providerapi.Delivery{}
	for _, d := range providerDeliveries(t, f.provider) {
		byKey[d.IdempotencyKey] = d
	}
	for key, d := range byKey {
		if d.CampaignID != campaign.String() {
			t.Errorf("delivery %s campaign_id = %q, want %s", key, d.CampaignID, campaign)
		}
	}
	if d := byKey[smsID.String()]; d.Channel != "sms" || d.To != "+905550000001" || d.Body != "Hi Ada" {
		t.Errorf("sms delivery = %+v", d)
	}
	if d := byKey[emailID.String()]; d.Channel != "email" || d.To != "ada@example.test" ||
		d.Subject != "Hello Ada" || d.Body != "<h1>Hello Ada</h1><p>Welcome to Istanbul</p>" {
		t.Errorf("email delivery = %+v", d)
	}

	// River runs a job at least once: a rerun for a final message must not
	// reach the provider.
	if _, err := f.client.Insert(ctx, jobs.SendMessage{MessageID: smsID}, &river.InsertOpts{Queue: string(channel.SMS)}); err != nil {
		t.Fatal(err)
	}
	f.waitSendCompleted(t, 1)
	if s := providerStats(t, f.provider).SMS; s.Accepted != 1 || s.UniqueDeliveries != 1 {
		t.Errorf("rerun of a sent message reached the provider: %+v", s)
	}
}

func campaignStatus(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) (string, *time.Time) {
	t.Helper()
	var status string
	var completedAt *time.Time
	if err := pool.QueryRow(context.Background(), `SELECT status, completed_at FROM campaigns WHERE id = $1`, id).
		Scan(&status, &completedAt); err != nil {
		t.Fatal(err)
	}
	return status, completedAt
}

// The finaliser completes a sending campaign only when every one of its
// messages is final, and leaves other statuses alone.
func TestFinaliserCompletesOnlyWhenEveryMessageIsFinal(t *testing.T) {
	pool := testenv.DB(t)
	ctx := context.Background()
	insertUser(t, pool, 1, "Ada")
	insertUser(t, pool, 2, "Grace")

	pending := insertCampaign(t, pool, "sending")
	insertMessage(t, pool, pending, 1, channel.SMS, "+905550000001", "sent")
	open := insertMessage(t, pool, pending, 2, channel.SMS, "+905550000002", "queued")
	retrying := insertMessage(t, pool, pending, 1, channel.Email, "ada@example.test", "retrying")

	done := insertCampaign(t, pool, "sending")
	insertMessage(t, pool, done, 1, channel.SMS, "+905550000001", "sent")
	insertMessage(t, pool, done, 2, channel.SMS, "+905550000002", "dropped")
	insertMessage(t, pool, done, 1, channel.Email, "ada@example.test", "failed")

	ready := insertCampaign(t, pool, "ready") // no messages, but not sending

	n, err := delivery.FinaliseCampaigns(ctx, pool, t0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("first run completed %d campaigns, want 1", n)
	}
	if s, at := campaignStatus(t, pool, done); s != "completed" || at == nil || !at.Equal(t0) {
		t.Errorf("all-final campaign: status %q completed_at %v", s, at)
	}
	if s, _ := campaignStatus(t, pool, pending); s != "sending" {
		t.Errorf("campaign with open messages: status %q, want sending", s)
	}
	if s, _ := campaignStatus(t, pool, ready); s != "ready" {
		t.Errorf("ready campaign: status %q, want ready", s)
	}

	// One message still open: still not complete.
	exec(t, pool, `UPDATE messages SET status = 'sent', sent_at = now() WHERE id = $1`, open)
	if n, err := delivery.FinaliseCampaigns(ctx, pool, t0); err != nil || n != 0 {
		t.Fatalf("with one retrying message: completed %d, err %v; want 0", n, err)
	}
	if s, _ := campaignStatus(t, pool, pending); s != "sending" {
		t.Errorf("campaign with a retrying message: status %q, want sending", s)
	}

	exec(t, pool, `UPDATE messages SET status = 'failed', last_error = 'test' WHERE id = $1`, retrying)
	if n, err := delivery.FinaliseCampaigns(ctx, pool, t0.Add(time.Minute)); err != nil || n != 1 {
		t.Fatalf("after the last message is final: completed %d, err %v; want 1", n, err)
	}
	if s, at := campaignStatus(t, pool, pending); s != "completed" || at == nil || !at.Equal(t0.Add(time.Minute)) {
		t.Errorf("status %q completed_at %v", s, at)
	}

	// Idempotent: a completed campaign is not touched again.
	if n, err := delivery.FinaliseCampaigns(ctx, pool, t0.Add(time.Hour)); err != nil || n != 0 {
		t.Errorf("repeat run: completed %d, err %v; want 0", n, err)
	}
	if _, at := campaignStatus(t, pool, done); at == nil || !at.Equal(t0) {
		t.Errorf("a repeat run rewrote completed_at: %v", at)
	}
}

func TestNewClientConfigRejectsMissingDeps(t *testing.T) {
	if _, err := delivery.NewClientConfig(platform.DeliveryConfig{Concurrency: 1}, delivery.Deps{}); err == nil {
		t.Fatal("expected an error for empty Deps")
	}
}
