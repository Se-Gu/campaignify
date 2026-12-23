package delivery

import (
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// Defaults of the retry policy, the same as the platform config defaults
// (BACKOFF_BASE, BACKOFF_CAP, RETRY_AFTER_CAP). They apply when a field is
// zero, so a caller that builds Deps by hand gets production behaviour.
const (
	defaultBackoffBase   = time.Second
	defaultBackoffCap    = time.Minute
	defaultRetryAfterCap = 5 * time.Minute
)

// minSnooze is the shortest snooze we ask River for. A Retry-After of 0 (or
// in the past) means "retry now", but an immediate snooze against a provider
// that keeps answering 429 would spin; the rate limiter paces the retries
// either way, and this keeps the loop from running hot.
const minSnooze = 100 * time.Millisecond

// retryPolicy holds the delay maths of D5. Its zero value is the default.
type retryPolicy struct {
	BackoffBase   time.Duration
	BackoffCap    time.Duration
	RetryAfterCap time.Duration
}

func policyFromConfig(cfg platform.DeliveryConfig) retryPolicy {
	return retryPolicy{BackoffBase: cfg.BackoffBase, BackoffCap: cfg.BackoffCap, RetryAfterCap: cfg.RetryAfterCap}
}

func (p retryPolicy) withDefaults() retryPolicy {
	if p.BackoffBase <= 0 {
		p.BackoffBase = defaultBackoffBase
	}
	if p.BackoffCap <= 0 {
		p.BackoffCap = defaultBackoffCap
	}
	if p.BackoffCap < p.BackoffBase {
		p.BackoffCap = p.BackoffBase
	}
	if p.RetryAfterCap <= 0 {
		p.RetryAfterCap = defaultRetryAfterCap
	}
	return p
}

// backoffCeiling is the upper bound of the delay before retry number attempt
// (the attempt that just failed, counted from 1): base * 2^(attempt-1),
// capped. It never overflows.
func (p retryPolicy) backoffCeiling(attempt int) time.Duration {
	p = p.withDefaults()
	if attempt < 1 {
		attempt = 1
	}
	ceiling := p.BackoffBase
	for i := 1; i < attempt && ceiling < p.BackoffCap; i++ {
		ceiling *= 2 // cannot overflow: ceiling < BackoffCap <= MaxInt64 before doubling, and we cap below
		if ceiling <= 0 {
			ceiling = p.BackoffCap
		}
	}
	if ceiling > p.BackoffCap {
		ceiling = p.BackoffCap
	}
	return ceiling
}

// backoff returns the delay before the retry that follows failed attempt
// number attempt: exponential with full jitter, uniform in [0, ceiling).
// rnd returns a float in [0, 1).
func (p retryPolicy) backoff(attempt int, rnd func() float64) time.Duration {
	ceiling := p.backoffCeiling(attempt)
	f := rnd()
	if f < 0 || math.IsNaN(f) {
		f = 0
	}
	if f >= 1 {
		f = math.Nextafter(1, 0)
	}
	return time.Duration(f * float64(ceiling))
}

// parseRetryAfter reads a Retry-After header value, which is either
// delta-seconds or an HTTP-date (RFC 9110 §10.2.3), and returns the wait
// relative to now:
//
//   - ok is false for an empty or unparseable value, which the caller ignores;
//   - a negative number of seconds, or a date in the past, is 0 ("now");
//   - anything longer than maxWait is capped to maxWait, and capped is true.
func parseRetryAfter(value string, now time.Time, maxWait time.Duration) (wait time.Duration, capped, ok bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return 0, false, false
	}
	if isInteger(v) {
		n, err := strconv.ParseInt(v, 10, 64)
		switch {
		case err != nil && strings.HasPrefix(v, "-"):
			return 0, false, true // a huge negative number is still negative
		case err != nil:
			return maxWait, true, true // a huge positive number is absurd: cap it
		case n <= 0:
			return 0, false, true
		case n > int64(maxWait/time.Second):
			return maxWait, true, true
		default:
			return time.Duration(n) * time.Second, false, true
		}
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return 0, false, false
	}
	d := t.Sub(now)
	switch {
	case d <= 0:
		return 0, false, true
	case d > maxWait:
		return maxWait, true, true
	default:
		return d, false, true
	}
}

// isInteger reports whether v is an optionally signed run of ASCII digits.
func isInteger(v string) bool {
	if v != "" && (v[0] == '-' || v[0] == '+') {
		v = v[1:]
	}
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

// randFloat is the default random source of the jitter. math/rand/v2's
// top-level functions are safe for concurrent use.
func randFloat() float64 { return rand.Float64() }
