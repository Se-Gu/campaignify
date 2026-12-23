package seed_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/seed"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

var anchor = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// Small enough to keep the database tests fast, large enough to hold every
// scripted user and a few hundred random ones.
var cfg = platform.SeedConfig{Users: 300, Seed: 42}

// fingerprint hashes every seeded row, so two databases (or two moments)
// can be compared exactly. Events are ordered by every column but the
// generated id, which depends on insertion order only.
func fingerprint(t *testing.T, db *pgxpool.Pool) (users, events string, nUsers, nEvents int) {
	t.Helper()
	ctx := context.Background()
	err := db.QueryRow(ctx, `SELECT coalesce(md5(string_agg(u::text, '|' ORDER BY u.id)), ''), count(*) FROM users u`).Scan(&users, &nUsers)
	if err != nil {
		t.Fatal(err)
	}
	err = db.QueryRow(ctx, `SELECT coalesce(md5(string_agg(
			(e.user_id, e.name, e.occurred_at, e.product_id, e.unit_sale_price, e.quantity)::text, '|'
			ORDER BY e.user_id, e.occurred_at, e.name, e.product_id, e.unit_sale_price, e.quantity)), ''), count(*) FROM events e`).Scan(&events, &nEvents)
	if err != nil {
		t.Fatal(err)
	}
	return users, events, nUsers, nEvents
}

