package reliability

import (
	"net/http"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// Under 5xx, latency spikes, 429s and accept-then-drop faults at once, with
// three workers racing, every message reaches the provider exactly once and
// ends sent. The provider is the judge: its oracle says zero duplicates, and
// every key and every (campaign, recipient) appears once among its deliveries.
func TestNoDuplicateDeliveriesUnderFaults(t *testing.T) {
	const users = 120
	faults := providerapi.FaultConfig{
		Seed: 11, LatencyMS: 3,
		SpikeRate: 0.05, SpikeLatencyMS: 250,
		ErrorRate: 0.08, ThrottleRate: 0.01, DropRate: 0.06,
		RetryAfterMS: 1000, RateCeiling: 100,
	}
	cfg := fastConfig()
	cfg.MaxAttempts = 12 // faults hit about 15% of attempts; 12 makes exhaustion negligible
	e := newEnv(t, faults, cfg)
	e.startWorkers(3)

	e.seedUsers(users)
	camp := e.newCampaign()
	e.enqueue(camp, channel.SMS, 1, users)
	e.enqueue(camp, channel.Email, 1, users)
	e.waitAllFinal(camp, 2*users, 4*time.Minute)

	msgs := e.messages(camp)
	for _, m := range msgs {
		if m.Status != "sent" {
			t.Errorf("message %s (%s) ended %s after %d attempts: %s", m.ID, m.Channel, m.Status, m.Attempts, m.LastError)
		}
	}
	e.assertSentMatchesProvider(camp, msgs)

	// The faults must really have happened, or the test proves nothing.
	stats := e.providerStats()
	dropped := stats.SMS.Dropped + stats.Email.Dropped
	replays := stats.SMS.Replays + stats.Email.Replays
	serverErrors := len(e.prov.records(func(r record) bool { return r.Status >= 500 && !r.Dropped }))
	t.Logf("faults seen: %d accept-then-drop, %d replays, %d 5xx responses, %d requests for %d messages",
		dropped, replays, serverErrors, len(e.prov.records(nil)), 2*users)
	if dropped == 0 || replays == 0 {
		t.Errorf("no accept-then-drop was exercised (dropped %d, replays %d)", dropped, replays)
	}
	if serverErrors == 0 {
		t.Error("no 5xx was exercised")
	}

	// Three workers took part.
	senders := map[string]bool{}
	for _, r := range e.prov.records(nil) {
		senders[r.Worker] = true
	}
	if len(senders) < 2 {
		t.Errorf("only %d of 3 workers sent anything: %v", len(senders), senders)
	}
}

// A job that runs twice for one message (a duplicate enqueue, or a rescued job
// racing its first run) must not deliver twice, even when both runs are in
// flight at the same time.
func TestDuplicateJobsForOneMessageDeliverOnce(t *testing.T) {
	const users = 60
	e := newEnv(t, providerapi.FaultConfig{Seed: 3, LatencyMS: 60, RateCeiling: 100}, fastConfig())
	e.startWorkers(3)

	e.seedUsers(users)
	camp := e.newCampaign()
	for _, ch := range channel.All() {
		ids := e.insertMessages(camp, ch, 1, users)
		e.enqueueJobs(ch, ids, 3) // three jobs per message
	}
	e.waitAllFinal(camp, 2*users, 2*time.Minute)

	msgs := e.messages(camp)
	for _, m := range msgs {
		if m.Status != "sent" {
			t.Errorf("message %s ended %s: %s", m.ID, m.Status, m.LastError)
		}
	}
	e.assertSentMatchesProvider(camp, msgs)
	for _, ch := range channel.All() {
		if s := channelStats(e.providerStats(), ch); s.UniqueDeliveries != users {
			t.Errorf("%s: %d unique deliveries, want %d", ch, s.UniqueDeliveries, users)
		}
	}
}

// A message whose response is lost after the provider accepted it is retried
// under the same idempotency key, and the provider replays its answer: the
// message ends sent, delivered once, at the cost of one extra attempt.
func TestAcceptThenDropIsDeliveredOnce(t *testing.T) {
	const users = 50
	e := newEnv(t, providerapi.FaultConfig{Seed: 5, LatencyMS: 2, RateCeiling: 100}, fastConfig())
	// The first request for every key is accepted by the provider and then
	// the connection is closed with no response. Later requests pass.
	e.prov.setBehaviour(func(a arrival) action {
		if a.Seq == 1 {
			return action{kind: dropAfterAccept}
		}
		return action{}
	})
	e.startWorkers(3)

	e.seedUsers(users)
	camp := e.newCampaign()
	e.enqueue(camp, channel.SMS, 1, users)
	e.enqueue(camp, channel.Email, 1, users)
	e.waitAllFinal(camp, 2*users, 3*time.Minute)

	msgs := e.messages(camp)
	for _, m := range msgs {
		if m.Status != "sent" || m.Attempts != 2 {
			t.Errorf("message %s (%s): status %s attempts %d, want sent after exactly 2 attempts (%s)",
				m.ID, m.Channel, m.Status, m.Attempts, m.LastError)
		}
	}
	e.assertSentMatchesProvider(camp, msgs)

	for _, ch := range channel.All() {
		s := channelStats(e.providerStats(), ch)
		if s.UniqueDeliveries != users || s.Replays != users || s.Accepted != 2*users || s.DuplicateDeliveries != 0 {
			t.Errorf("%s oracle = %+v, want %d unique deliveries, %d replays, %d accepts, 0 duplicates",
				ch, s, users, users, 2*users)
		}
	}
	for key, recs := range e.prov.requestsByKey() {
		if len(recs) != 2 || !recs[0].Dropped || recs[1].Dropped || !recs[1].Replayed || recs[1].Status != http.StatusAccepted {
			t.Errorf("key %s: requests %s, want one dropped accept then one replayed 202", key, describe(recs))
		}
	}
}

// When every attempt ends in a lost response, the message is failed once its
// attempts are used up, says the provider may have accepted it, was never
// resent under another key, and the provider holds it exactly once.
func TestAttemptsUsedUpOnAmbiguousErrorEndFailedWithNote(t *testing.T) {
	const users, attempts = 5, 3
	cfg := fastConfig()
	cfg.MaxAttempts = attempts
	e := newEnv(t, providerapi.FaultConfig{Seed: 9, LatencyMS: 2, RateCeiling: 100}, cfg)
	e.prov.setBehaviour(func(arrival) action { return action{kind: dropAfterAccept} })
	e.startWorkers(3)

	e.seedUsers(users)
	camp := e.newCampaign()
	e.enqueue(camp, channel.SMS, 1, users)
	e.enqueue(camp, channel.Email, 1, users)
	e.waitAllFinal(camp, 2*users, 3*time.Minute)

	ids := map[string]bool{}
	for _, m := range e.messages(camp) {
		ids[m.ID.String()] = true
		if m.Status != "failed" {
			t.Errorf("message %s ended %s, want failed", m.ID, m.Status)
		}
		if m.Attempts != attempts {
			t.Errorf("message %s used %d attempts, want %d", m.ID, m.Attempts, attempts)
		}
		if m.DropReason != "" {
			t.Errorf("message %s has drop reason %q", m.ID, m.DropReason)
		}
		if !containsFold(m.LastError, "may have accepted") {
			t.Errorf("message %s last_error = %q, want a note that the provider may have accepted it", m.ID, m.LastError)
		}
	}
	for key, recs := range e.prov.requestsByKey() {
		if !ids[key] {
			t.Errorf("request under key %s, which is no message ID: a message was resent under a new key", key)
		}
		if len(recs) != attempts {
			t.Errorf("key %s: %d requests (%s), want exactly %d", key, len(recs), describe(recs), attempts)
		}
	}
	byKey := e.deliveriesByKey()
	if len(byKey) != 2*users {
		t.Errorf("provider holds %d deliveries, want %d (each message accepted once)", len(byKey), 2*users)
	}
	for _, ch := range channel.All() {
		if s := channelStats(e.providerStats(), ch); s.UniqueDeliveries != users || s.Replays != users*(attempts-1) {
			t.Errorf("%s oracle = %+v, want %d unique deliveries and %d replays", ch, s, users, users*(attempts-1))
		}
	}
}
