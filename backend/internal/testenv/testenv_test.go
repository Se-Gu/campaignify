package testenv_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

func TestDatabasesAreIsolated(t *testing.T) {
	ctx := context.Background()
	a, b := testenv.DB(t), testenv.DB(t)
	if _, err := a.Exec(ctx, `INSERT INTO campaigns (brief) VALUES ('only in a')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := b.QueryRow(ctx, `SELECT count(*) FROM campaigns`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("database b sees %d campaigns (err %v), want 0", n, err)
	}
}

func TestValkeyPrefixIsPrivateAndCleanedUp(t *testing.T) {
	ctx := context.Background()
	var leaked string
	t.Run("writer", func(t *testing.T) {
		c, prefix := testenv.Valkey(t)
		if !strings.HasPrefix(prefix, "t:") || !strings.HasSuffix(prefix, ":") {
			t.Fatalf("prefix %q", prefix)
		}
		leaked = prefix + "k"
		if err := c.Set(ctx, leaked, "v", 0).Err(); err != nil {
			t.Fatal(err)
		}
	})
	c, _ := testenv.Valkey(t)
	if n, err := c.Exists(ctx, leaked).Result(); err != nil || n != 0 {
		t.Fatalf("key from a finished test still exists (n=%d, err=%v)", n, err)
	}
}
