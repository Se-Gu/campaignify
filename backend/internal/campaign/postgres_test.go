package campaign_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// --- scripted fakes ------------------------------------------------------------

// fakeGen returns a fixed rule and fixed copy, and streams fixed events.
type fakeGen struct {
	mu       sync.Mutex
	rule     segment.Rule
	copy     content.Content
	events   []generation.ContentEvent
	requests []generation.ContentRequest
}

func (f *fakeGen) GenerateSegment(_ context.Context, _ generation.SegmentRequest) (generation.SegmentResult, error) {
	return generation.SegmentResult{Rule: f.rule, Attempts: 1}, nil
}

func (f *fakeGen) GenerateContent(_ context.Context, req generation.ContentRequest, emit func(generation.ContentEvent)) (generation.ContentResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	for _, ev := range f.events {
		emit(ev)
	}
	return generation.ContentResult{Content: f.copy, Attempts: 1}, nil
}

// fakeEngine selects one city's users. Its audience query follows the
// contract of segment.AudienceQuery and uses the shared reachability
// fragments, so the approval SQL runs against a realistic query.
type fakeEngine struct{ city string }

var fakeCounts = segment.Counts{
	Matched: 5,
	SMS:     segment.ChannelCounts{Reachable: 1, NoConsent: 2, InvalidAddress: 1, DuplicateAddress: 1},
	Email:   segment.ChannelCounts{Reachable: 2, NoConsent: 2, DuplicateAddress: 1},
}

func (e fakeEngine) Decode([]byte) (segment.Rule, validation.Errors) { return segment.Rule{}, nil }
func (e fakeEngine) Validate(segment.Rule) validation.Errors         { return nil }
func (e fakeEngine) Describe(segment.Rule) string                    { return "City is one of " + e.city }
func (e fakeEngine) OutputSchema() map[string]any                    { return nil }

func (e fakeEngine) Count(context.Context, store.Querier, segment.Rule, time.Time) (segment.Counts, error) {
	return fakeCounts, nil
}

func (e fakeEngine) Audience(_ segment.Rule, ch channel.Channel, _ time.Time) (segment.AudienceQuery, error) {
	recipient := segment.RecipientSQL(ch)
	return segment.AudienceQuery{
		SQL: fmt.Sprintf(`SELECT DISTINCT ON (%[1]s) u.id AS user_id, %[1]s AS recipient
			FROM users u
			WHERE u.city = $1 AND %[2]s AND %[3]s
			ORDER BY %[1]s, u.id`, recipient, segment.ConsentSQL(ch), segment.ValidAddressSQL(ch)),
		Args: []any{e.city},
	}, nil
}

func (e fakeEngine) PlaceholderMaxLengths(context.Context, store.Querier, segment.Rule, time.Time) (map[string]int, error) {
	return map[string]int{"first_name": 6, "last_name": 7, "city": 8}, nil
}

// --- setup -----------------------------------------------------------------------

var t0 = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

const brief = "İstanbul'da son 30 günde sepete ürün ekleyip satın almayan kullanıcılara %20 indirim."

type env struct {
	svc   campaign.Service
	pool  *pgxpool.Pool
	gen   *fakeGen
	clock *platform.FakeClock
}

