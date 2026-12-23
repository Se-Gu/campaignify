package segment_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

func ptr[T any](v T) *T { return &v }

// sampleRule is the case's sample brief: İstanbul, added to cart in the
// last 30 days, no purchase in the last 30 days (architecture §7.1).
func sampleRule() segment.Rule {
	return segment.Rule{
		SegmentName:    "İstanbul sepeti terk edenler",
		GroupsOperator: segment.And,
		Groups: []segment.Group{{
			Operator: segment.And,
			Conditions: []segment.Condition{
				{Type: segment.TypeAttributeText, Attribute: "city", Operator: segment.OpIs, Values: []string{"İstanbul"}},
				{Type: segment.TypeEvent, Event: "item_added_to_cart", CountOperator: segment.OpGte, Count: ptr(1), InTheLastDays: ptr(30)},
				{Type: segment.TypeEvent, Event: "purchase", CountOperator: segment.OpEq, Count: ptr(0), InTheLastDays: ptr(30)},
			},
		}},
		Assumptions: []string{},
		Unsupported: []string{},
	}
}

var now = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func TestSampleRuleValidatesAndDescribes(t *testing.T) {
	e := segment.NewEngine()
	if errs := e.Validate(sampleRule()); len(errs) > 0 {
		t.Fatalf("sample rule is invalid: %v", errs)
	}
	// The same text as contracts/fixtures/http/campaign-segment.json.
	want := "City is one of İstanbul AND Added to cart at least 1 time in the last 30 days AND Purchased exactly 0 times in the last 30 days"
	if got := e.Describe(sampleRule()); got != want {
		t.Errorf("Describe:\n got %q\nwant %q", got, want)
	}
}

// Every value of the rule reaches Postgres as a bind parameter; none is
// spliced into the SQL text.
func TestSampleRuleCompilesToBindParametersOnly(t *testing.T) {
	e := segment.NewEngine()
	for _, ch := range channel.All() {
		q, err := e.Audience(sampleRule(), ch, now)
		if err != nil {
			t.Fatalf("%s: %v", ch, err)
		}
		for _, v := range []string{"İstanbul", "Istanbul", "item_added_to_cart", "purchase", "2026", "30 day"} {
			if strings.Contains(q.SQL, v) {
				t.Errorf("%s: SQL text contains the rule value %q:\n%s", ch, v, q.SQL)
			}
		}
		if !containsArg(q.Args, []string{"İstanbul"}) || !containsArg(q.Args, "item_added_to_cart") || !containsArg(q.Args, "purchase") {
			t.Errorf("%s: rule values missing from the bind arguments: %#v", ch, q.Args)
		}
		if !containsArg(q.Args, now) || !containsArg(q.Args, now.Add(-30*24*time.Hour)) {
			t.Errorf("%s: window bounds missing from the bind arguments: %#v", ch, q.Args)
		}
		// Placeholders are numbered $1..$len(Args), so callers can append theirs.
		if !strings.Contains(q.SQL, fmt.Sprintf("$%d", len(q.Args))) || strings.Contains(q.SQL, fmt.Sprintf("$%d", len(q.Args)+1)) {
			t.Errorf("%s: placeholders do not match %d args:\n%s", ch, len(q.Args), q.SQL)
		}
	}
}

// A value that is not in the reference data never reaches the compiler,
// even when the caller skips Decode/Validate.
func TestCompilerRefusesAnInvalidRule(t *testing.T) {
	r := sampleRule()
	r.Groups[0].Conditions[0].Values = []string{"İstanbul'; DROP TABLE users; --"}
	if _, err := segment.NewEngine().Audience(r, channel.SMS, now); err == nil {
		t.Fatal("Audience compiled a rule with an unknown city")
	}
}

func containsArg(args []any, want any) bool {
	for _, a := range args {
		if reflect.DeepEqual(a, want) {
			return true
		}
	}
	return false
}

type user struct {
	id                   int64
	firstName            string
	city                 string
	gdpr, smsIn, emailIn bool
	phone, email         *string
}

type event struct {
	userID int64
	name   string
	ago    time.Duration
}

