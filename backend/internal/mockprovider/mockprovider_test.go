package mockprovider_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/mockprovider"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/providerapi"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	clock := platform.NewFakeClock(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	srv := httptest.NewServer(mockprovider.New(providerapi.FaultConfig{RateCeiling: 100}, clock))
	t.Cleanup(srv.Close)
	return srv
}

func post(t *testing.T, srv *httptest.Server, path, key string, body any) (*http.Response, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set(providerapi.HeaderIdempotencyKey, key)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, out
}

func getJSON(t *testing.T, srv *httptest.Server, path string, v any) {
	t.Helper()
	resp, err := srv.Client().Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e providerapi.Error
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("error body %q: %v", body, err)
	}
	return e.Error.Code
}

// A repeated key with the same payload replays the original response and is
// not a second delivery: this is what makes a lost response safe to retry.
// Two campaign IDs for requests; the provider treats them as opaque strings.
const (
	campA = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	campB = "1b4e28ba-2fa1-41d2-883f-0016d3cca427"
)

func TestReplayedKeyReturnsOriginalResponseWithoutNewDelivery(t *testing.T) {
	srv := newServer(t)
	req := providerapi.SMSRequest{CampaignID: campA, To: "+905550000001", Body: "Hi Ada"}

	first, firstBody := post(t, srv, providerapi.PathSMS, "key-1", req)
	if first.StatusCode != http.StatusAccepted {
		t.Fatalf("first send: status %d, body %s", first.StatusCode, firstBody)
	}
	if first.Header.Get(providerapi.HeaderReplayed) != "" {
		t.Errorf("first send must not be marked replayed")
	}
	var accepted providerapi.Accepted
	if err := json.Unmarshal(firstBody, &accepted); err != nil || accepted.ID == "" || accepted.Status != "accepted" {
		t.Fatalf("first send body %s: %+v, %v", firstBody, accepted, err)
	}

	second, secondBody := post(t, srv, providerapi.PathSMS, "key-1", req)
	if second.StatusCode != http.StatusAccepted {
		t.Fatalf("replay: status %d, body %s", second.StatusCode, secondBody)
	}
	if got := second.Header.Get(providerapi.HeaderReplayed); got != "true" {
		t.Errorf("replay header = %q, want true", got)
	}
	if !bytes.Equal(firstBody, secondBody) {
		t.Errorf("replay body %s differs from original %s", secondBody, firstBody)
	}

	var stats providerapi.Stats
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	want := providerapi.ChannelStats{Accepted: 2, UniqueDeliveries: 1, Replays: 1, MaxObservedRate: 2}
	if stats.SMS != want {
		t.Errorf("sms stats = %+v, want %+v", stats.SMS, want)
	}
	if stats.Email != (providerapi.ChannelStats{}) {
		t.Errorf("email stats = %+v, want zero", stats.Email)
	}

	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries+"?channel=sms", &ds)
	if len(ds.Deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(ds.Deliveries))
	}
	d := ds.Deliveries[0]
	if d.ID != accepted.ID || d.IdempotencyKey != "key-1" || d.To != req.To || d.Body != req.Body || d.Channel != "sms" {
		t.Errorf("delivery = %+v", d)
	}
}

func TestSendWithoutIdempotencyKeyIsRejected(t *testing.T) {
	srv := newServer(t)
	resp, body := post(t, srv, providerapi.PathEmail, "", providerapi.EmailRequest{CampaignID: campA, To: "a@example.test", Subject: "s", Body: "b"})
	if resp.StatusCode != http.StatusBadRequest || errorCode(t, body) != "missing_idempotency_key" {
		t.Fatalf("status %d body %s, want 400 missing_idempotency_key", resp.StatusCode, body)
	}
	var stats providerapi.Stats
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if stats.Email.Accepted != 0 || stats.Email.UniqueDeliveries != 0 {
		t.Errorf("a rejected send was counted: %+v", stats.Email)
	}
}

