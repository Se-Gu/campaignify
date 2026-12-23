package progress_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// The throughput window is (now-5s, now]: a message sent exactly five
// seconds ago is out, one millisecond younger is in. The clock decides, not
// the database's now().
func TestThroughputWindowEdges(t *testing.T) {
	ctx := context.Background()
	pool := testenv.DB(t)
	now := time.Date(2026, 12, 23, 9, 5, 30, 0, time.UTC)
	seedUser(t, pool)
	id := seedCampaign(t, pool, now)
	// Two inside the window, then exactly 5 s old, just outside, and an hour old.
	inside, edge, outside := now.Add(-5*time.Second+time.Millisecond), now.Add(-5*time.Second), now.Add(-5*time.Second-time.Millisecond)
	seedMessages(t, pool, id, now.Add(time.Hour),
		msg{channel: "sms", status: "sent", at: now},
		msg{channel: "sms", status: "sent", at: inside},
		msg{channel: "sms", status: "sent", at: edge},
		msg{channel: "sms", status: "sent", at: outside},
		msg{channel: "email", status: "sent", at: now.Add(-time.Hour)},
	)
	clock := platform.NewFakeClock(now)
	r := progress.New(pool, clock)

	snap, err := r.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if sms := snap.Channels[0]; sms.Sent != 4 || sms.SentLast5s != 2 {
		t.Errorf("sms sent %d, sent_last_5s %d; want 4 and 2", sms.Sent, sms.SentLast5s)
	}
	if email := snap.Channels[1]; email.Sent != 1 || email.SentLast5s != 0 {
		t.Errorf("email sent %d, sent_last_5s %d; want 1 and 0", email.Sent, email.SentLast5s)
	}

	// Advancing the injected clock moves the window: one second later the
	// just-inside message has left it.
	clock.Advance(time.Second)
	snap, err = r.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Channels[0].SentLast5s; got != 1 {
		t.Errorf("a second later sent_last_5s = %d, want 1", got)
	}
}

// Recent errors are bounded, newest first, show a dropped message's reason
// and never carry a recipient address.
func TestRecentErrorsAreBoundedNewestFirstAndAnonymous(t *testing.T) {
	ctx := context.Background()
	pool := testenv.DB(t)
	now := time.Date(2026, 12, 23, 9, 5, 30, 0, time.UTC)
	seedUser(t, pool)
	id := seedCampaign(t, pool, now)

	var msgs []msg
	for i := 1; i <= progress.MaxRecentErrors+2; i++ { // message i changed i seconds before now
		at := now.Add(-time.Duration(i) * time.Second)
		switch {
		case i == 1:
			msgs = append(msgs, msg{channel: "email", status: "dropped", err: "consent_revoked", at: at})
		case i%2 == 0:
			msgs = append(msgs, msg{channel: "sms", status: "failed", err: fmt.Sprintf("error %d", i), at: at})
		default:
			msgs = append(msgs, msg{channel: "sms", status: "retrying", err: fmt.Sprintf("error %d", i), at: at})
		}
	}
	// Healthy messages never appear, however recent.
	msgs = append(msgs, msg{channel: "sms", status: "sent", at: now}, msg{channel: "sms", status: "queued", at: now})
	seedMessages(t, pool, id, now.Add(time.Hour), msgs...)

	snap, err := progress.New(pool, platform.NewFakeClock(now)).Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.RecentErrors) != progress.MaxRecentErrors {
		t.Fatalf("%d recent errors, want %d", len(snap.RecentErrors), progress.MaxRecentErrors)
	}
	for i, e := range snap.RecentErrors {
		if want := now.Add(-time.Duration(i+1) * time.Second); !e.At.Equal(want) {
			t.Errorf("error %d at %s, want %s (newest first)", i, e.At, want)
		}
	}
	if first := snap.RecentErrors[0]; first.Status != "dropped" || first.Error != "consent_revoked" {
		t.Errorf("first error %+v, want the dropped message with its reason", first)
	}
	if last := snap.RecentErrors[progress.MaxRecentErrors-1]; last.Error != fmt.Sprintf("error %d", progress.MaxRecentErrors) {
		t.Errorf("last error %+v, want the %dth newest", last, progress.MaxRecentErrors)
	}

	body, _ := json.Marshal(snap)
	if s := string(body); strings.Contains(s, "example.com") || strings.Contains(s, "+9055500") {
		t.Errorf("the snapshot carries a recipient address: %s", s)
	}
}

// The statuses of a channel add up to its total.
func TestChannelStatusesAddUpToTotal(t *testing.T) {
	ctx := context.Background()
	pool := testenv.DB(t)
	now := time.Date(2026, 12, 23, 9, 5, 30, 0, time.UTC)
	seedUser(t, pool)
	id := seedCampaign(t, pool, now)
	var msgs []msg
	for _, st := range []string{"queued", "queued", "sending", "retrying", "sent", "sent", "sent", "failed", "dropped"} {
		msgs = append(msgs, msg{channel: "sms", status: st, err: "x", at: now})
	}
	seedMessages(t, pool, id, now.Add(time.Hour), msgs...)
	snap, err := progress.New(pool, platform.NewFakeClock(now)).Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	c := snap.Channels[0]
	if sum := c.Queued + c.Sending + c.Retrying + c.Sent + c.Failed + c.Dropped; sum != c.Total || c.Total != 9 {
		t.Errorf("statuses add up to %d, total %d, want 9 and 9: %+v", sum, c.Total, c)
	}
}
