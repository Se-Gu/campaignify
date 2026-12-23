package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

func TestMigrateIsIdempotentAndSafeConcurrently(t *testing.T) {
	pool := testenv.DB(t) // already migrated once, from the template
	ctx := context.Background()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- store.Migrate(ctx, pool) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("re-running migrations concurrently: %v", err)
		}
	}
	for _, table := range []string{"users", "events", "campaigns", "llm_generations", "messages", "river_job", "schema_migrations"} {
		var ok bool
		if err := pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&ok); err != nil || !ok {
			t.Errorf("table %s missing (err %v)", table, err)
		}
	}
	var applied int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&applied); err != nil || applied != 1 {
		t.Errorf("schema_migrations rows = %d (err %v), want 1", applied, err)
	}
}

// fixture inserts one user and one approved campaign and returns its ID.
func fixture(t *testing.T, q store.Querier) string {
	t.Helper()
	ctx := context.Background()
	if _, err := q.Exec(ctx, `INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		gdpr_optin, sms_optin, email_optin) VALUES (1, 'Ayşe', 'Yılmaz', 'ayse@example.com', '+905551112233',
		'İstanbul', 'TR', 'tr', 'female', true, true, true)`); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := q.QueryRow(ctx, `INSERT INTO campaigns (brief, status, approved_version, approved_at)
		VALUES ('test', 'sending', 1, now()) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertMessage(ctx context.Context, q store.Querier, campaignID, recipient string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `INSERT INTO messages (campaign_id, user_id, channel, recipient, deadline_at)
		VALUES ($1, 1, 'sms', $2, now() + interval '1 hour') RETURNING id`, campaignID, recipient).Scan(&id)
	return id, err
}

func TestRecipientIsUniquePerCampaignAndChannel(t *testing.T) {
	pool := testenv.DB(t)
	ctx := context.Background()
	cid := fixture(t, pool)
	if _, err := insertMessage(ctx, pool, cid, "+905551112233"); err != nil {
		t.Fatal(err)
	}
	_, err := insertMessage(ctx, pool, cid, "+905551112233")
	if !store.IsUniqueViolation(err) {
		t.Fatalf("second insert of the same recipient: err = %v, want a unique violation", err)
	}
}

func TestFinalStatusesNeverChange(t *testing.T) {
	pool := testenv.DB(t)
	ctx := context.Background()
	cid := fixture(t, pool)
	id, err := insertMessage(ctx, pool, cid, "+905551112233")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE messages SET status = 'sent', sent_at = now() WHERE id = $1`, id); err != nil {
		t.Fatalf("queued -> sent must be allowed: %v", err)
	}

	// The worker's conditional update finds nothing to change.
	tag, err := pool.Exec(ctx, `UPDATE messages SET status = 'retrying' WHERE id = $1
		AND status NOT IN ('sent', 'failed', 'dropped')`, id)
	if err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("conditional update on a final message: rows %d, err %v; want 0, nil", tag.RowsAffected(), err)
	}

	// An unconditional update (a bug) is refused by the trigger.
	_, err = pool.Exec(ctx, `UPDATE messages SET status = 'failed', sent_at = NULL WHERE id = $1`, id)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("rewriting a final status: err = %v, want check_violation", err)
	}
}

func TestStatusAndColumnsAreConsistent(t *testing.T) {
	pool := testenv.DB(t)
	ctx := context.Background()
	cid := fixture(t, pool)
	id, err := insertMessage(ctx, pool, cid, "+905551112233")
	if err != nil {
		t.Fatal(err)
	}
	for name, sql := range map[string]string{
		"dropped without a reason": `UPDATE messages SET status = 'dropped' WHERE id = $1`,
		"sent without sent_at":     `UPDATE messages SET status = 'sent' WHERE id = $1`,
		"unknown status":           `UPDATE messages SET status = 'unknown' WHERE id = $1`,
	} {
		if _, err := pool.Exec(ctx, sql, id); err == nil {
			t.Errorf("%s: accepted, want a check violation", name)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO campaigns (brief, status) VALUES ('x', 'sending')`); err == nil {
		t.Error("a sending campaign without approved_version was accepted")
	}
}

func TestWithTxRollsBackOnErrorAndPanic(t *testing.T) {
	pool := testenv.DB(t)
	ctx := context.Background()
	boom := errors.New("boom")

	err := store.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO campaigns (brief) VALUES ('rolled back')`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic must be re-raised")
			}
		}()
		_ = store.WithTx(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO campaigns (brief) VALUES ('rolled back')`); err != nil {
				return err
			}
			panic("boom")
		})
	}()

	if err := store.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO campaigns (brief) VALUES ('kept')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM campaigns`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("campaigns = %d (err %v), want 1: only the committed row", n, err)
	}
}

func TestStatementTimeoutIsSet(t *testing.T) {
	pool := testenv.DB(t)
	var v string
	if err := pool.QueryRow(context.Background(), "SHOW statement_timeout").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != "10s" {
		t.Errorf("statement_timeout = %q, want 10s (store.StatementTimeout)", v)
	}
}
