package mockprovider_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/mockprovider"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

// t0 is a whole second, so a Retry-After in seconds and one as an HTTP date
// (which has no sub-second part) point at the same moment.
var t0 = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

func startProvider(t *testing.T, cfg providerapi.FaultConfig) (*httptest.Server, *platform.FakeClock) {
	t.Helper()
	if cfg.RateCeiling == 0 {
		cfg.RateCeiling = 100
	}
	clock := platform.NewFakeClock(t0)
	srv := httptest.NewServer(mockprovider.New(cfg, clock))
	t.Cleanup(srv.Close)
	return srv, clock
}

// result is one send as the client saw it. err is set when the connection
// was closed without a response.
type result struct {
	status int
	header http.Header
	body   []byte
	err    error
}

// noKeepAlive gives every request its own connection. Go's transport
// transparently retries a request that carries an Idempotency-Key when a
// reused connection dies before a response; that would hide a drop from
// these tests.
func noKeepAlive(srv *httptest.Server) *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
}

func send(client *http.Client, srv *httptest.Server, path, key string, body any) result {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(b))
	req.Header.Set(providerapi.HeaderIdempotencyKey, key)
	resp, err := client.Do(req)
	if err != nil {
		return result{err: err}
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	return result{status: resp.StatusCode, header: resp.Header, body: out, err: err}
}

func smsReq(i int) providerapi.SMSRequest {
	return providerapi.SMSRequest{CampaignID: campA, To: fmt.Sprintf("+90555%07d", i), Body: "Hi"}
}

func setConfig(t *testing.T, srv *httptest.Server, c providerapi.FaultConfig) {
	t.Helper()
	if resp, body := post(t, srv, providerapi.PathAdminConfig, "", c); resp.StatusCode != http.StatusOK {
		t.Fatalf("set config: %d %s", resp.StatusCode, body)
	}
}

// outcomes sends n sequential requests with distinct keys and summarises
// each as a status code or "drop".
func outcomes(t *testing.T, srv *httptest.Server, n int) []string {
	t.Helper()
	client := noKeepAlive(srv)
	var got []string
	for i := range n {
		r := send(client, srv, providerapi.PathSMS, fmt.Sprintf("k-%d", i), smsReq(i))
		switch {
		case r.err != nil:
			got = append(got, "drop")
		default:
			got = append(got, strconv.Itoa(r.status))
		}
	}
	return got
}

func TestFaultsReproduceFromSeed(t *testing.T) {
	cfg := providerapi.FaultConfig{Seed: 42, ErrorRate: 0.2, ThrottleRate: 0.2, DropRate: 0.2, RetryAfterMS: 1000}
	const n = 60

	run := func(cfg providerapi.FaultConfig) []string {
		srv, _ := startProvider(t, cfg)
		return outcomes(t, srv, n)
	}
	first := run(cfg)
	if again := run(cfg); !slices.Equal(first, again) {
		t.Errorf("same seed, different outcomes:\n%v\n%v", first, again)
	}
	other := cfg
	other.Seed = 43
	if different := run(other); slices.Equal(first, different) {
		t.Errorf("a different seed gave identical outcomes: %v", first)
	}
	// The run must actually have exercised every fault, or equality proves nothing.
	for _, want := range []string{"202", "429", "drop"} {
		if !slices.Contains(first, want) {
			t.Errorf("no %q outcome in %v", want, first)
		}
	}
	if !slices.Contains(first, "500") && !slices.Contains(first, "503") {
		t.Errorf("no 5xx outcome in %v", first)
	}

	// Reset restarts the sequence from the seed.
	srv, _ := startProvider(t, cfg)
	before := outcomes(t, srv, n)
	if resp, _ := post(t, srv, providerapi.PathAdminReset, "", struct{}{}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("reset: %d", resp.StatusCode)
	}
	if after := outcomes(t, srv, n); !slices.Equal(before, after) {
		t.Errorf("outcomes after reset differ:\n%v\n%v", before, after)
	}
}

