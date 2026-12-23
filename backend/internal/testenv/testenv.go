// Package testenv gives tests real infrastructure in isolation: a fresh,
// migrated Postgres database per test and a private Valkey key prefix per
// test. Tests run inside the compose test project, which sets
// TEST_DATABASE_URL and TEST_VALKEY_ADDR (see the Makefile).
//
// Contract file (Wave 0): frozen after Gate 0.
package testenv

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

const (
	envDatabaseURL = "TEST_DATABASE_URL"
	envValkeyAddr  = "TEST_VALKEY_ADDR"
	// templateLockKey serialises template creation across test binaries,
	// which `go test ./...` runs in parallel.
	templateLockKey int64 = 0x74656d706c617465 // "template"
)

var (
	templateOnce sync.Once
	templateName string
	templateErr  error
)

// DB returns a pool on a fresh database with every migration applied (ours
// and River's). The database is dropped when the test ends. Each call costs
// one CREATE DATABASE from a template, so it is cheap enough per test.
func DB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	adminURL := os.Getenv(envDatabaseURL)
	if adminURL == "" {
		t.Fatalf("%s is not set: run the tests through `make test` or `make test-go`", envDatabaseURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	templateOnce.Do(func() { templateName, templateErr = ensureTemplate(ctx, adminURL) })
	if templateErr != nil {
		t.Fatalf("prepare template database: %v", templateErr)
	}

	name := "t_" + randomHex(8)
	if err := createFromTemplate(ctx, adminURL, name, templateName); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	dbURL, err := withDatabase(adminURL, name)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprint(store.StatementTimeout.Milliseconds())
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dcancel()
		if err := adminExec(dctx, adminURL, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Logf("drop test database %s: %v", name, err)
		}
	})
	return pool
}

// Valkey returns a client and a key prefix unique to this test, such as
// "t:3f9a1c2b:". Keys under the prefix are deleted when the test ends.
// Components that use Valkey take the prefix as an option.
func Valkey(t testing.TB) (*redis.Client, string) {
	t.Helper()
	addr := os.Getenv(envValkeyAddr)
	if addr == "" {
		t.Fatalf("%s is not set: run the tests through `make test` or `make test-go`", envValkeyAddr)
	}
	client := platform.NewValkey(addr)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping valkey: %v", err)
	}
	prefix := "t:" + randomHex(4) + ":"
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		iter := client.Scan(cctx, 0, prefix+"*", 500).Iterator()
		var keys []string
		for iter.Next(cctx) {
			keys = append(keys, iter.Val())
		}
		if len(keys) > 0 {
			_ = client.Del(cctx, keys...).Err()
		}
		_ = client.Close()
	})
	return client, prefix
}

// ensureTemplate creates, once across all test processes, a database with
// every migration applied, named after the schema fingerprint and River's
// version so that a changed schema gets a new template.
func ensureTemplate(ctx context.Context, adminURL string) (string, error) {
	fp, err := store.SchemaFingerprint()
	if err != nil {
		return "", err
	}
	name := "tmpl_" + fp + "_" + sanitize(riverVersion())
	if len(name) > 63 {
		name = name[:63]
	}

	conn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return "", err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", templateLockKey); err != nil {
		return "", err
	}
	defer conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", templateLockKey) //nolint:errcheck

	var exists bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return name, nil
	}

	// Build under a temporary name and rename when complete, so a crashed
	// build never leaves a half-migrated template behind.
	building := name + "_b"
	if len(building) > 63 {
		building = building[:63]
	}
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{building}.Sanitize()+" WITH (FORCE)"); err != nil {
		return "", err
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{building}.Sanitize()); err != nil {
		return "", err
	}
	buildURL, err := withDatabase(adminURL, building)
	if err != nil {
		return "", err
	}
	pool, err := store.Open(ctx, buildURL)
	if err != nil {
		return "", err
	}
	err = store.Migrate(ctx, pool)
	pool.Close()
	if err != nil {
		return "", err
	}
	if _, err := conn.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{building}.Sanitize()+" RENAME TO "+pgx.Identifier{name}.Sanitize()); err != nil {
		return "", err
	}
	if _, err := conn.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH IS_TEMPLATE true"); err != nil {
		return "", err
	}
	return name, nil
}

// createFromTemplate retries while another session briefly holds the
// template (Postgres refuses to copy a database that has connections).
func createFromTemplate(ctx context.Context, adminURL, name, template string) error {
	sql := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize() + " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	var err error
	for attempt := 0; attempt < 50; attempt++ {
		if err = adminExec(ctx, adminURL, sql); err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55006" { // object_in_use
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(20+attempt*10) * time.Millisecond):
		}
	}
	return err
}

func adminExec(ctx context.Context, adminURL, sql string) error {
	conn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	_, err = conn.Exec(ctx, sql)
	return err
}

func withDatabase(rawURL, db string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", envDatabaseURL, err)
	}
	u.Path = "/" + db
	return u.String(), nil
}

func riverVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, d := range info.Deps {
			if d.Path == "github.com/riverqueue/river" {
				return d.Version
			}
		}
	}
	return "unknown"
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToLower(s))
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
