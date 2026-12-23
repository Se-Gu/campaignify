package delivery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

var clockNow = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

// parseRetryAfter reads both formats, treats negative and past values as now,
// ignores garbage and caps absurd values.
func TestParseRetryAfter(t *testing.T) {
	const maxWait = 5 * time.Minute
	date := func(d time.Duration) string { return clockNow.Add(d).UTC().Format(http.TimeFormat) }
	tests := []struct {
		name       string
		value      string
		wantWait   time.Duration
		wantCapped bool
		wantOK     bool
	}{
		{"seconds", "7", 7 * time.Second, false, true},
		{"seconds with spaces", "  12 ", 12 * time.Second, false, true},
		{"explicit plus", "+3", 3 * time.Second, false, true},
		{"zero is now", "0", 0, false, true},
		{"negative is now", "-5", 0, false, true},
		{"huge negative is now", "-99999999999999999999999", 0, false, true},
		{"exactly the cap", "300", maxWait, false, true},
		{"just over the cap", "301", maxWait, true, true},
		{"huge seconds are capped", "86400", maxWait, true, true},
		{"overflowing seconds are capped", "99999999999999999999999", maxWait, true, true},
		{"http date in the future", date(42 * time.Second), 42 * time.Second, false, true},
		{"http date now", date(0), 0, false, true},
		{"http date in the past", date(-time.Hour), 0, false, true},
		{"http date far in the future is capped", date(48 * time.Hour), maxWait, true, true},
		{"rfc850 date", clockNow.Add(20 * time.Second).UTC().Format(time.RFC850), 20 * time.Second, false, true},
		{"empty", "", 0, false, false},
		{"blank", "   ", 0, false, false},
		{"garbage", "soon", 0, false, false},
		{"decimal is not delta-seconds", "1.5", 0, false, false},
		{"seconds with a unit", "5s", 0, false, false},
		{"sign only", "-", 0, false, false},
		{"hex", "0x10", 0, false, false},
		{"bad date", "Mon, 99 Foo 2026 25:61:61 GMT", 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wait, capped, ok := parseRetryAfter(tt.value, clockNow, maxWait)
			if wait != tt.wantWait || capped != tt.wantCapped || ok != tt.wantOK {
				t.Errorf("parseRetryAfter(%q) = (%v, capped %v, ok %v), want (%v, capped %v, ok %v)",
					tt.value, wait, capped, ok, tt.wantWait, tt.wantCapped, tt.wantOK)
			}
		})
	}
}

// The ceiling doubles from the base and stops at the cap; the delay is
// uniform in [0, ceiling) for any random value, and never exceeds the cap.
func TestBackoffBounds(t *testing.T) {
	p := retryPolicy{BackoffBase: time.Second, BackoffCap: time.Minute}
	wantCeiling := map[int]time.Duration{
		-3: time.Second, 0: time.Second, 1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second,
		4: 8 * time.Second, 5: 16 * time.Second, 6: 32 * time.Second, 7: time.Minute,
		8: time.Minute, 100: time.Minute, 1 << 30: time.Minute,
	}
	for attempt, want := range wantCeiling {
		if got := p.backoffCeiling(attempt); got != want {
			t.Errorf("ceiling(attempt %d) = %v, want %v", attempt, got, want)
		}
		if d := p.backoff(attempt, func() float64 { return 0 }); d != 0 {
			t.Errorf("attempt %d, random 0: delay %v, want 0", attempt, d)
		}
		half := p.backoff(attempt, func() float64 { return 0.5 })
		if half != want/2 {
			t.Errorf("attempt %d, random 0.5: delay %v, want %v", attempt, half, want/2)
		}
		// Out-of-range random values are clamped, never beyond the ceiling.
		for _, f := range []float64{1, 2, -1} {
			if d := p.backoff(attempt, func() float64 { return f }); d < 0 || d >= want {
				t.Errorf("attempt %d, random %v: delay %v outside [0, %v)", attempt, f, d, want)
			}
		}
	}
	// The zero policy is the production default.
	if got := (retryPolicy{}).backoffCeiling(3); got != 4*time.Second {
		t.Errorf("zero policy ceiling(3) = %v, want 4s", got)
	}
	// A cap below the base is raised to the base.
	if got := (retryPolicy{BackoffBase: 10 * time.Second, BackoffCap: time.Second}).backoffCeiling(5); got != 10*time.Second {
		t.Errorf("cap below base: ceiling = %v, want 10s", got)
	}
	// A cap near the int64 limit does not overflow.
	huge := retryPolicy{BackoffBase: time.Hour, BackoffCap: time.Duration(1<<63 - 1)}
	if got := huge.backoffCeiling(200); got <= 0 {
		t.Errorf("huge cap overflowed: %v", got)
	}
}