func TestReusedKeyWithDifferentPayloadIsRejected(t *testing.T) {
	srv := newServer(t)
	if resp, body := post(t, srv, providerapi.PathSMS, "key-1", providerapi.SMSRequest{CampaignID: campA, To: "+905550000001", Body: "one"}); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("first send: %d %s", resp.StatusCode, body)
	}
	resp, body := post(t, srv, providerapi.PathSMS, "key-1", providerapi.SMSRequest{CampaignID: campA, To: "+905550000001", Body: "two"})
	if resp.StatusCode != http.StatusUnprocessableEntity || errorCode(t, body) != "idempotency_key_reused" {
		t.Fatalf("status %d body %s, want 422 idempotency_key_reused", resp.StatusCode, body)
	}
	var ds providerapi.Deliveries
	getJSON(t, srv, providerapi.PathAdminDeliveries, &ds)
	if len(ds.Deliveries) != 1 || ds.Deliveries[0].Body != "one" {
		t.Errorf("deliveries = %+v, want only the original", ds.Deliveries)
	}
}

func TestInvalidBodyIsRejected(t *testing.T) {
	srv := newServer(t)
	for name, body := range map[string]any{
		"unknown field":       map[string]string{"campaign_id": campA, "to": "+905550000001", "body": "x", "extra": "y"},
		"missing to":          providerapi.SMSRequest{CampaignID: campA, Body: "x"},
		"missing body":        providerapi.SMSRequest{CampaignID: campA, To: "+905550000001"},
		"missing campaign_id": providerapi.SMSRequest{To: "+905550000001", Body: "x"},
		"not json object":     "just a string",
	} {
		t.Run(name, func(t *testing.T) {
			resp, out := post(t, srv, providerapi.PathSMS, "k-"+name, body)
			if resp.StatusCode != http.StatusBadRequest || errorCode(t, out) != "invalid_request" {
				t.Fatalf("status %d body %s, want 400 invalid_request", resp.StatusCode, out)
			}
		})
	}
}

// The duplicate oracle counts one message (campaign + recipient) accepted
// under two keys, even with re-rendered copy. Identical copy from another
// campaign is a different message. Reset must clear every counter.
func TestDuplicateOracleAndReset(t *testing.T) {
	srv := newServer(t)
	req := providerapi.EmailRequest{CampaignID: campA, To: "a@example.test", Subject: "Hi", Body: "<p>Hi</p>"}
	otherCampaign := req
	otherCampaign.CampaignID = campB
	rerendered := req
	rerendered.Body = "<p>Hi again</p>"
	for key, body := range map[string]providerapi.EmailRequest{"k1": req, "k2": req, "k3": otherCampaign, "k4": rerendered} {
		if resp, out := post(t, srv, providerapi.PathEmail, key, body); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s: %d %s", key, resp.StatusCode, out)
		}
	}
	var stats providerapi.Stats
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	// k1, k2 and k4 are one message (campaign A to a@) under three keys: two
	// duplicates. k3 is campaign B's own message, not a duplicate.
	if stats.Email.UniqueDeliveries != 4 || stats.Email.DuplicateDeliveries != 2 {
		t.Errorf("email stats = %+v, want 4 unique, 2 duplicates", stats.Email)
	}

	resp, _ := post(t, srv, providerapi.PathAdminReset, "", struct{}{})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("reset: status %d", resp.StatusCode)
	}
	getJSON(t, srv, providerapi.PathAdminStats, &stats)
	if stats != (providerapi.Stats{}) {
		t.Errorf("stats after reset = %+v", stats)
	}
	// The key is forgotten too: it is a new delivery, not a replay.
	resp, _ = post(t, srv, providerapi.PathEmail, "k1", req)
	if resp.StatusCode != http.StatusAccepted || resp.Header.Get(providerapi.HeaderReplayed) != "" {
		t.Errorf("after reset: status %d replayed %q", resp.StatusCode, resp.Header.Get(providerapi.HeaderReplayed))
	}
}

func TestConfigRoundTrip(t *testing.T) {
	srv := newServer(t)
	c := providerapi.FaultConfig{Seed: 7, LatencyMS: 5, ErrorRate: 0.1, RetryAfterMS: 1000, RateCeiling: 100}
	if resp, body := post(t, srv, providerapi.PathAdminConfig, "", c); resp.StatusCode != http.StatusOK {
		t.Fatalf("set config: %d %s", resp.StatusCode, body)
	}
	var got providerapi.FaultConfig
	getJSON(t, srv, providerapi.PathAdminConfig, &got)
	if got != c {
		t.Errorf("config = %+v, want %+v", got, c)
	}
	bad := c
	bad.ErrorRate = 1.5
	if resp, body := post(t, srv, providerapi.PathAdminConfig, "", bad); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid config accepted: %d %s", resp.StatusCode, body)
	}
}
