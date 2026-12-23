package eval_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/eval"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/seed"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// casesDir is evals/cases from this package's directory (the test project
// mounts the whole repository).
const casesDir = "../../../evals/cases"

// seedAnchor is when the test database is seeded; windows are measured from
// the anchor event the seed writes there (eval.AnchorTime).
var seedAnchor = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// seededDB returns a fresh database holding the deterministic seed (3000
// users, enough for every case's gold audience to be non-empty) and the time
// the rules run at.
func seededDB(t *testing.T) (*pgxpool.Pool, time.Time) {
	t.Helper()
	db := testenv.DB(t)
	ctx := context.Background()
	if _, err := seed.Run(ctx, db, platform.SeedConfig{Users: 3000, Seed: 42}, seedAnchor); err != nil {
		t.Fatal(err)
	}
	now, err := eval.AnchorTime(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !now.Equal(seedAnchor) {
		t.Fatalf("anchor = %v, want %v", now, seedAnchor)
	}
	return db, now
}

// decodeRule builds a rule through the real strict decoder.
func decodeRule(t *testing.T, raw string) segment.Rule {
	t.Helper()
	r, errs := segment.NewEngine().Decode([]byte(raw))
	if len(errs) > 0 {
		t.Fatalf("rule does not validate: %v\n%s", errs, raw)
	}
	return r
}
