package progress_test

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

func depth(m *platform.Metrics, ch string) float64 {
	return testutil.ToFloat64(m.QueueDepth.WithLabelValues(ch))
}

// The gauge counts queued, sending and retrying messages per channel across
// campaigns, ignores final ones, and falls to zero when a channel drains.
func TestQueueDepthGaugeCountsMessagesNotYetFinal(t *testing.T) {
	ctx := context.Background()
	pool := testenv.DB(t)
	now := time.Date(2026, 12, 23, 9, 5, 30, 0, time.UTC)
	seedUser(t, pool)
	a, b := seedCampaign(t, pool, now), seedCampaign(t, pool, now)
	deadline := now.Add(time.Hour)
	seedMessages(t, pool, a, deadline,
		msg{channel: "sms", status: "queued", at: now}, msg{channel: "sms", status: "queued", at: now},
		msg{channel: "sms", status: "sending", at: now}, msg{channel: "sms", status: "sent", at: now},
		msg{channel: "sms", status: "failed", err: "boom", at: now},
		msg{channel: "email", status: "sent", at: now}, msg{channel: "email", status: "dropped", err: "consent_revoked", at: now})
	seedMessages(t, pool, b, deadline,
		msg{channel: "sms", status: "retrying", err: "provider returned 503", at: now},
		msg{channel: "email", status: "queued", at: now})

	m := platform.NewMetrics(prometheus.NewRegistry())
	m.QueueDepth.WithLabelValues("email").Set(99) // a stale value must be overwritten
	if err := progress.SampleQueueDepth(ctx, pool, m); err != nil {
		t.Fatal(err)
	}
	if got := depth(m, "sms"); got != 4 { // 2 queued + 1 sending + 1 retrying
		t.Errorf("sms depth = %v, want 4", got)
	}
	if got := depth(m, "email"); got != 1 {
		t.Errorf("email depth = %v, want 1", got)
	}

	// Everything drains: the gauge must reach 0, not keep its last value.
	if _, err := pool.Exec(ctx, `
		UPDATE messages SET status = 'sent', sent_at = $1, updated_at = $1
		WHERE status IN ('queued', 'sending', 'retrying')`, now); err != nil {
		t.Fatal(err)
	}
	if err := progress.SampleQueueDepth(ctx, pool, m); err != nil {
		t.Fatal(err)
	}
	if depth(m, "sms") != 0 || depth(m, "email") != 0 {
		t.Errorf("after draining: sms %v, email %v, want 0 and 0", depth(m, "sms"), depth(m, "email"))
	}
}

// With no messages at all both channels are exported as 0.
func TestQueueDepthIsZeroForAnEmptyDatabase(t *testing.T) {
	pool := testenv.DB(t)
	m := platform.NewMetrics(prometheus.NewRegistry())
	if err := progress.SampleQueueDepth(context.Background(), pool, m); err != nil {
		t.Fatal(err)
	}
	if n := testutil.CollectAndCount(m.QueueDepth); n != 2 {
		t.Errorf("%d queue_depth series, want 2 (sms and email)", n)
	}
}

// RunQueueDepth samples at once, keeps the gauge current and returns when its
// context ends.
func TestRunQueueDepthSamplesAndStops(t *testing.T) {
	pool := testenv.DB(t)
	now := time.Date(2026, 12, 23, 9, 5, 30, 0, time.UTC)
	seedUser(t, pool)
	id := seedCampaign(t, pool, now)
	seedMessages(t, pool, id, now.Add(time.Hour), msg{channel: "sms", status: "queued", at: now})

	m := platform.NewMetrics(prometheus.NewRegistry())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		progress.RunQueueDepth(ctx, pool, m, 10*time.Millisecond, nil)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for depth(m, "sms") != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the gauge never reached 1")
		}
		time.Sleep(5 * time.Millisecond) // bounded poll for a background goroutine
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RunQueueDepth did not return after its context ended")
	}
}