// Many draws stay inside the bounds of every attempt.
func TestBackoffJitterStaysInBounds(t *testing.T) {
	p := retryPolicy{BackoffBase: 500 * time.Millisecond, BackoffCap: 8 * time.Second}
	for attempt := 1; attempt <= 12; attempt++ {
		ceiling := p.backoffCeiling(attempt)
		for i := 0; i < 500; i++ {
			if d := p.backoff(attempt, randFloat); d < 0 || d >= ceiling {
				t.Fatalf("attempt %d: delay %v outside [0, %v)", attempt, d, ceiling)
			}
		}
	}
}

// Classification of received responses: success, retryable (5xx and 429),
// permanent (other 4xx), with Retry-After only on 429 and 503.
func TestClassifyResponse(t *testing.T) {
	p := retryPolicy{}
	hdr := func(v string) http.Header {
		h := http.Header{}
		if v != "" {
			h.Set(providerapi.HeaderRetryAfter, v)
		}
		return h
	}
	tests := []struct {
		name          string
		status        int
		retryAfter    string
		wantKind      outcomeKind
		wantThrottled bool
		wantWait      time.Duration
		wantReason    string
	}{
		{"202 accepted", 202, "", outcomeSuccess, false, 0, ""},
		{"200", 200, "", outcomeSuccess, false, 0, ""},
		{"204", 204, "", outcomeSuccess, false, 0, ""},
		{"429 seconds", 429, "3", outcomeRetryable, true, 3 * time.Second, platform.RetryReasonThrottled},
		{"429 date", 429, clockNow.Add(9 * time.Second).UTC().Format(http.TimeFormat), outcomeRetryable, true, 9 * time.Second, platform.RetryReasonThrottled},
		{"429 past date is now", 429, clockNow.Add(-time.Minute).UTC().Format(http.TimeFormat), outcomeRetryable, true, 0, platform.RetryReasonThrottled},
		{"429 negative is now", 429, "-1", outcomeRetryable, true, 0, platform.RetryReasonThrottled},
		{"429 huge is capped", 429, "100000", outcomeRetryable, true, 5 * time.Minute, platform.RetryReasonThrottled},
		{"429 garbage falls back to backoff", 429, "later", outcomeRetryable, false, 0, platform.RetryReasonThrottled},
		{"429 without header falls back to backoff", 429, "", outcomeRetryable, false, 0, platform.RetryReasonThrottled},
		{"503 with Retry-After", 503, "2", outcomeRetryable, true, 2 * time.Second, platform.RetryReasonThrottled},
		{"503 without", 503, "", outcomeRetryable, false, 0, platform.RetryReasonServerError},
		{"500", 500, "", outcomeRetryable, false, 0, platform.RetryReasonServerError},
		{"500 ignores Retry-After", 500, "5", outcomeRetryable, false, 0, platform.RetryReasonServerError},
		{"502", 502, "", outcomeRetryable, false, 0, platform.RetryReasonServerError},
		{"504", 504, "", outcomeRetryable, false, 0, platform.RetryReasonServerError},
		{"400", 400, "", outcomePermanent, false, 0, ""},
		{"401", 401, "", outcomePermanent, false, 0, ""},
		{"404", 404, "", outcomePermanent, false, 0, ""},
		{"422", 422, "", outcomePermanent, false, 0, ""},
		{"302 is not a success", 302, "", outcomeRetryable, false, 0, platform.RetryReasonServerError},
		{"101", 101, "", outcomeRetryable, false, 0, platform.RetryReasonServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := classifyResponse(tt.status, "code", hdr(tt.retryAfter), clockNow, p)
			if o.Kind != tt.wantKind || o.Throttled != tt.wantThrottled || o.RetryAfter != tt.wantWait || o.Reason != tt.wantReason {
				t.Errorf("classifyResponse(%d, %q) = kind %v throttled %v wait %v reason %q; want kind %v throttled %v wait %v reason %q",
					tt.status, tt.retryAfter, o.Kind, o.Throttled, o.RetryAfter, o.Reason,
					tt.wantKind, tt.wantThrottled, tt.wantWait, tt.wantReason)
			}
			if o.Ambiguous {
				t.Error("a received response is never ambiguous")
			}
			if o.HTTPStatus != tt.status {
				t.Errorf("HTTPStatus = %d", o.HTTPStatus)
			}
			if tt.wantKind != outcomeSuccess && (o.Err == nil || !strings.Contains(o.Err.Error(), strconv.Itoa(tt.status))) {
				t.Errorf("error %v should name the status", o.Err)
			}
		})
	}
	if o := classifyResponse(429, "", hdr("100000"), clockNow, p); !o.Capped {
		t.Error("a capped Retry-After must say so")
	}
}

