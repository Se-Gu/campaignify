package progress_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

func TestSnapshotCountsThroughputAndRecentErrors(t *testing.T) {
	ctx := context.Background()
	pool := testenv.DB(t)
	now := time.Date(2026, 12, 23, 9, 5, 30, 0, time.UTC)
	at := func(d time.Duration) time.Time { return now.Add(d) }

	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, first_name, last_name, city, country, language, gender) VALUES
		(1, 'A', 'A', 'İstanbul', 'TR', 'tr', 'female'),
		(2, 'B', 'B', 'İstanbul', 'TR', 'tr', 'male'),
		(3, 'C', 'C', 'İstanbul', 'TR', 'tr', 'female')`)
	if err != nil {
		t.Fatal(err)
	}
	var id, empty uuid.UUID
	for _, dst := range []*uuid.UUID{&id, &empty} {
		err := pool.QueryRow(ctx, `
			INSERT INTO campaigns (brief, status, version, approved_version, approved_at)
			VALUES ('b', 'sending', 3, 3, $1) RETURNING id`, at(-time.Minute)).Scan(dst)
		if err != nil {
			t.Fatal(err)
		}
	}

	retrying := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	dropped := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	failed := uuid.MustParse("00000000-0000-4000-8000-000000000003")
	_, err = pool.Exec(ctx, `
		INSERT INTO messages (id, campaign_id, user_id, channel, recipient, status, drop_reason,
		                      last_error, last_http_status, deadline_at, updated_at, sent_at) VALUES
		(gen_random_uuid(), $1, 1, 'sms', '+905550000001', 'sent', NULL, NULL, NULL, $2, $3, $3),
		(gen_random_uuid(), $1, 2, 'sms', '+905550000002', 'sent', NULL, NULL, NULL, $2, $4, $4),
		($5, $1, 3, 'sms', '+905550000003', 'retrying', NULL, 'provider returned 503', 503, $2, $6, NULL),
		(gen_random_uuid(), $1, 1, 'email', 'a@example.com', 'queued', NULL, NULL, NULL, $2, $4, NULL),
		($7, $1, 2, 'email', 'b@example.com', 'dropped', 'consent_revoked', NULL, NULL, $2, $8, NULL),
		($9, $1, 3, 'email', 'c@example.com', 'failed', NULL, 'provider returned 400', 400, $2, $10, NULL)`,
		id, at(time.Hour), at(-2*time.Second), at(-10*time.Second),
		retrying, at(-time.Second), dropped, at(-3*time.Second), failed, at(-4*time.Second))
	if err != nil {
		t.Fatal(err)
	}

	r := progress.New(pool, platform.NewFakeClock(now))
	snap, err := r.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.CampaignID != id || snap.Status != campaign.StatusSending || !snap.At.Equal(now) {
		t.Errorf("snapshot header %s %s %s", snap.CampaignID, snap.Status, snap.At)
	}
	wantChannels := []campaign.ChannelProgress{
		// One of the two sent SMS is inside the 5 s window.
		{Channel: channel.SMS, Total: 3, Retrying: 1, Sent: 2, SentLast5s: 1},
		{Channel: channel.Email, Total: 3, Queued: 1, Failed: 1, Dropped: 1},
	}
	if !reflect.DeepEqual(snap.Channels, wantChannels) {
		t.Errorf("channels\n got %+v\nwant %+v", snap.Channels, wantChannels)
	}

	type errKey struct {
		ID      uuid.UUID
		Channel channel.Channel
		Status  string
		Error   string
		HTTP    int
	}
	var got []errKey
	for _, e := range snap.RecentErrors {
		k := errKey{e.MessageID, e.Channel, e.Status, e.Error, 0}
		if e.HTTPStatus != nil {
			k.HTTP = *e.HTTPStatus
		}
		got = append(got, k)
	}
	want := []errKey{ // newest first
		{retrying, channel.SMS, "retrying", "provider returned 503", 503},
		{dropped, channel.Email, "dropped", "consent_revoked", 0},
		{failed, channel.Email, "failed", "provider returned 400", 400},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("recent errors\n got %+v\nwant %+v", got, want)
	}

	// A campaign without messages still lists both channels, with zeros.
	snap, err = r.Snapshot(ctx, empty)
	if err != nil {
		t.Fatal(err)
	}
	zero := []campaign.ChannelProgress{{Channel: channel.SMS}, {Channel: channel.Email}}
	if !reflect.DeepEqual(snap.Channels, zero) || snap.RecentErrors == nil || len(snap.RecentErrors) != 0 {
		t.Errorf("empty campaign snapshot %+v", snap)
	}

	if _, err := r.Snapshot(ctx, uuid.New()); !errors.Is(err, campaign.ErrNotFound) {
		t.Errorf("unknown campaign: %v, want ErrNotFound", err)
	}
}
