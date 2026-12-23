package campaign_test

import (
	"context"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// Approval runs the real segment engine's audience query inside its own
// INSERT, with its own parameters numbered after the engine's. The other
// approval tests use a fake engine; this one wires the real one, so a
// mismatch between the two (parameter numbering, casts, reachability) fails
// here instead of in the demo. It also checks that approval sends to exactly
// the reachable counts the marketer was shown.
func TestApproveWithTheRealSegmentEngine(t *testing.T) {
	ctx := context.Background()
	pool := testenv.DB(t)
	rc, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t) // only for its fakeGen (rule: city is İstanbul) and helpers
	clock := platform.NewFakeClock(t0)
	svc, err := campaign.New(campaign.Deps{
		Pool: pool, River: rc, Generation: e.gen, Segments: segment.NewEngine(),
		Content: content.NewEngine(nil), Progress: progress.New(pool, clock), Clock: clock, SendDeadline: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedUsers(t, pool)
	c := readyCampaign(t, env{svc: svc, pool: pool, gen: e.gen, clock: clock})

	// Hand-derived from seedUsers: users 1–5 are in İstanbul; SMS reaches 1
	// (2 has no GDPR consent, 3 a malformed phone, 4 duplicates 1, 5 no SMS
	// consent); email reaches 1 and 5 (3 has no address, 4 duplicates 1).
	got := c.Segment.Counts
	if got.Matched != 5 || got.SMS.Reachable != 1 || got.Email.Reachable != 2 {
		t.Fatalf("counts = %+v, want matched 5, sms 1, email 2", got)
	}

	res, err := svc.Approve(ctx, c.ID, c.Version)
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages[channel.SMS] != got.SMS.Reachable || res.Messages[channel.Email] != got.Email.Reachable {
		t.Fatalf("approve queued %v, want the reachable counts shown (sms %d, email %d)",
			res.Messages, got.SMS.Reachable, got.Email.Reachable)
	}
	want := map[string][]int64{"sms": {1}, "email": {1, 5}}
	gotUsers := map[string][]int64{}
	msgs := messages(t, pool)
	for _, m := range msgs {
		gotUsers[m.Channel] = append(gotUsers[m.Channel], m.UserID)
	}
	for ch, users := range want {
		if len(gotUsers[ch]) != len(users) {
			t.Fatalf("%s recipients = %v, want users %v", ch, gotUsers[ch], users)
		}
		for i := range users {
			if gotUsers[ch][i] != users[i] {
				t.Fatalf("%s recipients = %v, want users %v", ch, gotUsers[ch], users)
			}
		}
	}
	requireOneJobPerMessage(t, msgs, sendJobs(t, pool))
}
