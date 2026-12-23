package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// AmbiguousNote is in last_error when attempts or the deadline ran out after
// an error that came once the request was written: the provider may have
// accepted the message even though we never saw the answer (D6). The message
// is never resent under a new key, so this text is all the operator gets.
const AmbiguousNote = "the provider may have accepted the message"

// outcomeKind is the class of one provider attempt (architecture §6.3).
type outcomeKind int

const (
	outcomeSuccess   outcomeKind = iota // 2xx, replays included
	outcomeRetryable                    // 5xx, timeout, connection error, 429
	outcomePermanent                    // any other 4xx
)

// outcome is what one attempt told us.
type outcome struct {
	Kind outcomeKind
	// HTTPStatus is 0 when no response arrived.
	HTTPStatus int
	// Err describes a retryable or permanent outcome. It is stored in
	// messages.last_error, so it must never contain a recipient address.
	Err error
	// Reason is the retries_total label of a retryable outcome.
	Reason string
	// Ambiguous: the error came after the request was fully written, so the
	// provider may have accepted the message. Always retried with the same
	// key.
	Ambiguous bool
	// Throttled: the provider asked for a wait (429, or 503, with a usable
	// Retry-After). The channel is paused and the job snoozed for
	// RetryAfter, which uses no attempt.
	Throttled  bool
	RetryAfter time.Duration
	// Capped: RetryAfter was cut to the cap.
	Capped bool
}

// classifyResponse classifies a received response. errCode is the provider's
// error code from the body, for the message only.
func classifyResponse(status int, errCode string, h http.Header, now time.Time, p retryPolicy) outcome {
	p = p.withDefaults()
	err := fmt.Errorf("provider returned %d %s", status, errCode)
	switch {
	case status >= 200 && status <= 299:
		return outcome{Kind: outcomeSuccess, HTTPStatus: status}
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		// 429 always carries Retry-After; 503 may. Without a usable one the
		// normal backoff applies.
		reason := platform.RetryReasonServerError
		if status == http.StatusTooManyRequests {
			reason = platform.RetryReasonThrottled
		}
		o := outcome{Kind: outcomeRetryable, HTTPStatus: status, Err: err, Reason: reason}
		if wait, capped, ok := parseRetryAfter(h.Get(providerapi.HeaderRetryAfter), now, p.RetryAfterCap); ok {
			o.Throttled, o.RetryAfter, o.Capped = true, wait, capped
			o.Reason = platform.RetryReasonThrottled
		}
		return o
	case status >= 500:
		return outcome{Kind: outcomeRetryable, HTTPStatus: status, Err: err, Reason: platform.RetryReasonServerError}
	case status >= 400:
		return outcome{Kind: outcomePermanent, HTTPStatus: status, Err: err}
	default:
		// 1xx and 3xx never reach us from a healthy provider (the client
		// follows redirects). Retrying is safe: same key.
		return outcome{Kind: outcomeRetryable, HTTPStatus: status, Err: err, Reason: platform.RetryReasonServerError}
	}
}

// classifyTransport classifies a failure with no response. wrote is true when
// the request was completely written before the failure (see traceWrite).
// Before that the provider cannot have processed it; after it, it may have
// (a timeout, a reset, EOF), so the outcome is ambiguous. Both are retried
// with the same key.
func classifyTransport(err error, wrote bool) outcome {
	o := outcome{Kind: outcomeRetryable, Err: err, Reason: platform.RetryReasonConnection}
	if wrote {
		o.Reason = platform.RetryReasonAmbiguous
		o.Ambiguous = true
	}
	return o
}

// transportCode is the provider_responses_total label of a transport error.
func transportCode(err error) string {
	var t interface{ Timeout() bool }
	if errors.As(err, &t) && t.Timeout() {
		return platform.ProviderCodeTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return platform.ProviderCodeTimeout
	}
	return platform.ProviderCodeConnection
}

// traceWrite returns a context that records, in the returned flag, whether
// net/http finished writing the request. WroteRequest fires once per attempt
// on a connection, with Err set when the write failed; only a clean write
// counts, because only then can the provider have the whole message.
func traceWrite(ctx context.Context) (context.Context, *atomic.Bool) {
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(true)
			}
		},
	}
	return httptrace.WithClientTrace(ctx, trace), &wrote
}
