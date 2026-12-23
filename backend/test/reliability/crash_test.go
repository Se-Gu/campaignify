package reliability

import (
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// A worker stopped hard while requests are in flight loses its jobs
// mid-send: the provider may or may not have accepted them. The other two
// workers pick the jobs up again, with the same idempotency key, and every
// message still reaches the provider exactly once.
//
// The provider's latency (300 ms) keeps requests in flight, so the kill lands
// while the victim has requests the provider is still handling. River re-runs
// an interrupted job on its retry schedule, or the rescuer does after
// RescueAfter; the long timeout covers both.
func TestWorkerKilledMidSendStillDeliversExactlyOnce(t *testing.T) {
	const users = 150
	e := newEnv(t, providerapi.FaultConfig{Seed: 8, LatencyMS: 300, RateCeiling: 100}, fastConfig())
	workers := e.startWorkers(3)
	victim := workers[0]

	e.seedUsers(users)
	camp := e.newCampaign()
	e.enqueue(camp, channel.SMS, 1, users)
	e.enqueue(camp, channel.Email, 1, users)

	waitFor(t, 30*time.Second, "the victim worker to have requests in flight at the provider", func() bool {
		return e.prov.inflightOf(victim.id) >= 2
	})
	victim.kill()
	t.Logf("killed %s with %d messages not yet final", victim.id,
		2*users-e.countStatus(camp, "sent")-e.countStatus(camp, "failed")-e.countStatus(camp, "dropped"))

	e.waitAllFinal(camp, 2*users, 3*time.Minute)

	msgs := e.messages(camp)
	for _, m := range msgs {
		if m.Status != "sent" {
			t.Errorf("message %s (%s) ended %s after %d attempts: %s", m.ID, m.Channel, m.Status, m.Attempts, m.LastError)
		}
	}
	e.assertSentMatchesProvider(camp, msgs)

	// Handover really happened: some message the victim had on the wire was
	// completed by another worker under the same key.
	handedOver := 0
	for _, recs := range e.prov.requestsByKey() {
		var byVictim, byOther bool
		for _, r := range recs {
			if r.Worker == victim.id {
				byVictim = true
			} else {
				byOther = true
			}
		}
		if byVictim && byOther {
			handedOver++
		}
	}
	t.Logf("%d messages were sent by the victim and finished by another worker", handedOver)
	if handedOver == 0 {
		t.Error("no message was handed over from the killed worker to another one")
	}
}