func TestThrottleAlternatesRetryAfterFormats(t *testing.T) {
	for name, tc := range map[string]struct {
		retryAfterMS int
		want         time.Duration // when the client may retry, from now
	}{
		"whole seconds": {retryAfterMS: 2000, want: 2 * time.Second},
		"rounded up":    {retryAfterMS: 1500, want: 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := startProvider(t, providerapi.FaultConfig{ThrottleRate: 1, RetryAfterMS: tc.retryAfterMS})
			client := noKeepAlive(srv)
			for i := range 4 {
				r := send(client, srv, providerapi.PathSMS, fmt.Sprintf("k-%d", i), smsReq(i))
				if r.err != nil || r.status != http.StatusTooManyRequests || errorCode(t, r.body) != "throttled" {
					t.Fatalf("request %d: %+v", i, r)
				}
				v := r.header.Get(providerapi.HeaderRetryAfter)
				var retryAt time.Time
				if i%2 == 0 { // delta-seconds
					secs, err := strconv.Atoi(v)
					if err != nil {
						t.Fatalf("request %d: Retry-After %q is not delta-seconds", i, v)
					}
					retryAt = t0.Add(time.Duration(secs) * time.Second)
				} else { // HTTP date
					var err error
					if retryAt, err = http.ParseTime(v); err != nil {
						t.Fatalf("request %d: Retry-After %q is not an HTTP date: %v", i, v, err)
					}
				}
				if !retryAt.Equal(t0.Add(tc.want)) {
					t.Errorf("request %d: Retry-After %q means %v, want %v", i, v, retryAt, t0.Add(tc.want))
				}
			}
			var ds providerapi.Deliveries
			getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
			if len(ds.Deliveries) != 0 {
				t.Errorf("a throttled request was recorded: %+v", ds.Deliveries)
			}
		})
	}
}

func TestServerErrorsAreNotRecorded(t *testing.T) {
	srv, _ := startProvider(t, providerapi.FaultConfig{Seed: 3, ErrorRate: 1, RetryAfterMS: 3000})
	client := noKeepAlive(srv)
	seen := map[int]bool{}
	for i := range 24 {
		r := send(client, srv, providerapi.PathSMS, fmt.Sprintf("k-%d", i), smsReq(i))
		if r.err != nil {
			t.Fatalf("request %d: %v", i, r.err)
		}
		seen[r.status] = true
		switch r.status {
		case http.StatusInternalServerError:
			if errorCode(t, r.body) != "internal" {
				t.Errorf("500 body %s", r.body)
			}
		case http.StatusServiceUnavailable:
			if errorCode(t, r.body) != "unavailable" || r.header.Get(providerapi.HeaderRetryAfter) != "3" {
				t.Errorf("503: body %s, Retry-After %q", r.body, r.header.Get(providerapi.HeaderRetryAfter))
			}
		default:
			t.Fatalf("request %d: status %d, want 500 or 503", i, r.status)
		}
	}
	if !seen[500] || !seen[503] {
		t.Errorf("statuses seen = %v, want both 500 and 503", seen)
	}
	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 0 {
		t.Errorf("a failed request was recorded: %+v", ds.Deliveries)
	}
}

func TestLatencyAndSpikesUseTheClock(t *testing.T) {
	srv, clock := startProvider(t, providerapi.FaultConfig{LatencyMS: 30, SpikeRate: 0, SpikeLatencyMS: 700})
	client := noKeepAlive(srv)
	if r := send(client, srv, providerapi.PathSMS, "k-1", smsReq(1)); r.status != http.StatusAccepted {
		t.Fatalf("send: %+v", r)
	}
	if got := clock.Now().Sub(t0); got != 30*time.Millisecond {
		t.Errorf("clock advanced %v, want the 30ms latency", got)
	}

	setConfig(t, srv, providerapi.FaultConfig{LatencyMS: 30, SpikeRate: 1, SpikeLatencyMS: 700, RateCeiling: 100})
	before := clock.Now()
	if r := send(client, srv, providerapi.PathSMS, "k-2", smsReq(2)); r.status != http.StatusAccepted {
		t.Fatalf("send: %+v", r)
	}
	if got := clock.Now().Sub(before); got != 700*time.Millisecond {
		t.Errorf("clock advanced %v, want the 700ms spike", got)
	}
	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 2 || !ds.Deliveries[1].AcceptedAt.Equal(before.Add(700*time.Millisecond)) {
		t.Errorf("deliveries = %+v", ds.Deliveries)
	}
}

