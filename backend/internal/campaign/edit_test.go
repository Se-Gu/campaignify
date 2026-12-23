package campaign_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Wave 4 tests: human edits, preview, consent and the hardened approval.
// They run the real segment and content engines against real Postgres, so
// the validators, the audience SQL and the counters are the ones that ship.

// realEnv is newEnv with the real segment engine. The seeded users and the
// scripted generator (rule: city is İstanbul) are newEnv's.
func realEnv(t *testing.T) env {
	t.Helper()
	e := newEnv(t)
	e.svc = serviceOver(t, e, e.gen, segment.NewEngine())
	return e
}

const ankaraRule = `{"segment_name":"Ankara","groups_operator":"and","groups":[{"operator":"and","conditions":[` +
	`{"type":"attribute_text","attribute":"city","operator":"is","values":["Ankara"]}]}]}`

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ptr[T any](v T) *T { return &v }

// requireFieldErrors checks that err is a set of validation errors holding
// each wanted (path, code) pair. An empty path matches any path.
func requireFieldErrors(t *testing.T, what string, err error, want ...[2]string) {
	t.Helper()
	var verrs validation.Errors
	if !errors.As(err, &verrs) || len(verrs) == 0 {
		t.Fatalf("%s: got %v, want validation errors", what, err)
	}
	for _, w := range want {
		found := false
		for _, fe := range verrs {
			if (w[0] == "" || fe.Path == w[0]) && fe.Code == w[1] {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no %q error at %q in %v", what, w[1], w[0], verrs)
		}
	}
}

// requireUnchanged checks that a rejected edit left the campaign as it was.
func requireUnchanged(t *testing.T, e env, before campaign.Campaign) {
	t.Helper()
	after, err := e.svc.Get(context.Background(), before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Version != before.Version || after.Status != before.Status ||
		after.Segment.RuleText != before.Segment.RuleText || *after.Content != *before.Content {
		t.Errorf("a rejected edit changed the campaign: version %d→%d, status %s→%s",
			before.Version, after.Version, before.Status, after.Status)
	}
}

func approvedVersion(t *testing.T, e env, id uuid.UUID) (status string, version *int) {
	t.Helper()
	err := e.pool.QueryRow(context.Background(),
		`SELECT status, approved_version FROM campaigns WHERE id = $1`, id).Scan(&status, &version)
	if err != nil {
		t.Fatal(err)
	}
	return status, version
}

// --- PUT segment ----------------------------------------------------------------------

// An invalid rule is rejected with a specific error per problem, and the
// campaign does not change (version, rule, copy).
func TestUpdateSegmentRejectsInvalidRulesWithFieldErrors(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	c := readyCampaign(t, e)

	for _, tc := range []struct {
		name string
		body string
		want [][2]string
	}{
		{"unknown city and a window out of range",
			`{"segment_name":"x","groups_operator":"and","groups":[{"operator":"and","conditions":[` +
				`{"type":"attribute_text","attribute":"city","operator":"is","values":["Istanbul"]},` +
				`{"type":"event","event":"purchase","count_operator":"eq","count":0,"in_the_last_days":400}]}]}`,
			[][2]string{
				{"groups[0].conditions[0].values[0]", segment.CodeUnknownValue},
				{"groups[0].conditions[1].in_the_last_days", segment.CodeOutOfRange},
			}},
		{"a field the schema does not define (SQL smuggling)",
			`{"segment_name":"x","groups_operator":"and","where":"1=1","groups":[{"operator":"and","conditions":[` +
				`{"type":"attribute_text","attribute":"city","operator":"is","values":["Ankara"]}]}]}`,
			[][2]string{{"", validation.CodeUnknownField}}},
		{"a consent field is not part of the rule",
			`{"segment_name":"x","groups_operator":"and","groups":[{"operator":"and","conditions":[` +
				`{"type":"attribute_text","attribute":"sms_optin","operator":"is","values":["false"]}]}]}`,
			[][2]string{{"groups[0].conditions[0].attribute", segment.CodeUnknownAttribute}}},
		{"no groups", `{"segment_name":"x","groups_operator":"and","groups":[]}`,
			[][2]string{{"", segment.CodeGroupCount}}},
		{"not JSON", `{"segment_name":`, [][2]string{{"", validation.CodeInvalidJSON}}},
		{"empty body", ``, [][2]string{{"", validation.CodeInvalidJSON}}},
	} {
		_, err := e.svc.UpdateSegment(ctx, c.ID, json.RawMessage(tc.body))
		requireFieldErrors(t, tc.name, err, tc.want...)
	}
	requireUnchanged(t, e, c)
}

// A valid edit goes through the same save as a generated rule: recounted,
// described by our code, version + 1, and copy written for the old rule is
// stale. Approval then needs the version the marketer reviewed.
func TestUpdateSegmentRecountsBumpsVersionAndMarksCopyStale(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	c := readyCampaign(t, e)
	if c.CopyIsStale() {
		t.Fatal("freshly generated copy is stale")
	}

	c2, err := e.svc.UpdateSegment(ctx, c.ID, json.RawMessage(ankaraRule))
	if err != nil {
		t.Fatal(err)
	}
	if c2.Version != 4 || c2.Status != campaign.StatusReady {
		t.Errorf("after the edit: version %d status %s, want 4 ready", c2.Version, c2.Status)
	}
	// User 6 is the only Ankara user, reachable on both channels.
	if got := c2.Segment.Counts; got.Matched != 1 || got.SMS.Reachable != 1 || got.Email.Reachable != 1 {
		t.Errorf("counts after the edit: %+v, want matched 1, sms 1, email 1", got)
	}
	if c2.Segment.RuleText == c.Segment.RuleText || c2.Segment.Rule.SegmentName != "Ankara" {
		t.Errorf("rule_text %q (was %q), name %q", c2.Segment.RuleText, c.Segment.RuleText, c2.Segment.Rule.SegmentName)
	}
	if !c2.CopyIsStale() {
		t.Error("copy written for the İstanbul segment is not marked stale")
	}
	if c2.Segment.Rule.Assumptions == nil || c2.Segment.Rule.Unsupported == nil {
		t.Error("omitted assumptions and unsupported must come back as empty lists")
	}
	sums, err := e.svc.List(ctx)
	if err != nil || len(sums) != 1 || sums[0].SegmentName != "Ankara" {
		t.Errorf("list after the edit: %+v, %v", sums, err)
	}

	// The marketer reviewed version 3; the segment changed since: 409, and
	// nothing was enqueued.
	_, err = e.svc.Approve(ctx, c.ID, 3)
	if !errors.Is(err, campaign.ErrVersionConflict) {
		t.Fatalf("approve the pre-edit version: %v, want ErrVersionConflict", err)
	}
	if n := len(messages(t, e.pool)) + len(sendJobs(t, e.pool)); n != 0 {
		t.Fatalf("%d rows after a stale approval, want 0", n)
	}
	res, err := e.svc.Approve(ctx, c.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages[channel.SMS] != 1 || res.Messages[channel.Email] != 1 {
		t.Errorf("approved messages %v, want one per channel (user 6)", res.Messages)
	}
	for _, m := range messages(t, e.pool) {
		if m.UserID != 6 {
			t.Errorf("message for user %d, want only the Ankara user 6", m.UserID)
		}
	}
}

// A campaign with a segment but no copy stays a draft after a segment edit.
func TestUpdateSegmentOnADraftStaysADraft(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	c, err := e.svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	c, err = e.svc.UpdateSegment(ctx, c.ID, json.RawMessage(ankaraRule))
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != campaign.StatusDraft || c.Version != 2 || c.Content != nil || c.CopyIsStale() {
		t.Errorf("draft after a segment edit: status %s version %d content %v stale %v", c.Status, c.Version, c.Content, c.CopyIsStale())
	}
}

// --- PUT content ------------------------------------------------------------------------

// Edited copy goes through the content validator with the audience's
// worst-case lengths: a template well under 160 characters is rejected when
// the longest real first name fills each placeholder, and every problem is
// reported at once. A copy at exactly the limit passes.
func TestUpdateContentRejectsInvalidCopyWithFieldErrors(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	// A reachable user with a 22-code-point first name sets the worst case.
	_, err := e.pool.Exec(ctx, `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		                   gdpr_optin, sms_optin, email_optin)
		VALUES (9, 'Bartholomew-Maximilian', 'Long', 'b@example.com', '+905551110009', 'İstanbul', 'TR', 'tr', 'male', true, true, true)`)
	if err != nil {
		t.Fatal(err)
	}
	c := readyCampaign(t, e)
	if got := c.Segment.PlaceholderLengths["first_name"]; got != 22 {
		t.Fatalf("longest first name = %d, want 22", got)
	}
	valid := content.Content{SMS: "Merhaba", EmailSubject: "Konu", EmailBody: "Gövde"}

	eight := strings.TrimSpace(strings.Repeat("{{first_name}} ", 8)) // 119 characters; 183 in the worst case
	if n := utf8.RuneCountInString(eight); n >= content.MaxSMS {
		t.Fatalf("test template is %d characters; it must fit on its own", n)
	}
	for _, tc := range []struct {
		name string
		body json.RawMessage
		want [][2]string
		msg  string // a fragment the message must carry
	}{
		{"too long only in the worst case",
			mustJSON(t, content.Content{SMS: eight, EmailSubject: "Konu", EmailBody: "Gövde"}),
			[][2]string{{"sms", validation.CodeTooLong}}, "183"},
		{"unknown placeholder",
			mustJSON(t, content.Content{SMS: "Merhaba", EmailSubject: "{{email}}", EmailBody: "Gövde"}),
			[][2]string{{"email_subject", content.CodeUnknownPlaceholder}}, ""},
		{"url off the allowlist",
			mustJSON(t, content.Content{SMS: "Merhaba", EmailSubject: "Konu", EmailBody: "Bak: https://evil.example/x"}),
			[][2]string{{"email_body", content.CodeURLNotAllowed}}, ""},
		{"empty sms",
			mustJSON(t, content.Content{SMS: "", EmailSubject: "Konu", EmailBody: "Gövde"}),
			[][2]string{{"sms", validation.CodeRequired}}, ""},
		{"newline in the subject",
			mustJSON(t, content.Content{SMS: "Merhaba", EmailSubject: "a\nb", EmailBody: "Gövde"}),
			[][2]string{{"email_subject", content.CodeNewlineInSubject}}, ""},
		{"unknown field",
			json.RawMessage(`{"sms":"a","email_subject":"b","email_body":"c","html":"<b>"}`),
			[][2]string{{"", validation.CodeUnknownField}}, ""},
		{"not JSON", json.RawMessage(`[`), [][2]string{{"", validation.CodeInvalidJSON}}, ""},
		{"every field wrong at once",
			mustJSON(t, content.Content{SMS: eight, EmailSubject: "{{email}}", EmailBody: "https://evil.example"}),
			[][2]string{
				{"sms", validation.CodeTooLong},
				{"email_subject", content.CodeUnknownPlaceholder},
				{"email_body", content.CodeURLNotAllowed},
			}, ""},
	} {
		_, err := e.svc.UpdateContent(ctx, c.ID, tc.body)
		requireFieldErrors(t, tc.name, err, tc.want...)
		if tc.msg != "" && !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: %q does not mention %q", tc.name, err, tc.msg)
		}
	}
	requireUnchanged(t, e, c)

	// Seven placeholders: 7×22 + 6 spaces = 160 in the worst case, the limit.
	atLimit := content.Content{SMS: strings.TrimSpace(strings.Repeat("{{first_name}} ", 7)), EmailSubject: valid.EmailSubject, EmailBody: valid.EmailBody}
	c2, err := e.svc.UpdateContent(ctx, c.ID, mustJSON(t, atLimit))
	if err != nil {
		t.Fatalf("a copy of exactly 160 characters in the worst case: %v", err)
	}
	if c2.Version != 4 || c2.Status != campaign.StatusReady || *c2.Content != atLimit {
		t.Errorf("after a valid edit: version %d status %s content %+v", c2.Version, c2.Status, c2.Content)
	}
}

// Editing the copy after a segment change clears the stale warning (the
// marketer has seen the new audience); regenerating is still offered by the
// UI while it shows. The edit bumps the version, so an approval of the
// version before the edit is a 409.
func TestUpdateContentClearsStaleCopyAndBumpsVersion(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	c := readyCampaign(t, e)
	c, err := e.svc.UpdateSegment(ctx, c.ID, json.RawMessage(ankaraRule))
	if err != nil {
		t.Fatal(err)
	}
	if !c.CopyIsStale() {
		t.Fatal("copy is not stale after a segment edit")
	}
	edited := content.Content{SMS: "Ankara'dan {{first_name|selam}}", EmailSubject: "Ankara", EmailBody: "Merhaba {{first_name}}"}
	c2, err := e.svc.UpdateContent(ctx, c.ID, mustJSON(t, edited))
	if err != nil {
		t.Fatal(err)
	}
	if c2.Version != c.Version+1 || c2.CopyIsStale() || *c2.Content != edited {
		t.Errorf("after the copy edit: version %d stale %v content %+v", c2.Version, c2.CopyIsStale(), c2.Content)
	}
	if _, err := e.svc.Approve(ctx, c.ID, c.Version); !errors.Is(err, campaign.ErrVersionConflict) {
		t.Errorf("approve the version before the copy edit: %v, want ErrVersionConflict", err)
	}
}

// A copy edit needs a valid segment, and neither edit works after approval.
func TestEditsNeedAnEditableCampaign(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	body := mustJSON(t, content.Content{SMS: "a", EmailSubject: "b", EmailBody: "c"})

	fresh, err := e.svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.UpdateContent(ctx, fresh.ID, body); !errors.Is(err, campaign.ErrNoValidSegment) {
		t.Errorf("copy edit without a segment: %v, want ErrNoValidSegment", err)
	}
	for name, err := range map[string]error{
		"segment": func() error { _, err := e.svc.UpdateSegment(ctx, uuid.New(), json.RawMessage(ankaraRule)); return err }(),
		"content": func() error { _, err := e.svc.UpdateContent(ctx, uuid.New(), body); return err }(),
	} {
		if !errors.Is(err, campaign.ErrNotFound) {
			t.Errorf("%s edit of an unknown campaign: %v, want ErrNotFound", name, err)
		}
	}

	c := readyCampaign(t, e)
	if _, err := e.svc.Approve(ctx, c.ID, c.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.UpdateSegment(ctx, c.ID, json.RawMessage(ankaraRule)); !errors.Is(err, campaign.ErrNotEditable) {
		t.Errorf("segment edit after approval: %v, want ErrNotEditable", err)
	}
	if _, err := e.svc.UpdateContent(ctx, c.ID, body); !errors.Is(err, campaign.ErrNotEditable) {
		t.Errorf("copy edit after approval: %v, want ErrNotEditable", err)
	}
	// An invalid body after approval is still "not editable", not a field error.
	if _, err := e.svc.UpdateSegment(ctx, c.ID, json.RawMessage(`{`)); !errors.Is(err, campaign.ErrNotEditable) {
		t.Errorf("invalid segment edit after approval: %v, want ErrNotEditable", err)
	}
}

// --- approve --------------------------------------------------------------------------------

// Approval re-checks the copy against the audience as it is now. A user with
// a long name gaining consent after the copy was saved can push the worst
// case over the limit: the approval is refused (not_ready) and rolled back,
// and once the copy is fixed it goes through.
func TestApproveRefusesCopyThatNoLongerFitsTheAudience(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	_, err := e.pool.Exec(ctx, `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender)
		VALUES (9, 'Bartholomew-Maximilian', 'Long', 'b@example.com', '+905551110009', 'İstanbul', 'TR', 'tr', 'male')`)
	if err != nil {
		t.Fatal(err)
	}
	c := readyCampaign(t, e)
	eight := content.Content{SMS: strings.TrimSpace(strings.Repeat("{{first_name}} ", 8)), EmailSubject: "Konu", EmailBody: "Gövde"}
	c, err = e.svc.UpdateContent(ctx, c.ID, mustJSON(t, eight)) // worst case 8×4+7 = 39 today
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.SetConsent(ctx, 9, campaign.ConsentPatch{GDPR: ptr(true), SMS: ptr(true), Email: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Approve(ctx, c.ID, c.Version)
	if !errors.Is(err, campaign.ErrNotReady) || !strings.Contains(err.Error(), "sms") {
		t.Fatalf("approve a copy that no longer fits: %v, want ErrNotReady naming the sms field", err)
	}
	if status, av := approvedVersion(t, e, c.ID); status != "ready" || av != nil {
		t.Errorf("after the refused approval: status %s approved_version %v, want ready and none", status, av)
	}
	if n := len(messages(t, e.pool)) + len(sendJobs(t, e.pool)); n != 0 {
		t.Fatalf("%d messages and jobs after a refused approval, want 0", n)
	}

	fixed, err := e.svc.UpdateContent(ctx, c.ID, mustJSON(t, content.Content{SMS: "{{first_name|Merhaba}}", EmailSubject: "Konu", EmailBody: "Gövde"}))
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Approve(ctx, c.ID, fixed.Version)
	if err != nil {
		t.Fatal(err)
	}
	// Users 1 and 9 on SMS; 1, 5 and 9 on email.
	if res.Messages[channel.SMS] != 2 || res.Messages[channel.Email] != 3 {
		t.Errorf("approved messages %v, want sms 2, email 3", res.Messages)
	}
}

// Everything approval writes is one transaction. A failure after the
// messages were inserted (here: the job insert, forced by a trigger on
// river_job) leaves no messages, no jobs and an unapproved campaign; the
// same approval then succeeds from scratch.
func TestApproveFailureAfterMessageInsertRollsBackMessagesAndJobs(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	c := readyCampaign(t, e)

	_, err := e.pool.Exec(ctx, `
		CREATE FUNCTION fail_job_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected failure after the message insert'; END $$;
		CREATE TRIGGER fail_job_insert BEFORE INSERT ON river_job
		FOR EACH ROW EXECUTE FUNCTION fail_job_insert()`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Approve(ctx, c.ID, c.Version)
	if err == nil {
		t.Fatal("approval succeeded although inserting its jobs failed")
	}
	if errors.Is(err, campaign.ErrVersionConflict) || errors.Is(err, campaign.ErrNotReady) {
		t.Fatalf("an infrastructure failure was reported as %v", err)
	}
	if n := len(messages(t, e.pool)); n != 0 {
		t.Errorf("%d messages survived a failed approval", n)
	}
	if n := len(sendJobs(t, e.pool)); n != 0 {
		t.Errorf("%d jobs survived a failed approval", n)
	}
	var approvedAt *time.Time
	var status string
	if err := e.pool.QueryRow(ctx, `SELECT status, approved_at FROM campaigns WHERE id = $1`, c.ID).Scan(&status, &approvedAt); err != nil {
		t.Fatal(err)
	}
	if status != "ready" || approvedAt != nil {
		t.Errorf("after the failed approval: status %s approved_at %v, want ready and none", status, approvedAt)
	}

	if _, err := e.pool.Exec(ctx, `DROP TRIGGER fail_job_insert ON river_job`); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Approve(ctx, c.ID, c.Version)
	if err != nil {
		t.Fatalf("approval after the fault was removed: %v", err)
	}
	if res.Messages[channel.SMS] != 1 || res.Messages[channel.Email] != 2 {
		t.Errorf("approved messages %v, want sms 1, email 2", res.Messages)
	}
	msgs := messages(t, e.pool)
	if len(msgs) != 3 {
		t.Fatalf("%d messages after the retried approval, want 3", len(msgs))
	}
	requireOneJobPerMessage(t, msgs, sendJobs(t, e.pool))
}

// Normalised recipients, deduplicated by address: two users whose phone or
// email differ only in case and surrounding spaces get one message, for the
// lower user ID, stored in normalised form. The counts the marketer saw
// report the dropped one as a duplicate, and the database itself refuses a
// second row for the same (campaign, channel, recipient).
func TestRecipientsAreNormalisedAndDeduplicated(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	_, err := e.pool.Exec(ctx, `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		                   gdpr_optin, sms_optin, email_optin) VALUES
		(7, 'Deniz', 'Aksoy', ' F@Example.COM ', ' +905551110007 ', 'İstanbul', 'TR', 'tr', 'other', true, true, true),
		(8, 'Derya', 'Aksoy', 'f@example.com',   '+905551110007',   'İstanbul', 'TR', 'tr', 'other', true, true, true)`)
	if err != nil {
		t.Fatal(err)
	}
	c := readyCampaign(t, e)
	// Rows: sms 1, 4, 7, 8 → distinct addresses 1, 7 (4 and 8 duplicate);
	// email 1, 4, 5, 7, 8 → distinct 1, 5, 7.
	if got := c.Segment.Counts; got.SMS.Reachable != 2 || got.SMS.DuplicateAddress != 2 ||
		got.Email.Reachable != 3 || got.Email.DuplicateAddress != 2 {
		t.Fatalf("counts %+v, want sms 2 (+2 duplicates), email 3 (+2 duplicates)", got)
	}
	res, err := e.svc.Approve(ctx, c.ID, c.Version)
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages[channel.SMS] != 2 || res.Messages[channel.Email] != 3 {
		t.Fatalf("approved %v, want sms 2, email 3", res.Messages)
	}
	type key struct {
		Channel   string
		UserID    int64
		Recipient string
	}
	got := map[key]bool{}
	for _, m := range messages(t, e.pool) {
		got[key{m.Channel, m.UserID, m.Recipient}] = true
	}
	want := []key{
		{"sms", 1, "+905551110001"}, {"sms", 7, "+905551110007"},
		{"email", 1, "a@example.com"}, {"email", 5, "e@example.com"}, {"email", 7, "f@example.com"},
	}
	if len(got) != len(want) {
		t.Errorf("messages %v, want %v", got, want)
	}
	for _, k := range want {
		if !got[k] {
			t.Errorf("missing message %+v; got %v", k, got)
		}
	}

	// The constraint, not the application, is the last line of defence.
	_, err = e.pool.Exec(ctx, `
		INSERT INTO messages (campaign_id, user_id, channel, recipient, deadline_at)
		VALUES ($1, 8, 'email', 'f@example.com', now())`, c.ID)
	if !store.IsUniqueViolation(err) {
		t.Errorf("a second message for the same recipient: %v, want a unique violation", err)
	}
}

// --- preview ---------------------------------------------------------------------------------

// The preview renders the stored copy for real recipients, in user ID order,
// each on the channels they are reachable on, and measures the worst case
// for the whole audience.
func TestPreviewRendersRealRecipientsAndMeasuresWorstCase(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()

	fresh, err := e.svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Preview(ctx, fresh.ID, 3); !errors.Is(err, campaign.ErrNoValidSegment) {
		t.Errorf("preview without a segment: %v, want ErrNoValidSegment", err)
	}
	if _, err := e.svc.UpdateSegment(ctx, fresh.ID, json.RawMessage(ankaraRule)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Preview(ctx, fresh.ID, 3); !errors.Is(err, campaign.ErrNotReady) {
		t.Errorf("preview without copy: %v, want ErrNotReady", err)
	}
	if _, err := e.svc.Preview(ctx, uuid.New(), 3); !errors.Is(err, campaign.ErrNotFound) {
		t.Errorf("preview of an unknown campaign: %v, want ErrNotFound", err)
	}

	c := readyCampaign(t, e)
	p, err := e.svc.Preview(ctx, c.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	// İstanbul: SMS reaches user 1 only; email reaches 1 and 5.
	if len(p.Samples) != 2 || p.Samples[0].UserID != 1 || p.Samples[1].UserID != 5 {
		t.Fatalf("samples %+v, want users 1 and 5 in ID order", p.Samples)
	}

	s1, s5 := p.Samples[0], p.Samples[1]
	if s1.Name != "Ayşe Yılmaz" || s1.City != "İstanbul" || s5.Name != "Elif Şahin" {
		t.Errorf("names/cities: %+v %+v", s1, s5)
	}
	if s1.SMS == nil || s1.SMS.Text != "Ayşe, sepetin seni bekliyor." ||
		s1.SMS.Length != utf8.RuneCountInString(s1.SMS.Text) || s1.SMS.Encoding != content.UCS2 || s1.SMS.Parts != 1 {
		t.Errorf("user 1 SMS: %+v (ş forces UCS-2 for this recipient)", s1.SMS)
	}
	wantHTML := func(name string) string {
		return `<!DOCTYPE html><html><head><meta charset="utf-8"><title>Sepetin seni bekliyor</title></head>` +
			`<body><p>Merhaba ` + name + `,</p><p>Sepetin seni bekliyor.</p></body></html>`
	}
	if s1.Email == nil || s1.Email.Subject != "Sepetin seni bekliyor" || s1.Email.SubjectLength != 21 ||
		s1.Email.Body != "Merhaba Ayşe,\n\nSepetin seni bekliyor." || s1.Email.HTML != wantHTML("Ayşe") {
		t.Errorf("user 1 email: %+v", s1.Email)
	}
	if s5.SMS != nil {
		t.Errorf("user 5 has no SMS consent but got an SMS preview: %+v", s5.SMS)
	}
	if s5.Email == nil || s5.Email.Body != "Merhaba Elif,\n\nSepetin seni bekliyor." || s5.Email.HTML != wantHTML("Elif") {
		t.Errorf("user 5 email: %+v", s5.Email)
	}

	// Worst case over the reachable audience: first names are at most 4 code
	// points, so the SMS placeholder counts as its 7-point fallback and the
	// body's as 4.
	smsLen := utf8.RuneCountInString(e.gen.copy.SMS)
	bodyLen := utf8.RuneCountInString(e.gen.copy.EmailBody)
	m := p.Measurement
	wantSMS := content.FieldMeasure{Field: content.FieldSMS, Length: smsLen, WorstCase: smsLen - len("{{first_name|Merhaba}}") + 7, Limit: 160}
	wantBody := content.FieldMeasure{Field: content.FieldEmailBody, Length: bodyLen, WorstCase: bodyLen - len("{{first_name}}") + 4, Limit: 2000}
	wantSubject := content.FieldMeasure{Field: content.FieldEmailSubject, Length: 21, WorstCase: 21, Limit: 80}
	if m.SMS != wantSMS || m.EmailBody != wantBody || m.EmailSubject != wantSubject {
		t.Errorf("measurement\n got sms %+v body %+v subject %+v\nwant sms %+v body %+v subject %+v",
			m.SMS, m.EmailBody, m.EmailSubject, wantSMS, wantBody, wantSubject)
	}
	// The template alone is GSM-7; only a real recipient's name can change that.
	if m.SMSInfo.Encoding != content.GSM7 || m.SMSInfo.Units != wantSMS.WorstCase || m.SMSInfo.Parts != 1 {
		t.Errorf("sms info %+v, want gsm7, %d units, 1 part", m.SMSInfo, wantSMS.WorstCase)
	}

	// n bounds the samples; out-of-range values are clamped to 1..10.
	for _, n := range []int{1, 0, -4} {
		p, err := e.svc.Preview(ctx, c.ID, n)
		if err != nil || len(p.Samples) != 1 || p.Samples[0].UserID != 1 {
			t.Errorf("preview n=%d: %d samples (%v), want user 1 only", n, len(p.Samples), err)
		}
	}
	if p, err := e.svc.Preview(ctx, c.ID, 1000); err != nil || len(p.Samples) != 2 {
		t.Errorf("preview n=1000: %d samples (%v), want the 2 reachable users", len(p.Samples), err)
	}
}

// --- consent ----------------------------------------------------------------------------------

// A consent change moves the counts and the preview immediately, partial
// patches keep the other fields, and consent_updated_at moves only on a
// real change.
func TestConsentChangesWhatCountsAndPreviewReport(t *testing.T) {
	e := realEnv(t)
	ctx := context.Background()
	c := readyCampaign(t, e)
	reach := func() (sms, email int64, users []int64) {
		t.Helper()
		got, err := e.svc.Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		p, err := e.svc.Preview(ctx, c.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range p.Samples {
			users = append(users, s.UserID)
		}
		return got.Segment.Counts.SMS.Reachable, got.Segment.Counts.Email.Reachable, users
	}
	if sms, email, users := reach(); sms != 1 || email != 2 || len(users) != 2 {
		t.Fatalf("before: sms %d email %d users %v, want 1, 2, [1 5]", sms, email, users)
	}

	// User 5 (email only) loses GDPR consent: gone from the email audience
	// and from the preview. Other fields stay.
	e.clock.Advance(time.Minute)
	changedAt := e.clock.Now()
	cons, err := e.svc.SetConsent(ctx, 5, campaign.ConsentPatch{GDPR: ptr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if cons.UserID != 5 || cons.GDPR || cons.SMS || !cons.Email || !cons.UpdatedAt.Equal(changedAt) {
		t.Errorf("consent after a partial patch: %+v, want user 5 gdpr=false sms=false email=true at %s", cons, changedAt)
	}
	if sms, email, users := reach(); sms != 1 || email != 1 || len(users) != 1 || users[0] != 1 {
		t.Errorf("after revoking user 5: sms %d email %d users %v, want 1, 1, [1]", sms, email, users)
	}

	// Repeating the same value is not a change: the timestamp stays.
	e.clock.Advance(time.Minute)
	again, err := e.svc.SetConsent(ctx, 5, campaign.ConsentPatch{GDPR: ptr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if !again.UpdatedAt.Equal(changedAt) {
		t.Errorf("a no-op patch moved updated_at to %s, want %s", again.UpdatedAt, changedAt)
	}
	// An empty patch changes nothing, even for a user whose consent never changed.
	if _, err := e.svc.SetConsent(ctx, 1, campaign.ConsentPatch{}); err != nil {
		t.Fatal(err)
	}
	var stamp *time.Time
	if err := e.pool.QueryRow(ctx, `SELECT consent_updated_at FROM users WHERE id = 1`).Scan(&stamp); err != nil || stamp != nil {
		t.Errorf("an empty patch set consent_updated_at to %v (%v)", stamp, err)
	}

	// User 1 revokes SMS. User 4 shares user 1's phone number and had been
	// dropped as the duplicate; with its owner of the number out, user 4 is
	// now the one reachable recipient of that number.
	if _, err := e.svc.SetConsent(ctx, 1, campaign.ConsentPatch{SMS: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	sms, email, users := reach()
	if sms != 1 || email != 1 || len(users) != 2 || users[0] != 1 || users[1] != 4 {
		t.Fatalf("after user 1 revokes SMS: sms %d email %d users %v, want 1, 1, [1 4]", sms, email, users)
	}
	p, err := e.svc.Preview(ctx, c.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if p.Samples[0].SMS != nil || p.Samples[0].Email == nil || p.Samples[1].SMS == nil || p.Samples[1].Email != nil {
		t.Errorf("channels per sample after the change: %+v", p.Samples)
	}

	// Granting works the same way, and an unknown user is not found.
	if _, err := e.svc.SetConsent(ctx, 1, campaign.ConsentPatch{SMS: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if sms, _, users := reach(); sms != 1 || len(users) != 1 || users[0] != 1 {
		t.Errorf("after user 1 grants SMS again: sms %d users %v, want 1, [1]", sms, users)
	}
	if _, err := e.svc.SetConsent(ctx, 424242, campaign.ConsentPatch{GDPR: ptr(true)}); !errors.Is(err, campaign.ErrNotFound) || err.Error() != "user not found" {
		t.Errorf("consent of an unknown user: %v, want %q", err, "user not found")
	}
}
