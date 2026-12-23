package reliability

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// retryAfterMoment is when a Retry-After sent at `at` expires, in either
// format. It is the earliest instant the provider may legitimately see the
// next request on that channel.
func retryAfterMoment(t *testing.T, header string, at time.Time) time.Time {
	t.Helper()
	if secs, err := strconv.Atoi(header); err == nil {
		return at.Add(time.Duration(secs) * time.Second)
	}
	d, err := http.ParseTime(header)
	if err != nil {
		t.Fatalf("Retry-After %q is neither seconds nor an HTTP date", header)
	}
	return d
}

// A 429 with Retry-After, in delta-seconds and in HTTP-date form, pauses the
// whole channel: no request reaches the provider on that channel before the
// Retry-After moment, from any of the three workers, and nothing is accepted
// before it either. Another channel is not held back.
//
// Only one message is in flight when the 429 comes, so no request can have
// left a worker before the pause was set; anything arriving earlier than the
// moment is a violation, with no grace period.
func TestRetryAfterIsHonouredByEveryWorker(t *testing.T) {
	t.Run("delta-seconds", func(t *testing.T) {
		retryAfterScenario(t, func(time.Time) string { return "2" })
	})
	t.Run("http-date", func(t *testing.T) {
		retryAfterScenario(t, func(now time.Time) string {
			return now.Add(2 * time.Second).UTC().Format(http.TimeFormat)
		})
	})
}

func retryAfterScenario(t *testing.T, header func(now time.Time) string) {
	const others = 30
	e := newEnv(t, providerapi.FaultConfig{Seed: 4, LatencyMS: 2, RateCeiling: 100}, fastConfig())
	// The first SMS request is answered 429 by the wrapper, with the
	// Retry-After under test. Everything else goes to the mock provider.
	throttled := false
	e.prov.setBehaviour(func(a arrival) action {
		if a.Channel == channel.SMS && !throttled {
			throttled = true
			return action{kind: respond, status: http.StatusTooManyRequests, retryAfter: header(a.At)}
		}
		return action{}
	})
	e.startWorkers(3)

	e.seedUsers(others + 1)
	camp := e.newCampaign()
	e.enqueue(camp, channel.SMS, 1, 1)

	var first record
	waitFor(t, 15*time.Second, "the 429 to reach the provider", func() bool {
		recs := e.prov.records(func(r record) bool { return r.Status == http.StatusTooManyRequests })
		if len(recs) == 0 {
			return false
		}
		first = recs[0]
		return true
	})
	until := retryAfterMoment(t, first.RetryAfter, first.At)
	t.Logf("429 at %s with Retry-After %q: channel paused until %s", first.At.Format("05.000"), first.RetryAfter, until.Format("05.000"))

	// The worker that got the 429 sets the shared pause. Wait for it, then
	// release the rest of the load behind it.
	waitFor(t, 10*time.Second, "the sms channel pause in Valkey", func() bool {
		_, paused, err := e.lim.PausedUntil(t.Context(), channel.SMS)
		return err == nil && paused
	})
	pausedUntil, _, err := e.lim.PausedUntil(t.Context(), channel.SMS)
	if err != nil {
		t.Fatal(err)
	}
	if pausedUntil.Before(until.Add(-50 * time.Millisecond)) {
		t.Errorf("pause ends %s, before the Retry-After moment %s", pausedUntil.Format("05.000"), until.Format("05.000"))
	}
	e.enqueue(camp, channel.SMS, 2, others+1)
	e.enqueue(camp, channel.Email, 1, others+1)
	e.waitAllFinal(camp, (others+1)*2, 2*time.Minute)

	// 1. No SMS request arrived inside the pause, on any worker.
	arrivedAfter := 0
	for _, r := range e.prov.records(func(r record) bool { return r.Channel == channel.SMS && r.Idx != first.Idx }) {
		if r.At.After(first.At) && r.At.Before(until) {
			t.Errorf("worker %s sent an sms request %s before the Retry-After moment (%s early)",
				r.Worker, r.At.Format("05.000"), until.Sub(r.At).Round(time.Millisecond))
		}
		arrivedAfter++
	}
	// 2. Nothing was accepted inside the pause either, as the provider
	//    recorded it.
	for _, d := range e.providerDeliveries() {
		if d.Channel == string(channel.SMS) && d.AcceptedAt.Before(until) {
			t.Errorf("provider accepted sms %s at %s, before the Retry-After moment %s",
				d.IdempotencyKey, d.AcceptedAt.Format("05.000"), until.Format("05.000"))
		}
	}
	if arrivedAfter < others+1 {
		t.Errorf("only %d sms requests followed the 429, want at least %d", arrivedAfter, others+1)
	}
	// 3. The pause is per channel: email flowed while sms waited.
	emailEarly := e.prov.records(func(r record) bool { return r.Channel == channel.Email && r.At.Before(until) })
	if len(emailEarly) == 0 {
		t.Error("no email request arrived while sms was paused: the pause held back another channel")
	}

	msgs := e.messages(camp)
	for _, m := range msgs {
		if m.Status != "sent" {
			t.Errorf("message %s (%s) ended %s: %s", m.ID, m.Channel, m.Status, m.LastError)
		}
	}
	e.assertSentMatchesProvider(camp, msgs)
}
