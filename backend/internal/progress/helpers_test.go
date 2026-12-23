package progress_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seedCampaign inserts a sending campaign and returns its id.
func seedCampaign(t *testing.T, pool *pgxpool.Pool, now time.Time) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(context.Background(), `
		INSERT INTO campaigns (brief, status, version, approved_version, approved_at)
		VALUES ('b', 'sending', 1, 1, $1) RETURNING id`, now.Add(-time.Minute)).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// seedUser makes sure user 1 exists; messages need one.
func seedUser(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, first_name, last_name, city, country, language, gender)
		VALUES (1, 'A', 'A', 'İstanbul', 'TR', 'tr', 'female') ON CONFLICT DO NOTHING`)
	if err != nil {
		t.Fatal(err)
	}
}

// msg is one message to seed. Recipients are made unique per call.
type msg struct {
	channel string
	status  string
	err     string    // last_error (retrying, failed) or drop_reason (dropped)
	at      time.Time // updated_at, and sent_at for a sent message
}

var recipientSeq int

func seedMessages(t *testing.T, pool *pgxpool.Pool, campaign uuid.UUID, deadline time.Time, msgs ...msg) {
	t.Helper()
	for _, m := range msgs {
		recipientSeq++
		recipient := fmt.Sprintf("+9055500%05d", recipientSeq)
		if m.channel == "email" {
			recipient = fmt.Sprintf("r%d@example.com", recipientSeq)
		}
		var dropReason, lastError, sentAt any
		switch m.status {
		case "dropped":
			dropReason = m.err
		case "retrying", "failed":
			lastError = m.err
		case "sent":
			sentAt = m.at
		}
		_, err := pool.Exec(context.Background(), `
			INSERT INTO messages (campaign_id, user_id, channel, recipient, status, drop_reason,
			                      last_error, deadline_at, updated_at, sent_at)
			VALUES ($1, 1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			campaign, m.channel, recipient, m.status, dropReason, lastError, deadline, m.at, sentAt)
		if err != nil {
			t.Fatal(err)
		}
	}
}
