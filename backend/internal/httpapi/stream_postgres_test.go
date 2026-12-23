package httpapi

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// The whole path with real Postgres: the progress reader's snapshots, through
// the handler, as SSE. Messages are sent between two polls, the campaign
// completes, and the stream carries the figures and then ends.
func TestProgressStreamFromPostgresEndsAfterCompleted(t *testing.T) {
	ctx := context.Background()
	pool := testenv.DB(t)
	now := time.Date(2026, 12, 23, 9, 5, 30, 0, time.UTC)
	clock := platform.NewFakeClock(now)

	var id uuid.UUID
	if err := pool.QueryRow(ctx, `
		INSERT INTO campaigns (brief, status, version, approved_version, approved_at)
		VALUES ('b', 'sending', 1, 1, $1) RETURNING id`, now).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, first_name, last_name, city, country, language, gender)
		VALUES (1, 'A', 'A', 'İstanbul', 'TR', 'tr', 'female')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO messages (campaign_id, user_id, channel, recipient, status, deadline_at) VALUES
		($1, 1, 'sms', '+905550000001', 'queued', $2),
		($1, 1, 'sms', '+905550000002', 'queued', $2),
		($1, 1, 'email', 'a@example.com', 'queued', $2)`, id, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	reader := progress.New(pool, clock)
	var polls int
	svc := &fakeService{progress: func(ctx context.Context, id uuid.UUID) (campaign.ProgressSnapshot, error) {
		polls++
		switch polls {
		case 3: // everything is sent between two polls
			if _, err := pool.Exec(ctx, `
				UPDATE messages SET status = 'sent', sent_at = $1, updated_at = $1 WHERE campaign_id = $2`, now, id); err != nil {
				t.Error(err)
			}
		case 4:
			if _, err := pool.Exec(ctx, `
				UPDATE campaigns SET status = 'completed', completed_at = $1 WHERE id = $2`, now, id); err != nil {
				t.Error(err)
			}
		}
		return reader.Snapshot(ctx, id)
	}}
	h := New(svc, nil, Options{ProgressInterval: time.Millisecond, KeepaliveInterval: time.Hour})
	rec := serve(h, "GET", "/api/campaigns/"+id.String()+"/progress", "")

	events := sseEvents(t, rec.Body.Bytes())
	var names []string
	var snaps []ProgressResponse
	for _, e := range events {
		names = append(names, e.name)
		if e.name == EventProgress {
			var p ProgressResponse
			if err := json.Unmarshal([]byte(e.data), &p); err != nil {
				t.Fatal(err)
			}
			snaps = append(snaps, p)
		}
	}
	// Polls 1 and 2 see the same state (one event); poll 3 sees all sent
	// but the campaign still sending; poll 4 sees completed.
	if want := []string{EventProgress, EventProgress, EventProgress, EventProgressEnd}; !reflect.DeepEqual(names, want) {
		t.Fatalf("events %v, want %v", names, want)
	}
	first, mid, last := snaps[0], snaps[1], snaps[2]
	if first.Status != "sending" || first.Channels[0].Queued != 2 || first.Channels[1].Queued != 1 {
		t.Errorf("first snapshot %+v", first)
	}
	if mid.Status != "sending" || mid.Channels[0].Sent != 2 || mid.Channels[0].SentLast5s != 2 || mid.Channels[1].Sent != 1 {
		t.Errorf("middle snapshot %+v", mid)
	}
	if last.Status != "completed" || last.Channels[0].Total != 2 || last.Channels[1].Total != 1 {
		t.Errorf("last snapshot %+v", last)
	}
}