// A transport error is ambiguous exactly when the request was written.
func TestClassifyTransport(t *testing.T) {
	err := errors.New("boom")
	o := classifyTransport(err, true)
	if o.Kind != outcomeRetryable || !o.Ambiguous || o.Reason != platform.RetryReasonAmbiguous || o.Throttled {
		t.Errorf("after the write: %+v", o)
	}
	if !strings.Contains(o.describe(), AmbiguousNote) {
		t.Errorf("describe() = %q, want the ambiguity note", o.describe())
	}
	o = classifyTransport(err, false)
	if o.Kind != outcomeRetryable || o.Ambiguous || o.Reason != platform.RetryReasonConnection {
		t.Errorf("before the write: %+v", o)
	}
	if strings.Contains(o.describe(), AmbiguousNote) {
		t.Errorf("describe() = %q must not claim ambiguity", o.describe())
	}
}

func TestTransportCode(t *testing.T) {
	if got := transportCode(context.DeadlineExceeded); got != platform.ProviderCodeTimeout {
		t.Errorf("deadline exceeded: %q", got)
	}
	if got := transportCode(fmt.Errorf("wrapped: %w", timeoutErr{})); got != platform.ProviderCodeTimeout {
		t.Errorf("timeout error: %q", got)
	}
	if got := transportCode(errors.New("connection refused")); got != platform.ProviderCodeConnection {
		t.Errorf("plain error: %q", got)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string { return "timeout" }
func (timeoutErr) Timeout() bool { return true }

// traceWrite sees the difference that matters: a connection that never opened
// (the provider cannot have the message) against one that dies after the
// request was written (it may have).
func TestTraceWriteDetectsAmbiguousErrors(t *testing.T) {
	do := func(url string, client *http.Client) (error, bool) {
		ctx, wrote := traceWrite(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"x":1}`))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err, wrote.Load()
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

	t.Run("connection refused: not written", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close() // nothing listens any more
		err, wrote := do("http://"+addr, client)
		if err == nil {
			t.Fatal("expected a connection error")
		}
		if wrote {
			t.Error("a refused connection must not count as written")
		}
		if o := classifyTransport(err, wrote); o.Ambiguous {
			t.Error("a refused connection is not ambiguous")
		}
	})

	t.Run("closed after the request was read: written", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				c.Close()
			}
		}))
		defer srv.Close()
		err, wrote := do(srv.URL, client)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !wrote {
			t.Error("the request was written before the connection closed")
		}
		if o := classifyTransport(err, wrote); !o.Ambiguous {
			t.Error("a drop after the write is ambiguous")
		}
	})

	t.Run("timeout while the provider is working: written", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
		}))
		defer srv.Close()
		defer close(release)
		short := &http.Client{Timeout: 200 * time.Millisecond, Transport: &http.Transport{DisableKeepAlives: true}}
		err, wrote := do(srv.URL, short)
		if err == nil {
			t.Fatal("expected a timeout")
		}
		if !wrote {
			t.Error("the request was written before the timeout")
		}
		if transportCode(err) != platform.ProviderCodeTimeout {
			t.Errorf("code = %q, want timeout (err %v)", transportCode(err), err)
		}
	})

	t.Run("a normal response is not an error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(202) }))
		defer srv.Close()
		err, wrote := do(srv.URL, client)
		if err != nil || !wrote {
			t.Errorf("err %v wrote %v", err, wrote)
		}
	})
}