// A drop records the message, then closes the connection without a response.
// The retry with the same key is a replay of the response that was lost.
func TestDropRecordsTheMessageAndClosesWithoutAResponse(t *testing.T) {
	srv, _ := startProvider(t, providerapi.FaultConfig{DropRate: 1})
	client := noKeepAlive(srv)
	req := smsReq(1)

	r := send(client, srv, providerapi.PathSMS, "key-1", req)
	if r.err == nil {
		t.Fatalf("the client got a response (%d %s), want a closed connection", r.status, r.body)
	}
	if r.status != 0 {
		t.Errorf("status = %d, want none", r.status)
	}

	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 1 || ds.Deliveries[0].IdempotencyKey != "key-1" || ds.Deliveries[0].To != req.To {
		t.Fatalf("deliveries = %+v, want the dropped message recorded", ds.Deliveries)
	}
	var stats providerapi.Stats
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if s := stats.SMS; s.Dropped != 1 || s.UniqueDeliveries != 1 || s.Accepted != 0 || s.Replays != 0 {
		t.Errorf("sms stats after drop = %+v", s)
	}

	setConfig(t, srv, providerapi.FaultConfig{RateCeiling: 100})
	retry := send(client, srv, providerapi.PathSMS, "key-1", req)
	if retry.err != nil || retry.status != http.StatusAccepted || retry.header.Get(providerapi.HeaderReplayed) != "true" {
		t.Fatalf("retry: %+v", retry)
	}
	var accepted providerapi.Accepted
	if err := json.Unmarshal(retry.body, &accepted); err != nil || accepted.ID != ds.Deliveries[0].ID {
		t.Errorf("retry body %s, want the recorded delivery's ID %s", retry.body, ds.Deliveries[0].ID)
	}
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if s := stats.SMS; s.UniqueDeliveries != 1 || s.Accepted != 1 || s.Replays != 1 || s.Dropped != 1 || s.DuplicateDeliveries != 0 {
		t.Errorf("sms stats after retry = %+v", s)
	}
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 1 {
		t.Errorf("deliveries after retry = %d, want still 1", len(ds.Deliveries))
	}
}

// Many requests with one key at once: exactly one delivery, the rest replays.
func TestConcurrentRequestsWithOneKeyMakeOneDelivery(t *testing.T) {
	srv, _ := startProvider(t, providerapi.FaultConfig{})
	const n = 60
	req := smsReq(1)
	var (
		wg       sync.WaitGroup
		start    = make(chan struct{})
		results  = make([]result, n)
		client   = srv.Client()
		replayed int
	)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i] = send(client, srv, providerapi.PathSMS, "same-key", req)
		}()
	}
	close(start)
	wg.Wait()

	ids := map[string]bool{}
	for i, r := range results {
		if r.err != nil || r.status != http.StatusAccepted {
			t.Fatalf("request %d: %+v", i, r)
		}
		if r.header.Get(providerapi.HeaderReplayed) == "true" {
			replayed++
		}
		var a providerapi.Accepted
		if err := json.Unmarshal(r.body, &a); err != nil {
			t.Fatal(err)
		}
		ids[a.ID] = true
	}
	if len(ids) != 1 || replayed != n-1 {
		t.Errorf("distinct IDs = %d, replayed = %d, want 1 and %d", len(ids), replayed, n-1)
	}
	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 1 {
		t.Errorf("deliveries = %d, want exactly 1", len(ds.Deliveries))
	}
	var stats providerapi.Stats
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if s := stats.SMS; s.UniqueDeliveries != 1 || s.Replays != n-1 || s.Accepted != n || s.DuplicateDeliveries != 0 {
		t.Errorf("sms stats = %+v", s)
	}
}

