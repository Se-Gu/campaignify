package seed_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/seed"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

var anchor = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

var cfg = platform.SeedConfig{Users: 300, Seed: 42}

// fingerprint hashes every seeded row, so two databases (or two moments)
// can be compared exactly.
func fingerprint(t *testing.T, db *pgxpool.Pool) (users, events string, nUsers, nEvents int) {
	t.Helper()
	ctx := context.Background()
	err := db.QueryRow(ctx, `SELECT coalesce(md5(string_agg(u::text, '|' ORDER BY u.id)), ''), count(*) FROM users u`).Scan(&users, &nUsers)
	if err != nil {
		t.Fatal(err)
	}
	err = db.QueryRow(ctx, `SELECT coalesce(md5(string_agg(
			(e.user_id, e.name, e.occurred_at, e.product_id, e.unit_sale_price, e.quantity)::text, '|'
			ORDER BY e.user_id, e.occurred_at, e.name, e.product_id)), ''), count(*) FROM events e`).Scan(&events, &nEvents)
	if err != nil {
		t.Fatal(err)
	}
	return users, events, nUsers, nEvents
}

// A second run, even at a later clock, writes nothing.
func TestRunIsIdempotent(t *testing.T) {
	db := testenv.DB(t)
	ctx := context.Background()

	first, err := seed.Run(ctx, db, cfg, anchor)
	if err != nil {
		t.Fatal(err)
	}
	if first.Skipped || first.Users != cfg.Users || first.Events == 0 {
		t.Fatalf("first run = %+v, want %d users and some events", first, cfg.Users)
	}
	u1, e1, nu1, ne1 := fingerprint(t, db)
	if nu1 != first.Users || ne1 != first.Events {
		t.Fatalf("Result %+v does not match the table counts %d/%d", first, nu1, ne1)
	}

	second, err := seed.Run(ctx, db, cfg, anchor.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Skipped || second.Users != 0 || second.Events != 0 {
		t.Fatalf("second run = %+v, want skipped", second)
	}
	u2, e2, nu2, ne2 := fingerprint(t, db)
	if u1 != u2 || e1 != e2 || nu1 != nu2 || ne1 != ne2 {
		t.Fatalf("second run changed the data: users %s->%s (%d->%d), events %s->%s (%d->%d)",
			u1, u2, nu1, nu2, e1, e2, ne1, ne2)
	}
}

// The same SEED and anchor give the same rows in a fresh database.
func TestSameSeedGivesSameData(t *testing.T) {
	ctx := context.Background()
	a, b := testenv.DB(t), testenv.DB(t)
	for _, db := range []*pgxpool.Pool{a, b} {
		if _, err := seed.Run(ctx, db, cfg, anchor); err != nil {
			t.Fatal(err)
		}
	}
	ua, ea, _, _ := fingerprint(t, a)
	ub, eb, _, _ := fingerprint(t, b)
	if ua != ub || ea != eb {
		t.Fatalf("same seed, different data: users %s vs %s, events %s vs %s", ua, ub, ea, eb)
	}
}

// The demo users guarantee a non-zero audience for the sample brief (the
// mock LLM's rule) on both channels.
func TestSampleAudienceIsReachable(t *testing.T) {
	db := testenv.DB(t)
	ctx := context.Background()
	if _, err := seed.Run(ctx, db, cfg, anchor); err != nil {
		t.Fatal(err)
	}
	thirty, one, zero := 30, 1, 0
	rule := segment.Rule{
		SegmentName: "sample", GroupsOperator: segment.And,
		Groups: []segment.Group{{Operator: segment.And, Conditions: []segment.Condition{
			{Type: segment.TypeAttributeText, Attribute: "city", Operator: segment.OpIs, Values: []string{"İstanbul"}},
			{Type: segment.TypeEvent, Event: "item_added_to_cart", CountOperator: segment.OpGte, Count: &one, InTheLastDays: &thirty},
			{Type: segment.TypeEvent, Event: "purchase", CountOperator: segment.OpEq, Count: &zero, InTheLastDays: &thirty},
		}}},
	}
	c, err := segment.NewEngine().Count(ctx, db, rule, anchor)
	if err != nil {
		t.Fatal(err)
	}
	if c.SMS.Reachable < seed.DemoUsers || c.Email.Reachable < seed.DemoUsers {
		t.Fatalf("sample audience %+v; want at least %d reachable per channel", c, seed.DemoUsers)
	}
}