func mustRun(t *testing.T, db *pgxpool.Pool, at time.Time) seed.Result {
	t.Helper()
	res, err := seed.Run(context.Background(), db, cfg, at)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// sampleRule is the mock LLM's rule for the case's sample brief: İstanbul,
// added to cart in the last 30 days, no purchase in the last 30 days.
func sampleRule() segment.Rule {
	thirty, one, zero := 30, 1, 0
	return segment.Rule{
		SegmentName: "sample", GroupsOperator: segment.And,
		Groups: []segment.Group{{Operator: segment.And, Conditions: []segment.Condition{
			{Type: segment.TypeAttributeText, Attribute: "city", Operator: segment.OpIs, Values: []string{"İstanbul"}},
			{Type: segment.TypeEvent, Event: "item_added_to_cart", CountOperator: segment.OpGte, Count: &one, InTheLastDays: &thirty},
			{Type: segment.TypeEvent, Event: "purchase", CountOperator: segment.OpEq, Count: &zero, InTheLastDays: &thirty},
		}}},
	}
}

func sampleCounts(t *testing.T, db *pgxpool.Pool, now time.Time) segment.Counts {
	t.Helper()
	c, err := segment.NewEngine().Count(context.Background(), db, sampleRule(), now)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A second run at the same clock inserts nothing and changes nothing; so
// does a run with the clock behind the anchor (events only move forward).
func TestSecondRunAddsNothing(t *testing.T) {
	db := testenv.DB(t)

	first := mustRun(t, db, anchor)
	if first.Skipped || first.Users != cfg.Users || first.Events == 0 || first.Shifted != 0 || first.AnchorMissing {
		t.Fatalf("first run = %+v, want %d users, some events, no shift", first, cfg.Users)
	}
	u1, e1, nu1, ne1 := fingerprint(t, db)
	if nu1 != first.Users || ne1 != first.Events {
		t.Fatalf("Result %+v does not match the table counts %d/%d", first, nu1, ne1)
	}

	for _, at := range []time.Time{anchor, anchor.Add(-time.Hour)} {
		again := mustRun(t, db, at)
		if again != (seed.Result{Skipped: true}) {
			t.Fatalf("run at %s = %+v, want skipped with no shift", at, again)
		}
		u2, e2, nu2, ne2 := fingerprint(t, db)
		if u1 != u2 || e1 != e2 || nu1 != nu2 || ne1 != ne2 {
			t.Fatalf("run at %s changed the data: users %s->%s (%d->%d), events %s->%s (%d->%d)",
				at, u1, u2, nu1, nu2, e1, e2, ne1, ne2)
		}
	}
}

// The same SEED and anchor give the same rows in a fresh database.
func TestSameSeedGivesSameData(t *testing.T) {
	a, b := testenv.DB(t), testenv.DB(t)
	mustRun(t, a, anchor)
	mustRun(t, b, anchor)
	ua, ea, _, _ := fingerprint(t, a)
	ub, eb, _, _ := fingerprint(t, b)
	if ua != ub || ea != eb {
		t.Fatalf("same seed, different data: users %s vs %s, events %s vs %s", ua, ub, ea, eb)
	}

	// A different SEED gives different data, so the hash is not vacuous.
	c := testenv.DB(t)
	other := cfg
	other.Seed++
	if _, err := seed.Run(context.Background(), c, other, anchor); err != nil {
		t.Fatal(err)
	}
	uc, ec, _, _ := fingerprint(t, c)
	if uc == ua || ec == ea {
		t.Fatalf("SEED %d and %d gave the same hash", cfg.Seed, other.Seed)
	}
}

// A re-run 48 hours later moves the events forward by 48 hours: the sample
// audience keeps its counts, and the events are exactly those a first run
// at the later clock would write.
func TestRerunLaterKeepsTheDataAge(t *testing.T) {
	db := testenv.DB(t)
	mustRun(t, db, anchor)
	before := sampleCounts(t, db, anchor)
	_, eventsBefore, _, _ := fingerprint(t, db)

	later := anchor.Add(48 * time.Hour)
	res := mustRun(t, db, later)
	if !res.Skipped || res.Shifted != 48*time.Hour || res.Users != 0 || res.Events != 0 || res.AnchorMissing {
		t.Fatalf("re-run = %+v, want skipped and shifted by 48h", res)
	}
	after := sampleCounts(t, db, later)
	if after != before {
		t.Fatalf("sample audience changed after 48h: %+v -> %+v", before, after)
	}

	fresh := testenv.DB(t)
	mustRun(t, fresh, later)
	_, eventsShifted, _, _ := fingerprint(t, db)
	_, eventsFresh, _, _ := fingerprint(t, fresh)
	if eventsShifted != eventsFresh {
		t.Fatal("shifted events differ from a first run at the later clock")
	}
	if eventsShifted == eventsBefore {
		t.Fatal("events did not move")
	}

	// Once caught up, the same clock shifts nothing more.
	if again := mustRun(t, db, later); again != (seed.Result{Skipped: true}) {
		t.Fatalf("second re-run = %+v, want skipped with no shift", again)
	}
}

// Users this seed did not write (no anchor event) are left alone.
func TestRerunWithoutAnchorChangesNothing(t *testing.T) {
	db := testenv.DB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO users (id, first_name, last_name, city, country, language, gender)
		VALUES (1, 'Ada', 'Test', 'Ankara', 'TR', 'tr', 'female')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO events (user_id, name, occurred_at) VALUES (1, 'purchase', $1)`,
		anchor.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	u1, e1, _, _ := fingerprint(t, db)
	res := mustRun(t, db, anchor.Add(48*time.Hour))
	if res != (seed.Result{Skipped: true, AnchorMissing: true}) {
		t.Fatalf("run = %+v, want skipped with the anchor missing", res)
	}
	u2, e2, _, _ := fingerprint(t, db)
	if u1 != u2 || e1 != e2 {
		t.Fatal("a run without an anchor changed the data")
	}
}

// The sample brief's audience is non-empty and reachable on both channels,
// and consent and address rules visibly exclude some of the users it
// matches.
func TestSampleAudienceIsReachableWithExclusions(t *testing.T) {
	db := testenv.DB(t)
	mustRun(t, db, anchor)
	c := sampleCounts(t, db, anchor)

	if c.SMS.Reachable < seed.DemoUsers || c.Email.Reachable < seed.DemoUsers {
		t.Fatalf("sample audience %+v; want at least %d reachable per channel", c, seed.DemoUsers)
	}
	// The scripted exclusions: GDPR off and an SMS opt-out (SMS), GDPR off
	// and an e-mail opt-out (e-mail), a missing phone, a malformed e-mail,
	// and one user sharing user 1's phone and user 2's mailbox.
	for _, ch := range []struct {
		name string
		cc   segment.ChannelCounts
	}{{"sms", c.SMS}, {"email", c.Email}} {
		if ch.cc.NoConsent < 2 || ch.cc.InvalidAddress < 1 || ch.cc.DuplicateAddress < 1 {
			t.Errorf("%s counts %+v; want no_consent >= 2, invalid_address >= 1, duplicate_address >= 1", ch.name, ch.cc)
		}
		if ch.cc.Reachable >= c.Matched {
			t.Errorf("%s: reachable %d is not below matched %d", ch.name, ch.cc.Reachable, c.Matched)
		}
	}
}

// The full default dataset (no database): every value is one the reference
// data and the schema allow, events stay inside the year before the anchor
// and after the user's creation, and every defect the card asks for is
// present.
func TestGenerateDefaultShape(t *testing.T) {
	def := platform.SeedConfig{Users: 5000, Seed: 42}
	users, events := seed.Generate(def, anchor)
	if len(users) != def.Users {
		t.Fatalf("%d users, want %d", len(users), def.Users)
	}

	countryOf := map[string]string{}
	for _, c := range segment.Cities {
		countryOf[c.Name] = c.Country
	}
	validEmail := regexp.MustCompile(`^[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,}$`)
	validPhone := regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)
	norm := func(s *string) string {
		if s == nil {
			return ""
		}
		return trimLower(*s)
	}

	var gdprOff, smsOut, emailOut, noEmail, badEmail, noPhone, badPhone, istanbul int
	seenEmail, seenPhone := map[string]bool{}, map[string]bool{}
	var dupEmail, dupPhone int
	created := map[int64]time.Time{}
	for i, u := range users {
		if u.ID != int64(i+1) {
			t.Fatalf("user %d has id %d", i, u.ID)
		}
		created[u.ID] = u.CreatedAt
		if want, ok := countryOf[u.City]; !ok || want != u.Country {
			t.Fatalf("user %d: city %q, country %q", u.ID, u.City, u.Country)
		}
		if u.Language != "tr" && u.Language != "en" {
			t.Fatalf("user %d: language %q", u.ID, u.Language)
		}
		if u.Gender != "female" && u.Gender != "male" && u.Gender != "other" {
			t.Fatalf("user %d: gender %q", u.ID, u.Gender)
		}
		if u.FirstName == "" || u.LastName == "" {
			t.Fatalf("user %d has no name", u.ID)
		}
		if !u.CreatedAt.Before(anchor) || u.ConsentUpdatedAt.Before(u.CreatedAt) || u.ConsentUpdatedAt.After(anchor) {
			t.Fatalf("user %d: created %s, consent updated %s", u.ID, u.CreatedAt, u.ConsentUpdatedAt)
		}
		if u.City == "İstanbul" {
			istanbul++
		}
		if !u.GDPROptin {
			gdprOff++
		}
		if !u.SMSOptin {
			smsOut++
		}
		if !u.EmailOptin {
			emailOut++
		}
		switch e := norm(u.Email); {
		case u.Email == nil:
			noEmail++
		case !validEmail.MatchString(e):
			badEmail++
		case seenEmail[e]:
			dupEmail++
		default:
			seenEmail[e] = true
		}
		switch p := norm(u.Phone); {
		case u.Phone == nil:
			noPhone++
		case !validPhone.MatchString(p):
			badPhone++
		case seenPhone[p]:
			dupPhone++
		default:
			seenPhone[p] = true
		}
		// Every scripted (demo) user has valid addresses: a Turkish
		// capital such as İ must not leak into the e-mail local part.
		if i < seed.DemoUsers && (!validEmail.MatchString(norm(u.Email)) || !validPhone.MatchString(norm(u.Phone))) {
			t.Fatalf("demo user %d has an invalid address: %v %v", u.ID, u.Email, u.Phone)
		}
	}
	for name, n := range map[string]int{
		"gdpr off": gdprOff, "sms opt-out": smsOut, "email opt-out": emailOut,
		"missing email": noEmail, "malformed email": badEmail, "shared email": dupEmail,
		"missing phone": noPhone, "malformed phone": badPhone, "shared phone": dupPhone,
	} {
		if n < 20 {
			t.Errorf("%s: %d users, want at least 20 of 5000", name, n)
		}
	}
	if istanbul < 1000 || istanbul > 2000 {
		t.Errorf("%d İstanbul users of 5000, want about 30%%", istanbul)
	}

	byName := map[string]int{}
	yearAgo := anchor.Add(-365 * 24 * time.Hour)
	anchors := 0
	for _, e := range events {
		byName[e.Name]++
		if e.ProductID == seed.AnchorProductID {
			anchors++
			if e.UserID != 1 || !e.OccurredAt.Equal(anchor) {
				t.Fatalf("anchor event %+v, want user 1 at %s", e, anchor)
			}
			continue
		}
		if !e.OccurredAt.Before(anchor) || e.OccurredAt.Before(yearAgo) {
			t.Fatalf("event %+v is outside the year before the anchor", e)
		}
		if e.OccurredAt.Before(created[e.UserID]) {
			t.Fatalf("event %+v precedes its user's creation %s", e, created[e.UserID])
		}
		if e.UnitCents <= 0 || e.Quantity <= 0 {
			t.Fatalf("event %+v has no price or quantity", e)
		}
	}
	if anchors != 1 {
		t.Fatalf("%d anchor events, want 1", anchors)
	}
	for _, ev := range segment.Events {
		if byName[ev.Name] < 1000 {
			t.Errorf("%s: %d events, want at least 1000", ev.Name, byName[ev.Name])
		}
	}
	if len(byName) != len(segment.Events) {
		t.Errorf("event names %v, want exactly segment.Events", byName)
	}
}

// Each user has its own random stream: a smaller SEED_USERS gives a prefix
// of the larger dataset, rows and events alike (except the anchor event,
// which is always last).
func TestGenerateIsPrefixStable(t *testing.T) {
	small, big := cfg, cfg
	big.Users = 1000
	us, es := seed.Generate(small, anchor)
	ub, eb := seed.Generate(big, anchor)
	for i := range us {
		if !sameUser(us[i], ub[i]) {
			t.Fatalf("user %d differs: %+v vs %+v", i+1, us[i], ub[i])
		}
	}
	es = es[:len(es)-1] // drop the anchor event
	for i := range es {
		if es[i] != eb[i] {
			t.Fatalf("event %d differs: %+v vs %+v", i, es[i], eb[i])
		}
	}
}

// sameUser compares two users by value, pointers included.
func sameUser(a, b seed.User) bool {
	eq := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	if !eq(a.Email, b.Email) || !eq(a.Phone, b.Phone) {
		return false
	}
	a.Email, a.Phone, b.Email, b.Phone = nil, nil, nil, nil
	return a == b
}

// trimLower is the normalisation of segment.SQLRecipientEmail (btrim, then
// lower); for phones the lowercasing is a no-op.
func trimLower(s string) string { return strings.ToLower(strings.Trim(s, " ")) }