// Concurrent requests with one key but different payloads: one wins, the
// others are 422, and only the winner is delivered.
func TestConcurrentSameKeyDifferentPayloadsMakeOneDelivery(t *testing.T) {
	srv, _ := startProvider(t, providerapi.FaultConfig{})
	const n = 30
	var (
		wg      sync.WaitGroup
		start   = make(chan struct{})
		results = make([]result, n)
	)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i] = send(srv.Client(), srv, providerapi.PathSMS, "same-key", providerapi.SMSRequest{CampaignID: campA, To: "+905550000001", Body: fmt.Sprintf("copy %d", i)})
		}()
	}
	close(start)
	wg.Wait()
	accepted, rejected := 0, 0
	for _, r := range results {
		switch r.status {
		case http.StatusAccepted:
			accepted++
		case http.StatusUnprocessableEntity:
			rejected++
		default:
			t.Errorf("unexpected result %+v", r)
		}
	}
	if accepted != 1 || rejected != n-1 {
		t.Errorf("accepted = %d, 422 = %d, want 1 and %d", accepted, rejected, n-1)
	}
	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 1 {
		t.Errorf("deliveries = %d, want 1", len(ds.Deliveries))
	}
}

// The ceiling is a sliding one-second window per channel. Above it the
// provider answers 429 rate_limited and counts a violation; the measured peak
// never exceeds the ceiling.
func TestCeilingRejectsAboveLimitAndReportsPeak(t *testing.T) {
	srv, clock := startProvider(t, providerapi.FaultConfig{RateCeiling: 100})
	client := srv.Client()

	for i := range 105 {
		r := send(client, srv, providerapi.PathSMS, fmt.Sprintf("k-%d", i), smsReq(i))
		if i < 100 {
			if r.status != http.StatusAccepted {
				t.Fatalf("request %d: %+v, want 202", i, r)
			}
			continue
		}
		if r.status != http.StatusTooManyRequests || errorCode(t, r.body) != "rate_limited" {
			t.Fatalf("request %d: %d %s, want 429 rate_limited", i, r.status, r.body)
		}
		if got := r.header.Get(providerapi.HeaderRetryAfter); got != "1" {
			t.Errorf("request %d: Retry-After = %q, want 1", i, got)
		}
	}
	var stats providerapi.Stats
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if s := stats.SMS; s.Accepted != 100 || s.UniqueDeliveries != 100 || s.RateViolations != 5 || s.MaxObservedRate != 100 {
		t.Errorf("sms stats = %+v", s)
	}
	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 100 {
		t.Errorf("deliveries = %d, a rejected send must not be recorded", len(ds.Deliveries))
	}

	// The other channel has its own window.
	if r := send(client, srv, providerapi.PathEmail, "e-1", providerapi.EmailRequest{CampaignID: campA, To: "a@example.test", Subject: "s", Body: "b"}); r.status != http.StatusAccepted {
		t.Errorf("email while sms is saturated: %+v", r)
	}

	// Sliding: an accept at t0 leaves the window exactly one second later.
	clock.Advance(999 * time.Millisecond)
	if r := send(client, srv, providerapi.PathSMS, "late-1", smsReq(1000)); r.status != http.StatusTooManyRequests {
		t.Errorf("at +999ms: status %d, want 429", r.status)
	}
	clock.Advance(time.Millisecond)
	if r := send(client, srv, providerapi.PathSMS, "late-2", smsReq(1001)); r.status != http.StatusAccepted {
		t.Errorf("at +1s: %+v, want 202", r)
	}
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if stats.SMS.MaxObservedRate != 100 {
		t.Errorf("peak = %d, want 100 (never above the ceiling)", stats.SMS.MaxObservedRate)
	}
}

// A request whose response is dropped still reached the provider, so it uses
// up ceiling and shows in the measured peak.
func TestDroppedRequestsCountTowardTheCeiling(t *testing.T) {
	srv, _ := startProvider(t, providerapi.FaultConfig{DropRate: 1, RateCeiling: 2})
	client := noKeepAlive(srv)
	for i := range 2 {
		if r := send(client, srv, providerapi.PathSMS, fmt.Sprintf("k-%d", i), smsReq(i)); r.err == nil {
			t.Fatalf("request %d got a response: %+v", i, r)
		}
	}
	if r := send(client, srv, providerapi.PathSMS, "k-2", smsReq(2)); r.status != http.StatusTooManyRequests {
		t.Fatalf("third request: %+v, want 429", r)
	}
	var stats providerapi.Stats
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if s := stats.SMS; s.MaxObservedRate != 2 || s.RateViolations != 1 || s.Dropped != 2 {
		t.Errorf("sms stats = %+v", s)
	}
}