func seedTiny(t *testing.T, db *pgxpool.Pool, users []user, events []event) {
	t.Helper()
	ctx := context.Background()
	for _, u := range users {
		_, err := db.Exec(ctx, `INSERT INTO users
			(id, first_name, last_name, email, phone_number, city, country, language, gender, gdpr_optin, sms_optin, email_optin)
			VALUES ($1, $2, 'X', $3, $4, $5, 'TR', 'tr', 'female', $6, $7, $8)`,
			u.id, u.firstName, u.email, u.phone, u.city, u.gdpr, u.smsIn, u.emailIn)
		if err != nil {
			t.Fatalf("insert user %d: %v", u.id, err)
		}
	}
	for _, e := range events {
		if _, err := db.Exec(ctx, `INSERT INTO events (user_id, name, occurred_at) VALUES ($1, $2, $3)`,
			e.userID, e.name, now.Add(-e.ago)); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
}

// The tiny dataset exercises each bucket of Counts once, with the expected
// numbers worked out by hand.
func TestSampleRuleCountsOnTinyDataset(t *testing.T) {
	db := testenv.DB(t)
	ctx := context.Background()
	day := 24 * time.Hour
	phone1, mail1 := "+905321111111", "a@example.com"
	seedTiny(t, db, []user{
		// 1: matches; reachable on both channels.
		{id: 1, firstName: "Ali", city: "İstanbul", gdpr: true, smsIn: true, emailIn: true, phone: &phone1, email: &mail1},
		// 2: purchased inside the window: not matched.
		{id: 2, firstName: "Bora", city: "İstanbul", gdpr: true, smsIn: true, emailIn: true, phone: ptr("+905322222222"), email: ptr("b@example.com")},
		// 3: cart only outside the window: not matched.
		{id: 3, firstName: "Cem", city: "İstanbul", gdpr: true, smsIn: true, emailIn: true, phone: ptr("+905323333333"), email: ptr("c3@example.com")},
		// 4: another city: not matched.
		{id: 4, firstName: "Duru", city: "Ankara", gdpr: true, smsIn: true, emailIn: true, phone: ptr("+905324444444"), email: ptr("d@example.com")},
		// 5: matches (old purchase is outside the window); GDPR off: no consent on both.
		{id: 5, firstName: "Bartholomew", city: "İstanbul", gdpr: false, smsIn: true, emailIn: true, phone: ptr("+905325555555"), email: ptr("e@example.com")},
		// 6: matches; SMS opt-out; malformed email.
		{id: 6, firstName: "Fatma", city: "İstanbul", gdpr: true, smsIn: false, emailIn: true, phone: ptr("+905326666666"), email: ptr("bad-email")},
		// 7: matches; same phone and mailbox as user 1, written differently: duplicates.
		{id: 7, firstName: "Ayşegül", city: "İstanbul", gdpr: true, smsIn: true, emailIn: true, phone: ptr(" +905321111111 "), email: ptr("  A@Example.com")},
		// 8: matches; no phone at all (NULL): invalid SMS address; email reachable.
		{id: 8, firstName: "Can", city: "İstanbul", gdpr: true, smsIn: true, emailIn: true, phone: nil, email: ptr("c@example.com")},
	}, []event{
		{1, "item_added_to_cart", 2 * day},
		{1, "product_detail_page_view", 2 * day},
		{2, "item_added_to_cart", 5 * day},
		{2, "purchase", 3 * day},
		{3, "item_added_to_cart", 40 * day},
		{4, "item_added_to_cart", 1 * day},
		{5, "item_added_to_cart", 1 * day},
		{5, "purchase", 40 * day},
		{6, "item_added_to_cart", 10 * day},
		{7, "item_added_to_cart", 3 * day},
		{7, "item_added_to_cart", 4 * day},
		{8, "item_added_to_cart", 29 * day},
	})

	e := segment.NewEngine()
	got, err := e.Count(ctx, db, sampleRule(), now)
	if err != nil {
		t.Fatal(err)
	}
	want := segment.Counts{
		Matched: 5, // users 1, 5, 6, 7, 8
		SMS:     segment.ChannelCounts{Reachable: 1, NoConsent: 2, InvalidAddress: 1, DuplicateAddress: 1},
		Email:   segment.ChannelCounts{Reachable: 2, NoConsent: 1, InvalidAddress: 1, DuplicateAddress: 1},
	}
	if got != want {
		t.Fatalf("Count:\n got %+v\nwant %+v", got, want)
	}

	// The audience is exactly what Count calls reachable; the lowest user_id
	// wins a shared address.
	wantAudience := map[channel.Channel][][2]any{
		channel.SMS:   {{int64(1), "+905321111111"}},
		channel.Email: {{int64(1), "a@example.com"}, {int64(8), "c@example.com"}},
	}
	for _, ch := range channel.All() {
		q, err := e.Audience(sampleRule(), ch, now)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(ctx, "SELECT user_id, recipient FROM ("+q.SQL+") a ORDER BY user_id", q.Args...)
		if err != nil {
			t.Fatalf("%s: %v", ch, err)
		}
		var gotRows [][2]any
		for rows.Next() {
			var id int64
			var rcpt string
			if err := rows.Scan(&id, &rcpt); err != nil {
				t.Fatal(err)
			}
			gotRows = append(gotRows, [2]any{id, rcpt})
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotRows, wantAudience[ch]) {
			t.Errorf("%s audience:\n got %v\nwant %v", ch, gotRows, wantAudience[ch])
		}
	}

	// Longest values among users reachable on any channel (1, 7, 8), in code
	// points: "Ayşegül" is 7, not its 9 bytes; user 5's long name is excluded.
	lengths, err := e.PlaceholderMaxLengths(ctx, db, sampleRule(), now)
	if err != nil {
		t.Fatal(err)
	}
	wantLengths := map[string]int{"first_name": 7, "last_name": 1, "city": 8}
	if !reflect.DeepEqual(lengths, wantLengths) {
		t.Errorf("PlaceholderMaxLengths = %v, want %v", lengths, wantLengths)
	}
}
