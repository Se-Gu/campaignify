package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

type pinger func(ctx context.Context) error

func (p pinger) Ping(ctx context.Context) error { return p(ctx) }

func healthy(context.Context) error { return nil }

func readyz(t *testing.T, postgres Pinger, valkeyAddr string) (int, []string) {
	t.Helper()
	client := platform.NewValkey(valkeyAddr)
	t.Cleanup(func() { _ = client.Close() })
	mux := http.NewServeMux()
	platform.MountHealth(mux, ReadinessChecks(postgres, client)...)
	rec := serve(mux, "GET", "/readyz", "")
	var body struct {
		Status string   `json:"status"`
		Failed []string `json:"failed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("readyz body %q: %v", rec.Body.Bytes(), err)
	}
	return rec.Code, body.Failed
}

// /readyz is 200 only when Postgres and Valkey both answer, and names the
// dependency that does not.
func TestReadyzChecksPostgresAndValkey(t *testing.T) {
	vk, _ := testenv.Valkey(t)
	addr := vk.Options().Addr
	const nothingListens = "127.0.0.1:1"
	down := errors.New("connection refused")

	for _, tc := range []struct {
		name       string
		postgres   pinger
		valkey     string
		wantStatus int
		wantFailed []string
	}{
		{"both up", healthy, addr, http.StatusOK, nil},
		{"postgres down", func(context.Context) error { return down }, addr, http.StatusServiceUnavailable, []string{"postgres"}},
		{"valkey down", healthy, nothingListens, http.StatusServiceUnavailable, []string{"valkey"}},
		{"both down", func(context.Context) error { return down }, nothingListens, http.StatusServiceUnavailable, []string{"postgres", "valkey"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, failed := readyz(t, tc.postgres, tc.valkey)
			if status != tc.wantStatus || !reflect.DeepEqual(failed, tc.wantFailed) && len(failed)+len(tc.wantFailed) > 0 {
				t.Errorf("/readyz = %d failed %v, want %d failed %v", status, failed, tc.wantStatus, tc.wantFailed)
			}
		})
	}
}

// /metrics serves every metric of architecture §6.6 in the Prometheus text
// format, next to the Go runtime metrics.
func TestMetricsEndpointServesEverySpecifiedMetric(t *testing.T) {
	reg, m := platform.NewRegistry()
	m.Messages.WithLabelValues("sms", "sent").Inc()
	m.ProviderResponses.WithLabelValues("202").Inc()
	m.Retries.WithLabelValues(platform.RetryReasonThrottled).Inc()
	m.RateLimitWait.Observe(0.01)
	m.QueueDepth.WithLabelValues("sms").Set(7)
	m.LLMRequests.WithLabelValues("segment", platform.LLMOutcomeOK).Inc()
	m.LLMValidationFailures.WithLabelValues("content", "too_long").Inc()

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", MetricsHandler(reg))
	rec := serve(mux, "GET", "/metrics", "")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("status %d, Content-Type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	for _, want := range []string{
		`messages_total{channel="sms",status="sent"} 1`,
		`provider_responses_total{code="202"} 1`,
		`retries_total{reason="throttled"} 1`,
		`ratelimit_wait_seconds_count 1`,
		`queue_depth{channel="sms"} 7`,
		`llm_requests_total{kind="segment",outcome="ok"} 1`,
		`llm_validation_failures_total{kind="content",rule="too_long"} 1`,
		`go_goroutines`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}

// --- body limits ------------------------------------------------------------------

func requireTooLarge(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	var resp ErrorResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != http.StatusBadRequest || resp.Error.Code != CodeInvalidRequest ||
		!strings.Contains(resp.Error.Message, "bytes") {
		t.Errorf("%s: %d %s, want 400 invalid_request naming the limit", what, rec.Code, rec.Body.Bytes())
	}
}

// An oversized body is refused on every route that takes one, whether its
// length is declared or not, and never reaches the service.
func TestOversizedBodiesAreRejectedEverywhere(t *testing.T) {
	var calls atomic.Int32
	count := func() { calls.Add(1) }
	svc := &fakeService{}
	svc.create = func(context.Context, string) (campaign.Campaign, error) { count(); return campaign.Campaign{}, nil }
	svc.generateSegment = func(context.Context, uuid.UUID) (campaign.Campaign, error) {
		count()
		return campaign.Campaign{}, nil
	}
	svc.approve = func(context.Context, uuid.UUID, int) (campaign.ApproveResult, error) {
		count()
		return campaign.ApproveResult{}, nil
	}
	edit := func(context.Context, uuid.UUID, json.RawMessage) (campaign.Campaign, error) {
		count()
		return campaign.Campaign{}, nil
	}
	svc.updateSegment = edit
	svc.updateContent = edit
	svc.setConsent = func(context.Context, int64, campaign.ConsentPatch) (campaign.Consent, error) {
		count()
		return campaign.Consent{}, nil
	}
	h := New(svc, nil, Options{})
	path := "/api/campaigns/" + fixtureID
	huge := strings.Repeat("x", MaxBodyBytes+1)
	padded := `{"brief":"` + strings.Repeat("a", MaxBodyBytes) + `"}`

	routes := []struct{ name, method, path string }{
		{"create", "POST", "/api/campaigns"},
		{"generate segment (body never read)", "POST", path + "/segment/generate"},
		{"approve", "POST", path + "/approve"},
		{"update segment", "PUT", path + "/segment"},
		{"update content", "PUT", path + "/content"},
		{"consent", "PATCH", "/api/users/17/consent"},
	}
	for _, rt := range routes {
		// Declared length.
		requireTooLarge(t, rt.name+", declared", serve(h, rt.method, rt.path, huge))

		// Unknown length (chunked): the cap applies while reading.
		if strings.Contains(rt.name, "never read") {
			continue // a handler that ignores its body has nothing to cap
		}
		req := httptest.NewRequest(rt.method, rt.path, io.NopCloser(strings.NewReader(padded)))
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		requireTooLarge(t, rt.name+", chunked", rec)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the service was called %d times for oversized bodies", n)
	}
}

// A body exactly at the limit is accepted: the cap is not off by one.
func TestBodyAtTheLimitIsAccepted(t *testing.T) {
	var got int
	svc := &fakeService{updateSegment: func(_ context.Context, _ uuid.UUID, raw json.RawMessage) (campaign.Campaign, error) {
		got = len(raw)
		return fixtureCampaign(t, "campaign-draft.json"), nil
	}}
	body := strings.Repeat(" ", MaxBodyBytes-2) + "{}"
	rec := serve(New(svc, nil, Options{}), "PUT", "/api/campaigns/"+fixtureID+"/segment", body)
	if rec.Code != http.StatusOK || got != MaxBodyBytes {
		t.Errorf("status %d, service got %d bytes; want 200 and %d", rec.Code, got, MaxBodyBytes)
	}
}

// --- progress stream lifetime --------------------------------------------------------

// The progress handler returns as soon as the client goes away, and stops
// polling the service: no goroutine or ticker outlives the request.
func TestProgressStreamStopsWhenTheClientDisconnects(t *testing.T) {
	snap := campaign.ProgressSnapshot{CampaignID: uuid.MustParse(fixtureID), Status: campaign.StatusSending}
	var polls atomic.Int32
	svc := &fakeService{progress: func(context.Context, uuid.UUID) (campaign.ProgressSnapshot, error) {
		polls.Add(1)
		return snap, nil
	}}
	h := New(svc, nil, Options{ProgressInterval: time.Millisecond, KeepaliveInterval: time.Hour})

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "/api/campaigns/"+fixtureID+"/progress", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()

	// Wait until the stream is polling, then hang up.
	for polls.Load() < 3 {
		select {
		case <-done:
			t.Fatal("the stream ended on its own while the campaign is still sending")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the progress handler did not return after the client disconnected")
	}
	after := polls.Load()
	time.Sleep(20 * time.Millisecond) // 20 poll intervals: a leaked ticker would poll again
	if now := polls.Load(); now != after {
		t.Errorf("the service was polled %d more times after the handler returned", now-after)
	}
}