func newEnv(t *testing.T) env {
	t.Helper()
	pool := testenv.DB(t)
	rc, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	gen := &fakeGen{
		rule: segment.Rule{
			SegmentName:    "İstanbul",
			GroupsOperator: segment.And,
			Groups: []segment.Group{{Operator: segment.And, Conditions: []segment.Condition{
				{Type: segment.TypeAttributeText, Attribute: "city", Operator: segment.OpIs, Values: []string{"İstanbul"}},
			}}},
		},
		copy: content.Content{
			SMS:          "{{first_name|Merhaba}}, sepetin seni bekliyor.",
			EmailSubject: "Sepetin seni bekliyor",
			EmailBody:    "Merhaba {{first_name}},\n\nSepetin seni bekliyor.",
		},
		events: []generation.ContentEvent{
			{Kind: generation.EventDelta, Attempt: 1, Field: content.FieldSMS, Text: "{{first_name|Merhaba}}, "},
			{Kind: generation.EventReset, Attempt: 2, Errors: validation.Errors{{Path: "sms", Code: validation.CodeTooLong, Message: "too long"}}},
			{Kind: generation.EventDelta, Attempt: 2, Field: content.FieldSMS, Text: "{{first_name|Merhaba}}, sepetin seni bekliyor."},
			{Kind: generation.EventDelta, Attempt: 2, Field: content.FieldEmailSubject, Text: "Sepetin seni bekliyor"},
		},
	}
	clock := platform.NewFakeClock(t0)
	svc, err := campaign.New(campaign.Deps{
		Pool: pool, River: rc, Generation: gen, Segments: fakeEngine{city: "İstanbul"},
		Content: content.NewEngine(nil), Progress: progress.New(pool, clock), Clock: clock, SendDeadline: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedUsers(t, pool)
	return env{svc: svc, pool: pool, gen: gen, clock: clock}
}

// seedUsers writes users whose reachability is known by hand:
//
//	1 İstanbul, full consent, valid phone and email       → sms + email
//	2 İstanbul, no GDPR consent                           → neither
//	3 İstanbul, SMS consent but malformed phone, no email → neither
//	4 İstanbul, full consent, same phone and email as 1
//	  after normalisation (spaces, case)                  → duplicate: user 1 wins
//	5 İstanbul, email consent only                        → email
//	6 Ankara, full consent                                → not in the segment
func seedUsers(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		                   gdpr_optin, sms_optin, email_optin) VALUES
		(1, 'Ayşe',  'Yılmaz', 'a@example.com',   '+905551110001',   'İstanbul', 'TR', 'tr', 'female', true,  true,  true),
		(2, 'Mehmet','Kaya',   'm@example.com',   '+905551110002',   'İstanbul', 'TR', 'tr', 'male',   false, true,  true),
		(3, 'Zeynep','Demir',  NULL,              '12345',           'İstanbul', 'TR', 'tr', 'female', true,  true,  false),
		(4, 'Ali',   'Çelik',  ' A@Example.com ', ' +905551110001 ', 'İstanbul', 'TR', 'tr', 'male',   true,  true,  true),
		(5, 'Elif',  'Şahin',  'e@example.com',   NULL,              'İstanbul', 'TR', 'tr', 'female', true,  false, true),
		(6, 'Can',   'Aydın',  'c@example.com',   '+905551110006',   'Ankara',   'TR', 'tr', 'male',   true,  true,  true)`)
	if err != nil {
		t.Fatal(err)
	}
}

// readyCampaign takes a campaign through create, segment and copy: version 3, ready.
func readyCampaign(t *testing.T, e env) campaign.Campaign {
	t.Helper()
	ctx := context.Background()
	c, err := e.svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GenerateSegment(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	c, err = e.svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != campaign.StatusReady || c.Version != 3 {
		t.Fatalf("after segment and copy: status %s version %d, want ready 3", c.Status, c.Version)
	}
	return c
}

type messageRow struct {
	ID        uuid.UUID
	Channel   string
	UserID    int64
	Recipient string
	Status    string
	Deadline  time.Time
}

func messages(t *testing.T, pool *pgxpool.Pool) []messageRow {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT id, channel, user_id, recipient, status, deadline_at FROM messages ORDER BY channel, user_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []messageRow
	for rows.Next() {
		var m messageRow
		if err := rows.Scan(&m.ID, &m.Channel, &m.UserID, &m.Recipient, &m.Status, &m.Deadline); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type jobRow struct {
	MessageID uuid.UUID
	Queue     string
	Kind      string
}

func sendJobs(t *testing.T, pool *pgxpool.Pool) []jobRow {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT (args->>'message_id')::uuid, queue, kind FROM river_job ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []jobRow
	for rows.Next() {
		var j jobRow
		if err := rows.Scan(&j.MessageID, &j.Queue, &j.Kind); err != nil {
			t.Fatal(err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// requireOneJobPerMessage checks that the jobs and the messages match one
// to one, with the queue of the message's channel.
func requireOneJobPerMessage(t *testing.T, msgs []messageRow, jobs []jobRow) {
	t.Helper()
	if len(jobs) != len(msgs) {
		t.Fatalf("%d jobs for %d messages", len(jobs), len(msgs))
	}
	byID := map[uuid.UUID]messageRow{}
	for _, m := range msgs {
		byID[m.ID] = m
	}
	seen := map[uuid.UUID]bool{}
	for _, j := range jobs {
		m, ok := byID[j.MessageID]
		if !ok {
			t.Errorf("job for unknown message %s", j.MessageID)
			continue
		}
		if seen[j.MessageID] {
			t.Errorf("two jobs for message %s", j.MessageID)
		}
		seen[j.MessageID] = true
		if j.Queue != m.Channel || j.Kind != "send_message" {
			t.Errorf("job for %s message: queue %q kind %q", m.Channel, j.Queue, j.Kind)
		}
	}
}

func sameResult(a, b campaign.ApproveResult) bool {
	return a.CampaignID == b.CampaignID && a.Version == b.Version &&
		a.ApprovedAt.Equal(b.ApprovedAt) && reflect.DeepEqual(a.Messages, b.Messages)
}

// --- tests -------------------------------------------------------------------------

// Approval snapshots exactly one queued message and one River job per
// reachable recipient per channel (consent, valid address, normalised
// dedup); a repeat of the same approval inserts nothing and returns the
// same result; a stale version is a conflict and inserts nothing.
func TestApproveInsertsOneMessageAndJobPerReachableRecipient(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := readyCampaign(t, e)

	e.clock.Advance(5 * time.Minute)
	approvedAt := e.clock.Now()
	res, err := e.svc.Approve(ctx, c.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	wantCounts := map[channel.Channel]int64{channel.SMS: 1, channel.Email: 2}
	if res.CampaignID != c.ID || res.Version != 3 || !res.ApprovedAt.Equal(approvedAt) || !reflect.DeepEqual(res.Messages, wantCounts) {
		t.Fatalf("approve result %+v, want campaign %s version 3 at %s messages %v", res, c.ID, approvedAt, wantCounts)
	}

	msgs := messages(t, e.pool)
	type key struct {
		Channel   string
		UserID    int64
		Recipient string
	}
	var got []key
	for _, m := range msgs {
		got = append(got, key{m.Channel, m.UserID, m.Recipient})
		if m.Status != "queued" {
			t.Errorf("message %s is %s, want queued", m.ID, m.Status)
		}
		if !m.Deadline.Equal(approvedAt.Add(time.Hour)) {
			t.Errorf("message %s deadline %s, want approval + 1h", m.ID, m.Deadline)
		}
	}
	want := []key{
		{"email", 1, "a@example.com"},
		{"email", 5, "e@example.com"},
		{"sms", 1, "+905551110001"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages\n got %v\nwant %v", got, want)
	}
	requireOneJobPerMessage(t, msgs, sendJobs(t, e.pool))

	// The same approval again: same result, nothing new.
	e.clock.Advance(time.Minute)
	again, err := e.svc.Approve(ctx, c.ID, 3)
	if err != nil {
		t.Fatalf("repeat approval: %v", err)
	}
	if !sameResult(res, again) {
		t.Errorf("repeat approval returned %+v, want %+v", again, res)
	}
	// An older version: a conflict.
	_, err = e.svc.Approve(ctx, c.ID, 2)
	if !errors.Is(err, campaign.ErrVersionConflict) {
		t.Fatalf("approve version 2 after version 3: %v, want ErrVersionConflict", err)
	}
	if want := "the campaign changed since you reviewed it (you reviewed version 2, it is now version 3)"; err.Error() != want {
		t.Errorf("conflict message %q, want %q", err.Error(), want)
	}
	if n := len(messages(t, e.pool)); n != 3 {
		t.Errorf("%d messages after repeat and stale approvals, want 3", n)
	}
	requireOneJobPerMessage(t, msgs, sendJobs(t, e.pool))

	got2, err := e.svc.Get(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.Status != campaign.StatusSending || got2.ApprovedVersion == nil || *got2.ApprovedVersion != 3 {
		t.Errorf("after approval: status %s approved_version %v", got2.Status, got2.ApprovedVersion)
	}
	if _, err := e.svc.GenerateSegment(ctx, c.ID); !errors.Is(err, campaign.ErrNotEditable) {
		t.Errorf("segment generation after approval: %v, want ErrNotEditable", err)
	}
	if _, err := e.svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {}); !errors.Is(err, campaign.ErrNotEditable) {
		t.Errorf("content generation after approval: %v, want ErrNotEditable", err)
	}

	snap, err := e.svc.Progress(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantChannels := []campaign.ChannelProgress{
		{Channel: channel.SMS, Total: 1, Queued: 1},
		{Channel: channel.Email, Total: 2, Queued: 2},
	}
	if snap.Status != campaign.StatusSending || !reflect.DeepEqual(snap.Channels, wantChannels) || len(snap.RecentErrors) != 0 {
		t.Errorf("progress after approval: %+v", snap)
	}
}

// 20 concurrent approvals of the same version (real goroutines released
// together): every caller gets the same result, and the database holds one
// audience and one River job per message, whatever the callers return.
func TestConcurrentApprovalsSnapshotOnce(t *testing.T) {
	e := newEnv(t)
	c := readyCampaign(t, e)

	const n = 20
	results := make([]campaign.ApproveResult, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = e.svc.Approve(context.Background(), c.ID, 3)
		}()
	}
	close(start)
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("approval %d: %v", i, errs[i])
		}
		if !sameResult(results[0], results[i]) {
			t.Errorf("approval %d returned %+v, approval 0 %+v", i, results[i], results[0])
		}
	}

	// What matters is stored: one row per (channel, recipient), one job per row.
	var rows, distinct, jobs int
	err := e.pool.QueryRow(context.Background(), `
		SELECT count(*), count(DISTINCT (campaign_id, channel, recipient)), (SELECT count(*) FROM river_job)
		FROM messages`).Scan(&rows, &distinct, &jobs)
	if err != nil {
		t.Fatal(err)
	}
	if rows != 3 || distinct != 3 || jobs != 3 {
		t.Fatalf("after %d concurrent approvals: %d messages (%d distinct), %d jobs; want 3, 3, 3", n, rows, distinct, jobs)
	}
	msgs := messages(t, e.pool)
	requireOneJobPerMessage(t, msgs, sendJobs(t, e.pool))
}

func TestApproveRejectsUnreadyStaleAndUnknownCampaigns(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c, err := e.svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if c, err = e.svc.GenerateSegment(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if c.Status != campaign.StatusDraft || c.Version != 2 {
		t.Fatalf("after segment: status %s version %d, want draft 2", c.Status, c.Version)
	}
	if _, err := e.svc.Approve(ctx, c.ID, 2); !errors.Is(err, campaign.ErrNotReady) {
		t.Errorf("approve without copy: %v, want ErrNotReady", err)
	}
	if _, err := e.svc.Approve(ctx, c.ID, 1); !errors.Is(err, campaign.ErrVersionConflict) {
		t.Errorf("approve an old draft version: %v, want ErrVersionConflict", err)
	}
	if _, err := e.svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Approve(ctx, c.ID, 2); !errors.Is(err, campaign.ErrVersionConflict) {
		t.Errorf("approve version 2 of a ready version 3: %v, want ErrVersionConflict", err)
	}
	if _, err := e.svc.Approve(ctx, uuid.New(), 1); !errors.Is(err, campaign.ErrNotFound) {
		t.Errorf("approve an unknown campaign: %v, want ErrNotFound", err)
	}
	if n := len(messages(t, e.pool)); n != 0 {
		t.Errorf("%d messages after rejected approvals, want 0", n)
	}
	if n := len(sendJobs(t, e.pool)); n != 0 {
		t.Errorf("%d jobs after rejected approvals, want 0", n)
	}
}

func TestGenerateContentStreamsAndStoresCopy(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c, err := e.svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {}); !errors.Is(err, campaign.ErrNoValidSegment) {
		t.Fatalf("copy before a segment: %v, want ErrNoValidSegment", err)
	}
	if _, err := e.svc.GenerateSegment(ctx, c.ID); err != nil {
		t.Fatal(err)
	}

	var streamed []generation.ContentEvent
	c, err = e.svc.GenerateContent(ctx, c.ID, func(ev generation.ContentEvent) { streamed = append(streamed, ev) })
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(streamed, e.gen.events) {
		t.Errorf("streamed events\n got %+v\nwant %+v", streamed, e.gen.events)
	}
	if c.Content == nil || *c.Content != e.gen.copy {
		t.Errorf("stored copy %+v, want %+v", c.Content, e.gen.copy)
	}
	if c.Status != campaign.StatusReady || c.Version != 3 || c.CopyIsStale() {
		t.Errorf("after copy: status %s version %d stale %v", c.Status, c.Version, c.CopyIsStale())
	}
	if c.Segment == nil || c.Segment.RuleText != "City is one of İstanbul" || c.Segment.Counts != fakeCounts {
		t.Errorf("segment after copy: %+v", c.Segment)
	}
	if len(e.gen.requests) != 1 {
		t.Fatalf("%d content requests, want 1", len(e.gen.requests))
	}
	req := e.gen.requests[0]
	wantLengths := content.PlaceholderLengths{"first_name": 6, "last_name": 7, "city": 8}
	if req.CampaignID != c.ID || req.Brief != brief || req.RuleText != "City is one of İstanbul" || !reflect.DeepEqual(req.Lengths, wantLengths) {
		t.Errorf("content request %+v", req)
	}

	// A new segment after the copy leaves the campaign ready, with stale copy.
	c, err = e.svc.GenerateSegment(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != campaign.StatusReady || c.Version != 4 {
		t.Errorf("segment after copy: status %s version %d, want ready 4", c.Status, c.Version)
	}
}

func TestCreateValidatesAndSanitisesTheBrief(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	for name, tc := range map[string]struct {
		brief string
		code  string
	}{
		"empty":         {"", validation.CodeRequired},
		"only controls": {" \x00\x07\r ", validation.CodeRequired},
		"too long":      {strings.Repeat("ş", campaign.MaxBriefLength+1), validation.CodeTooLong},
	} {
		_, err := e.svc.Create(ctx, tc.brief)
		var verrs validation.Errors
		if !errors.As(err, &verrs) || len(verrs) != 1 || verrs[0].Path != "brief" || verrs[0].Code != tc.code {
			t.Errorf("%s: %v, want one %s error on brief", name, err, tc.code)
		}
	}

	// The limit counts code points, not bytes: 2000 two-byte letters fit.
	if _, err := e.svc.Create(ctx, strings.Repeat("ş", campaign.MaxBriefLength)); err != nil {
		t.Errorf("a brief of exactly %d code points: %v", campaign.MaxBriefLength, err)
	}

	c, err := e.svc.Create(ctx, "  Hello\x00 world\r\nnext\tline\x1b  ")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Hello world\nnext\tline"; c.Brief != want {
		t.Errorf("brief %q, want %q", c.Brief, want)
	}
	if c.Status != campaign.StatusDraft || c.Version != 1 || c.Segment != nil || c.Content != nil || !c.CreatedAt.Equal(t0) {
		t.Errorf("new campaign %+v", c)
	}

	// Invisible characters that could smuggle instructions are stripped;
	// a zero-width joiner (needed by emoji) and Turkish letters stay.
	c2, err := e.svc.Create(ctx, "a\u200bb\u202ec\U000E0041d\ufeffe 👩\u200d💻 İş")
	if err != nil {
		t.Fatal(err)
	}
	if want := "abcde 👩\u200d💻 İş"; c2.Brief != want {
		t.Errorf("brief %q, want %q", c2.Brief, want)
	}

	got, err := e.svc.Get(ctx, c.ID)
	if err != nil || got.Brief != c.Brief {
		t.Errorf("get: %+v, %v", got, err)
	}
	if _, err := e.svc.Get(ctx, uuid.New()); !errors.Is(err, campaign.ErrNotFound) || err.Error() != "campaign not found" {
		t.Errorf("get unknown: %v, want %q", err, "campaign not found")
	}
	list, err := e.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Errorf("list has %d campaigns, want 3", len(list))
	}
}
