package reliability

import (
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// Three workers, with plenty of concurrency and more messages than one second
// of budget, never push the provider past 100 per second per channel. Two
// independent measurements agree: the provider's own sliding-window counter,
// and the arrival times recorded by the wrapper (which count every request,
// not only accepted ones). The provider's ceiling is 100, so a worker without
// a shared limit shows up as rate violations.
func TestPeakRateAtProviderStaysWithinTheCeiling(t *testing.T) {
	const users = 300 // per channel: more than three seconds of budget at 90/s
	e := newEnv(t, providerapi.FaultConfig{Seed: 2, LatencyMS: 5, RateCeiling: 100}, fastConfig())
	e.startWorkers(3)

	e.seedUsers(users)
	camp := e.newCampaign()
	start := time.Now()
	e.enqueue(camp, channel.SMS, 1, users)
	e.enqueue(camp, channel.Email, 1, users)
	e.waitAllFinal(camp, 2*users, 2*time.Minute)
	t.Logf("%d messages in %s", 2*users, time.Since(start).Round(time.Millisecond))

	msgs := e.messages(camp)
	for _, m := range msgs {
		if m.Status != "sent" {
			t.Errorf("message %s (%s) ended %s: %s", m.ID, m.Channel, m.Status, m.LastError)
		}
	}
	e.assertSentMatchesProvider(camp, msgs)

	stats := e.providerStats()
	for _, ch := range channel.All() {
		cs := channelStats(stats, ch)
		arrivals := e.prov.arrivals(ch)
		peak := peakPerSecond(arrivals)
		t.Logf("%s: %d requests, peak %d in one second (arrivals), provider max observed %d, violations %d",
			ch, len(arrivals), peak, cs.MaxObservedRate, cs.RateViolations)
		if len(arrivals) < users {
			t.Errorf("%s: only %d requests, the test did not generate load", ch, len(arrivals))
		}
		if peak > 100 {
			t.Errorf("%s: %d requests arrived within one second, ceiling is 100", ch, peak)
		}
		if cs.MaxObservedRate > 100 {
			t.Errorf("%s: provider measured %d accepted in one second, ceiling is 100", ch, cs.MaxObservedRate)
		}
		if cs.RateViolations != 0 {
			t.Errorf("%s: provider rejected %d requests for exceeding its ceiling", ch, cs.RateViolations)
		}
		// The channel was kept busy: the limit was actually reached, not
		// avoided by sending slowly.
		if peak < 50 {
			t.Errorf("%s: peak of %d per second never approached the limit", ch, peak)
		}
	}
}
