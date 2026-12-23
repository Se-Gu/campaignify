package reliability

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

const consentUsers = 40

// revokeConsent withdraws consent for three groups of users after their
// messages were enqueued:
//
//	users  1-5   sms opt-in withdrawn   (email still allowed)
//	users  6-10  email opt-in withdrawn (sms still allowed)
//	users 11-15  gdpr opt-in withdrawn  (every channel)
func (e *env) revokeConsent() {
	e.t.Helper()
	e.exec(`UPDATE users SET sms_optin = false, consent_updated_at = now() WHERE id BETWEEN 1 AND 5`)
	e.exec(`UPDATE users SET email_optin = false, consent_updated_at = now() WHERE id BETWEEN 6 AND 10`)
	e.exec(`UPDATE users SET gdpr_optin = false, consent_updated_at = now() WHERE id BETWEEN 11 AND 15`)
}

func consentRevoked(m msg) bool {
	switch {
	case m.UserID >= 11 && m.UserID <= 15:
		return true
	case m.Channel == channel.SMS && m.UserID <= 5:
		return true
	case m.Channel == channel.Email && m.UserID >= 6 && m.UserID <= 10:
		return true
	}
	return false
}

// assertConsentHonoured checks the outcome of revokeConsent. Revoked messages
// are dropped with reason consent_revoked, are absent from the provider's
// deliveries, and no request for them reached the provider after `since`
// (the zero time: none at all). Everyone else is sent exactly once.
func (e *env) assertConsentHonoured(msgs []msg, since time.Time) {
	e.t.Helper()
	byKey := e.deliveriesByKey()
	requests := e.prov.requestsByKey()
	dropped, sent := 0, 0
	for _, m := range msgs {
		if consentRevoked(m) {
			dropped++
			if m.Status != "dropped" || m.DropReason != "consent_revoked" {
				e.t.Errorf("user %d on %s revoked consent but the message is %s (drop reason %q)", m.UserID, m.Channel, m.Status, m.DropReason)
			}
			if _, reached := byKey[m.ID.String()]; reached {
				e.t.Errorf("user %d on %s revoked consent, yet the provider accepted the message", m.UserID, m.Channel)
			}
			for _, r := range requests[m.ID.String()] {
				if r.At.After(since) {
					e.t.Errorf("user %d on %s revoked consent, yet a request for it reached the provider at %s (after the revocation)",
						m.UserID, m.Channel, r.At.Format("05.000"))
				}
			}
			continue
		}
		sent++
		if m.Status != "sent" {
			e.t.Errorf("user %d on %s kept consent but the message is %s: %s", m.UserID, m.Channel, m.Status, m.LastError)
		}
	}
	if len(byKey) != sent {
		e.t.Errorf("provider holds %d deliveries, want %d (every message with consent, once)", len(byKey), sent)
	}
	e.t.Logf("%d messages dropped for consent, %d sent", dropped, sent)
}

// Consent revoked after the messages were enqueued and before any worker
// touched them: the send-time check drops them, and the provider is never
// contacted for them. A user who revoked one channel still gets the other.
func TestConsentRevokedAfterEnqueueIsDroppedAndNeverReachesProvider(t *testing.T) {
	e := newEnv(t, providerapi.FaultConfig{Seed: 6, LatencyMS: 2, RateCeiling: 100}, fastConfig())
	e.seedUsers(consentUsers)
	camp := e.newCampaign()
	e.enqueue(camp, channel.SMS, 1, consentUsers)
	e.enqueue(camp, channel.Email, 1, consentUsers)

	e.revokeConsent() // committed before the first worker starts
	e.startWorkers(3)
	e.waitAllFinal(camp, 2*consentUsers, 2*time.Minute)

	e.assertConsentHonoured(e.messages(camp), time.Time{})
}

// Consent revoked while a message is waiting to be retried: the retry
// re-checks consent and drops it instead of sending.
//
// The provider fails every request with a 500 (without recording anything)
// until the test opens the gate, so every message sits in retrying. Consent is
// revoked, the provider is quiet, and only then does the gate open: any
// request for a revoked message after that moment is a consent breach.
func TestConsentRevokedWhileRetryingIsDropped(t *testing.T) {
	cfg := fastConfig()
	// The gate stays closed for several retries: enough attempts, and a
	// backoff slow enough that they do not run out while the test waits.
	cfg.MaxAttempts = 50
	cfg.BackoffBase = 200 * time.Millisecond
	cfg.BackoffCap = time.Second
	e := newEnv(t, providerapi.FaultConfig{Seed: 7, LatencyMS: 2, RateCeiling: 100}, cfg)
	e.prov.setBehaviour(func(arrival) action {
		return action{kind: respond, status: http.StatusInternalServerError}
	})
	e.startWorkers(3)

	e.seedUsers(consentUsers)
	camp := e.newCampaign()
	e.enqueue(camp, channel.SMS, 1, consentUsers)
	e.enqueue(camp, channel.Email, 1, consentUsers)

	// Every message has had at least one 500 (a second attempt starts only
	// after the first failed) and none is final. They are not
	// all "retrying" at one instant: under the rate limit some always wait for
	// a token in "sending" (found at Gate 5). Consent is re-checked after the
	// token, so those are covered too.
	waitFor(t, 60*time.Second, "every message to have failed at least once", func() bool {
		var n int
		if err := e.pool.QueryRow(context.Background(),
			`SELECT count(*) FROM messages WHERE campaign_id = $1 AND attempts >= 2
			   AND status IN ('sending', 'retrying')`, camp).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 2*consentUsers
	})
	e.revokeConsent()
	revokedAt := time.Now()
	waitFor(t, 10*time.Second, "no request in flight at the provider", func() bool {
		return e.prov.inflightTotal() == 0
	})
	e.prov.setBehaviour(nil) // open the gate: the mock provider accepts again

	e.waitAllFinal(camp, 2*consentUsers, 3*time.Minute)
	e.assertConsentHonoured(e.messages(camp), revokedAt)
}
