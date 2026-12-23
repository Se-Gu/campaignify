package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// These tests drive the handler with a fake campaign.Service whose answers
// are built from contracts/fixtures, and require the handler to write those
// same fixtures back: the same JSON, and the same SSE events in order.

const fixtureID = "7c9e6679-7425-40de-944b-e07fc1f90ae7"

// fakeService answers with the functions set by each test.
type fakeService struct {
	create          func(ctx context.Context, brief string) (campaign.Campaign, error)
	get             func(ctx context.Context, id uuid.UUID) (campaign.Campaign, error)
	list            func(ctx context.Context) ([]campaign.Summary, error)
	generateSegment func(ctx context.Context, id uuid.UUID) (campaign.Campaign, error)
	generateContent func(ctx context.Context, id uuid.UUID, emit func(generation.ContentEvent)) (campaign.Campaign, error)
	approve         func(ctx context.Context, id uuid.UUID, version int) (campaign.ApproveResult, error)
	progress        func(ctx context.Context, id uuid.UUID) (campaign.ProgressSnapshot, error)
	updateSegment   func(ctx context.Context, id uuid.UUID, rule json.RawMessage) (campaign.Campaign, error)
	updateContent   func(ctx context.Context, id uuid.UUID, c json.RawMessage) (campaign.Campaign, error)
	preview         func(ctx context.Context, id uuid.UUID, n int) (campaign.Preview, error)
	setConsent      func(ctx context.Context, userID int64, p campaign.ConsentPatch) (campaign.Consent, error)
}

var _ campaign.Service = (*fakeService)(nil)

var errUnexpected = errors.New("unexpected call")

func (f *fakeService) Create(ctx context.Context, brief string) (campaign.Campaign, error) {
	if f.create == nil {
		return campaign.Campaign{}, errUnexpected
	}
	return f.create(ctx, brief)
}

func (f *fakeService) Get(ctx context.Context, id uuid.UUID) (campaign.Campaign, error) {
	if f.get == nil {
		return campaign.Campaign{}, errUnexpected
	}
	return f.get(ctx, id)
}

func (f *fakeService) List(ctx context.Context) ([]campaign.Summary, error) {
	if f.list == nil {
		return nil, errUnexpected
	}
	return f.list(ctx)
}

func (f *fakeService) GenerateSegment(ctx context.Context, id uuid.UUID) (campaign.Campaign, error) {
	if f.generateSegment == nil {
		return campaign.Campaign{}, errUnexpected
	}
	return f.generateSegment(ctx, id)
}

func (f *fakeService) UpdateSegment(ctx context.Context, id uuid.UUID, rule json.RawMessage) (campaign.Campaign, error) {
	if f.updateSegment == nil {
		return campaign.Campaign{}, errUnexpected
	}
	return f.updateSegment(ctx, id, rule)
}

func (f *fakeService) GenerateContent(ctx context.Context, id uuid.UUID, emit func(generation.ContentEvent)) (campaign.Campaign, error) {
	if f.generateContent == nil {
		return campaign.Campaign{}, errUnexpected
	}
	return f.generateContent(ctx, id, emit)
}

func (f *fakeService) UpdateContent(ctx context.Context, id uuid.UUID, c json.RawMessage) (campaign.Campaign, error) {
	if f.updateContent == nil {
		return campaign.Campaign{}, errUnexpected
	}
	return f.updateContent(ctx, id, c)
}

func (f *fakeService) Preview(ctx context.Context, id uuid.UUID, n int) (campaign.Preview, error) {
	if f.preview == nil {
		return campaign.Preview{}, errUnexpected
	}
	return f.preview(ctx, id, n)
}

func (f *fakeService) Approve(ctx context.Context, id uuid.UUID, version int) (campaign.ApproveResult, error) {
	if f.approve == nil {
		return campaign.ApproveResult{}, errUnexpected
	}
	return f.approve(ctx, id, version)
}

func (f *fakeService) Progress(ctx context.Context, id uuid.UUID) (campaign.ProgressSnapshot, error) {
	if f.progress == nil {
		return campaign.ProgressSnapshot{}, errUnexpected
	}
	return f.progress(ctx, id)
}

func (f *fakeService) SegmentSchema() segment.BuilderSchema { return segment.Schema() }

func (f *fakeService) SetConsent(ctx context.Context, userID int64, p campaign.ConsentPatch) (campaign.Consent, error) {
	if f.setConsent == nil {
		return campaign.Consent{}, errUnexpected
	}
	return f.setConsent(ctx, userID, p)
}

// --- fixtures → domain values ---------------------------------------------------

func readFixture(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtures, rel))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodeFixture[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %T: %v", v, err)
	}
	return v
}

// campaignFrom inverts campaignDTO.
func campaignFrom(t *testing.T, r CampaignResponse) campaign.Campaign {
	t.Helper()
	c := campaign.Campaign{
		ID: uuid.MustParse(r.ID), Brief: r.Brief, Status: campaign.Status(r.Status), Version: r.Version,
		ApprovedVersion: r.ApprovedVersion, ApprovedAt: r.ApprovedAt, CompletedAt: r.CompletedAt,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	if r.Segment != nil {
		c.Segment = &campaign.Segment{Rule: r.Segment.Rule, RuleText: r.Segment.RuleText, Counts: r.Segment.Counts, PlaceholderLengths: r.Segment.PlaceholderLengths}
	}
	if r.Content != nil {
		cc := *r.Content
		c.Content = &cc
		if r.Segment != nil {
			c.ContentRuleText = r.Segment.RuleText
		}
		if r.CopyStale {
			c.ContentRuleText = "an earlier segment"
		}
	}
	return c
}

func fixtureCampaign(t *testing.T, name string) campaign.Campaign {
	t.Helper()
	return campaignFrom(t, decodeFixture[CampaignResponse](t, readFixture(t, "http/"+name)))
}

func fixtureList(t *testing.T) []campaign.Summary {
	t.Helper()
	l := decodeFixture[CampaignListResponse](t, readFixture(t, "http/campaign-list.json"))
	var out []campaign.Summary
	for _, s := range l.Campaigns {
		out = append(out, campaign.Summary{
			ID: uuid.MustParse(s.ID), Brief: s.Brief, SegmentName: s.SegmentName, Status: campaign.Status(s.Status),
			CreatedAt: s.CreatedAt, ApprovedAt: s.ApprovedAt, CompletedAt: s.CompletedAt,
		})
	}
	return out
}

func fixtureApproval(t *testing.T) campaign.ApproveResult {
	t.Helper()
	a := decodeFixture[ApproveResponse](t, readFixture(t, "http/approve.json"))
	return campaign.ApproveResult{
		CampaignID: uuid.MustParse(a.CampaignID), Version: a.Version, ApprovedAt: a.ApprovedAt,
		Messages: map[channel.Channel]int64{channel.SMS: a.Messages.SMS, channel.Email: a.Messages.Email},
	}
}

// generationErrorFrom inverts generationError for an invalid_output body.
func generationErrorFrom(b ErrorBody) *generation.Error {
	return &generation.Error{
		Kind: generation.ErrInvalidOutput, Attempts: b.Attempts,
		Errors: validation.Errors(b.Fields), LastOutput: b.LastOutput,
	}
}

// fixturePreview inverts previewDTO.
func fixturePreview(t *testing.T) campaign.Preview {
	t.Helper()
	r := decodeFixture[PreviewResponse](t, readFixture(t, "http/preview.json"))
	p := campaign.Preview{Measurement: r.Measurement}
	for _, s := range r.Samples {
		smp := campaign.Sample{UserID: s.UserID, Name: s.Name, City: s.City}
		if s.SMS != nil {
			smp.SMS = &campaign.RenderedSMS{Text: s.SMS.Text, Length: s.SMS.Length, Encoding: content.Encoding(s.SMS.Encoding), Parts: s.SMS.Parts}
		}
		if s.Email != nil {
			smp.Email = &campaign.RenderedEmail{Subject: s.Email.Subject, SubjectLength: s.Email.SubjectLength, Body: s.Email.Body, HTML: s.Email.HTML}
		}
		p.Samples = append(p.Samples, smp)
	}
	return p
}

// fixtureConsent inverts consentDTO.
func fixtureConsent(t *testing.T) campaign.Consent {
	t.Helper()
	r := decodeFixture[ConsentResponse](t, readFixture(t, "http/consent.json"))
	return campaign.Consent{UserID: r.UserID, GDPR: r.GDPROptin, SMS: r.SMSOptin, Email: r.EmailOptin, UpdatedAt: r.UpdatedAt}
}

// fixtureFieldErrors are the field errors of an error fixture.
func fixtureFieldErrors(t *testing.T, name string) validation.Errors {
	t.Helper()
	return validation.Errors(decodeFixture[ErrorResponse](t, readFixture(t, "http/"+name)).Error.Fields)
}

func snapshotFrom(t *testing.T, p ProgressResponse) campaign.ProgressSnapshot {
	t.Helper()
	s := campaign.ProgressSnapshot{
		CampaignID: uuid.MustParse(p.CampaignID), Status: campaign.Status(p.Status), At: p.At,
		RecentErrors: []campaign.RecentError{},
	}
	for _, c := range p.Channels {
		s.Channels = append(s.Channels, campaign.ChannelProgress{
			Channel: channel.Channel(c.Channel), Total: c.Total, Queued: c.Queued, Sending: c.Sending,
			Retrying: c.Retrying, Sent: c.Sent, Failed: c.Failed, Dropped: c.Dropped, SentLast5s: c.SentLast5s,
		})
	}
	for _, e := range p.RecentErrors {
		s.RecentErrors = append(s.RecentErrors, campaign.RecentError{
			MessageID: uuid.MustParse(e.MessageID), Channel: channel.Channel(e.Channel), Status: e.Status,
			Error: e.Error, HTTPStatus: e.HTTPStatus, At: e.At,
		})
	}
	return s
}

// --- helpers ------------------------------------------------------------------------

func serve(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func requireSameJSON(t *testing.T, what string, got, want []byte) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: response is not JSON: %v\n%s", what, err, got)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("%s: fixture is not JSON: %v", what, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s: response differs from the fixture\n got: %s\nwant: %s", what, got, compact(want))
	}
}

// sseEvents parses a response body with the contract test's SSE parser.
func sseEvents(t *testing.T, body []byte) []sseEvent {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stream.sse")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return readSSE(t, path)
}

func requireSameEvents(t *testing.T, what string, got, want []sseEvent) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d events, fixture has %d", what, len(got), len(want))
	}
	for i := range want {
		if got[i].name != want[i].name {
			t.Fatalf("%s event %d: %q, fixture has %q", what, i, got[i].name, want[i].name)
		}
		requireSameJSON(t, fmt.Sprintf("%s event %d (%s)", what, i, want[i].name), []byte(got[i].data), []byte(want[i].data))
	}
}

// --- tests ----------------------------------------------------------------------------

// Every JSON endpoint Wave 1 serves writes exactly its fixture, which also
// decodes strictly into the endpoint's wire type.
func TestJSONResponsesMatchTheFixtures(t *testing.T) {
	path := "/api/campaigns/" + fixtureID
	notFound := fmt.Errorf("campaign %w", campaign.ErrNotFound)
	conflict := fmt.Errorf("%w (you reviewed version 2, it is now version 3)", campaign.ErrVersionConflict)

	cases := []struct {
		name, method, path, body string
		svc                      func(t *testing.T) *fakeService
		status                   int
		fixture                  string
		strict                   func(*testing.T, string, []byte)
	}{
		{
			name: "create", method: "POST", path: "/api/campaigns", body: `{"brief":"x"}`,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{create: func(_ context.Context, brief string) (campaign.Campaign, error) {
					if brief != "x" {
						return campaign.Campaign{}, fmt.Errorf("brief %q", brief)
					}
					return fixtureCampaign(t, "campaign-draft.json"), nil
				}}
			},
			status: http.StatusCreated, fixture: "http/campaign-draft.json", strict: strictRoundTrip[CampaignResponse],
		},
		{
			name: "get ready", method: "GET", path: path,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{get: func(context.Context, uuid.UUID) (campaign.Campaign, error) {
					return fixtureCampaign(t, "campaign-ready.json"), nil
				}}
			},
			status: http.StatusOK, fixture: "http/campaign-ready.json", strict: strictRoundTrip[CampaignResponse],
		},
		{
			name: "get stale", method: "GET", path: path,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{get: func(context.Context, uuid.UUID) (campaign.Campaign, error) {
					return fixtureCampaign(t, "campaign-stale.json"), nil
				}}
			},
			status: http.StatusOK, fixture: "http/campaign-stale.json", strict: strictRoundTrip[CampaignResponse],
		},
		{
			name: "get sending", method: "GET", path: path,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{get: func(context.Context, uuid.UUID) (campaign.Campaign, error) {
					return fixtureCampaign(t, "campaign-sending.json"), nil
				}}
			},
			status: http.StatusOK, fixture: "http/campaign-sending.json", strict: strictRoundTrip[CampaignResponse],
		},
		{
			name: "generate segment", method: "POST", path: path + "/segment/generate",
			svc: func(t *testing.T) *fakeService {
				return &fakeService{generateSegment: func(context.Context, uuid.UUID) (campaign.Campaign, error) {
					return fixtureCampaign(t, "campaign-segment.json"), nil
				}}
			},
			status: http.StatusOK, fixture: "http/campaign-segment.json", strict: strictRoundTrip[CampaignResponse],
		},
		{
			name: "list", method: "GET", path: "/api/campaigns",
			svc: func(t *testing.T) *fakeService {
				return &fakeService{list: func(context.Context) ([]campaign.Summary, error) { return fixtureList(t), nil }}
			},
			status: http.StatusOK, fixture: "http/campaign-list.json", strict: strictRoundTrip[CampaignListResponse],
		},
		{
			name: "approve", method: "POST", path: path + "/approve", body: `{"version":3}`,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{approve: func(_ context.Context, id uuid.UUID, v int) (campaign.ApproveResult, error) {
					if id.String() != fixtureID || v != 3 {
						return campaign.ApproveResult{}, fmt.Errorf("approve %s version %d", id, v)
					}
					return fixtureApproval(t), nil
				}}
			},
			status: http.StatusOK, fixture: "http/approve.json", strict: strictRoundTrip[ApproveResponse],
		},
		{
			name: "update segment", method: "PUT", path: path + "/segment", body: `{"segment_name":"x"}`,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{updateSegment: func(_ context.Context, id uuid.UUID, raw json.RawMessage) (campaign.Campaign, error) {
					if id.String() != fixtureID || string(raw) != `{"segment_name":"x"}` {
						return campaign.Campaign{}, fmt.Errorf("update segment %s %s", id, raw)
					}
					return fixtureCampaign(t, "campaign-stale.json"), nil
				}}
			},
			status: http.StatusOK, fixture: "http/campaign-stale.json", strict: strictRoundTrip[CampaignResponse],
		},
		{
			name: "update segment invalid", method: "PUT", path: path + "/segment", body: `{}`,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{updateSegment: func(context.Context, uuid.UUID, json.RawMessage) (campaign.Campaign, error) {
					return campaign.Campaign{}, fixtureFieldErrors(t, "error-validation-segment.json")
				}}
			},
			status: http.StatusUnprocessableEntity, fixture: "http/error-validation-segment.json", strict: strictRoundTrip[ErrorResponse],
		},
		{
			name: "update content", method: "PUT", path: path + "/content", body: `{"sms":"a","email_subject":"b","email_body":"c"}`,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{updateContent: func(_ context.Context, id uuid.UUID, raw json.RawMessage) (campaign.Campaign, error) {
					if id.String() != fixtureID || string(raw) != `{"sms":"a","email_subject":"b","email_body":"c"}` {
						return campaign.Campaign{}, fmt.Errorf("update content %s %s", id, raw)
					}
					return fixtureCampaign(t, "campaign-ready.json"), nil
				}}
			},
			status: http.StatusOK, fixture: "http/campaign-ready.json", strict: strictRoundTrip[CampaignResponse],
		},
		{
			name: "update content invalid", method: "PUT", path: path + "/content", body: `{}`,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{updateContent: func(context.Context, uuid.UUID, json.RawMessage) (campaign.Campaign, error) {
					return campaign.Campaign{}, fixtureFieldErrors(t, "error-validation-content.json")
				}}
			},
			status: http.StatusUnprocessableEntity, fixture: "http/error-validation-content.json", strict: strictRoundTrip[ErrorResponse],
		},
		{
			name: "preview", method: "GET", path: path + "/preview?n=3",
			svc: func(t *testing.T) *fakeService {
				return &fakeService{preview: func(_ context.Context, id uuid.UUID, n int) (campaign.Preview, error) {
					if id.String() != fixtureID || n != 3 {
						return campaign.Preview{}, fmt.Errorf("preview %s n=%d", id, n)
					}
					return fixturePreview(t), nil
				}}
			},
			status: http.StatusOK, fixture: "http/preview.json", strict: strictRoundTrip[PreviewResponse],
		},
		{
			// Without ?n= the preview renders 3 recipients.
			name: "preview default n", method: "GET", path: path + "/preview",
			svc: func(t *testing.T) *fakeService {
				return &fakeService{preview: func(_ context.Context, _ uuid.UUID, n int) (campaign.Preview, error) {
					if n != DefaultPreviewSamples {
						return campaign.Preview{}, fmt.Errorf("n=%d", n)
					}
					return fixturePreview(t), nil
				}}
			},
			status: http.StatusOK, fixture: "http/preview.json", strict: strictRoundTrip[PreviewResponse],
		},
		{
			name: "consent", method: "PATCH", path: "/api/users/17/consent", body: `{"sms_optin":false}`,
			svc: func(t *testing.T) *fakeService {
				return &fakeService{setConsent: func(_ context.Context, userID int64, p campaign.ConsentPatch) (campaign.Consent, error) {
					// Absent fields stay nil: they must keep their value.
					if userID != 17 || p.GDPR != nil || p.Email != nil || p.SMS == nil || *p.SMS {
						return campaign.Consent{}, fmt.Errorf("consent %d %+v", userID, p)
					}
					return fixtureConsent(t), nil
				}}
			},
			status: http.StatusOK, fixture: "http/consent.json", strict: strictRoundTrip[ConsentResponse],
		},
		{
			name: "segment schema", method: "GET", path: "/api/segment-schema",
			svc:    func(*testing.T) *fakeService { return &fakeService{} },
			status: http.StatusOK, fixture: "http/segment-schema.json", strict: strictRoundTrip[SegmentSchemaResponse],
		},
		{
			name: "not found", method: "GET", path: path,
			svc: func(*testing.T) *fakeService {
				return &fakeService{get: func(context.Context, uuid.UUID) (campaign.Campaign, error) {
					return campaign.Campaign{}, notFound
				}}
			},
			status: http.StatusNotFound, fixture: "http/error-not-found.json", strict: strictRoundTrip[ErrorResponse],
		},
		{
			name: "version conflict", method: "POST", path: path + "/approve", body: `{"version":2}`,
			svc: func(*testing.T) *fakeService {
				return &fakeService{approve: func(context.Context, uuid.UUID, int) (campaign.ApproveResult, error) {
					return campaign.ApproveResult{}, conflict
				}}
			},
			status: http.StatusConflict, fixture: "http/error-version-conflict.json", strict: strictRoundTrip[ErrorResponse],
		},
		{
			name: "not editable", method: "POST", path: path + "/segment/generate",
			svc: func(*testing.T) *fakeService {
				return &fakeService{generateSegment: func(context.Context, uuid.UUID) (campaign.Campaign, error) {
					return campaign.Campaign{}, campaign.ErrNotEditable
				}}
			},
			status: http.StatusConflict, fixture: "http/error-not-editable.json", strict: strictRoundTrip[ErrorResponse],
		},
		{
			// Content generation answers a pre-stream error as JSON, not SSE.
			name: "no valid segment", method: "POST", path: path + "/content/generate",
			svc: func(*testing.T) *fakeService {
				return &fakeService{generateContent: func(context.Context, uuid.UUID, func(generation.ContentEvent)) (campaign.Campaign, error) {
					return campaign.Campaign{}, campaign.ErrNoValidSegment
				}}
			},
			status: http.StatusConflict, fixture: "http/error-no-valid-segment.json", strict: strictRoundTrip[ErrorResponse],
		},
		{
			name: "segment generation failed", method: "POST", path: path + "/segment/generate",
			svc: func(t *testing.T) *fakeService {
				body := decodeFixture[ErrorResponse](t, readFixture(t, "http/error-generation-failed.json")).Error
				return &fakeService{generateSegment: func(context.Context, uuid.UUID) (campaign.Campaign, error) {
					return campaign.Campaign{}, generationErrorFrom(body)
				}}
			},
			status: http.StatusUnprocessableEntity, fixture: "http/error-generation-failed.json", strict: strictRoundTrip[ErrorResponse],
		},
		{
			name: "malformed body", method: "POST", path: "/api/campaigns", body: `{"brief":`,
			svc:    func(*testing.T) *fakeService { return &fakeService{} },
			status: http.StatusBadRequest, fixture: "http/error-invalid-request.json", strict: strictRoundTrip[ErrorResponse],
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(New(tc.svc(t), nil, Options{}), tc.method, tc.path, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d; body %s", rec.Code, tc.status, rec.Body.Bytes())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type %q", ct)
			}
			tc.strict(t, tc.name, rec.Body.Bytes())
			requireSameJSON(t, tc.name, rec.Body.Bytes(), readFixture(t, tc.fixture))
		})
	}
}

// Requests the handler must refuse before calling the service.
func TestBadRequestsAreRejected(t *testing.T) {
	h := New(&fakeService{}, nil, Options{})
	for _, tc := range []struct{ name, method, path, body string }{
		{"unknown field", "POST", "/api/campaigns", `{"brief":"x","extra":1}`},
		{"trailing data", "POST", "/api/campaigns", `{"brief":"x"} {}`},
		{"wrong type", "POST", "/api/campaigns", `{"brief":3}`},
		{"bad id", "GET", "/api/campaigns/not-a-uuid", ""},
		{"missing version", "POST", "/api/campaigns/" + fixtureID + "/approve", `{}`},
		{"preview n zero", "GET", "/api/campaigns/" + fixtureID + "/preview?n=0", ""},
		{"preview n over the cap", "GET", "/api/campaigns/" + fixtureID + "/preview?n=11", ""},
		{"preview n negative", "GET", "/api/campaigns/" + fixtureID + "/preview?n=-1", ""},
		{"preview n not a number", "GET", "/api/campaigns/" + fixtureID + "/preview?n=abc", ""},
		{"preview bad id", "GET", "/api/campaigns/nope/preview", ""},
		{"segment edit bad id", "PUT", "/api/campaigns/nope/segment", `{}`},
		{"content edit bad id", "PUT", "/api/campaigns/nope/content", `{}`},
		{"consent bad user id", "PATCH", "/api/users/abc/consent", `{"sms_optin":true}`},
		{"consent unknown field", "PATCH", "/api/users/17/consent", `{"sms_optin":true,"admin":true}`},
		{"consent wrong type", "PATCH", "/api/users/17/consent", `{"sms_optin":"no"}`},
		{"consent malformed", "PATCH", "/api/users/17/consent", `{`},
	} {
		rec := serve(h, tc.method, tc.path, tc.body)
		var resp ErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if rec.Code != http.StatusBadRequest || resp.Error.Code != CodeInvalidRequest {
			t.Errorf("%s: %d %s, want 400 %s", tc.name, rec.Code, rec.Body.Bytes(), CodeInvalidRequest)
		}
	}
}

// An edit body reaches the service byte for byte, whatever it holds: the
// segment and content decoders own strictness and answer with field errors
// (422), so the handler must not reject an unknown field or malformed JSON
// itself (400), and must not decode it first.
func TestEditBodiesReachTheServiceUndecoded(t *testing.T) {
	bodies := []string{`{"unknown":1}`, `{`, ``, `[1,2]`}
	for _, route := range []string{"segment", "content"} {
		for _, body := range bodies {
			var got []byte
			record := func(_ context.Context, _ uuid.UUID, raw json.RawMessage) (campaign.Campaign, error) {
				got = append([]byte(nil), raw...)
				return campaign.Campaign{}, validation.Errors{{Path: "x", Code: validation.CodeInvalidJSON, Message: "no"}}
			}
			svc := &fakeService{updateSegment: record, updateContent: record}
			rec := serve(New(svc, nil, Options{}), "PUT", "/api/campaigns/"+fixtureID+"/"+route, body)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s %q: status %d, want 422 from the service's field errors", route, body, rec.Code)
			}
			if string(got) != body {
				t.Errorf("%s: the service got %q, want the body %q untouched", route, got, body)
			}
		}
	}

	// The cap still applies: a body over the limit is a 400 and never reaches the service.
	huge := strings.Repeat("x", MaxBodyBytes+1)
	rec := serve(New(&fakeService{}, nil, Options{}), "PUT", "/api/campaigns/"+fixtureID+"/segment", huge)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized edit: status %d, want 400", rec.Code)
	}
}

// Errors of the Wave 4 routes map to the documented statuses and codes, with
// the service's reason in the message where it adds one.
func TestEditPreviewAndConsentErrors(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		svc                      *fakeService
		status                   int
		code                     string
		message                  string // "" = not checked
	}{
		{"segment edit after approval", "PUT", "/segment", `{}`,
			&fakeService{updateSegment: func(context.Context, uuid.UUID, json.RawMessage) (campaign.Campaign, error) {
				return campaign.Campaign{}, campaign.ErrNotEditable
			}}, http.StatusConflict, CodeNotEditable, ""},
		{"content edit without a segment", "PUT", "/content", `{}`,
			&fakeService{updateContent: func(context.Context, uuid.UUID, json.RawMessage) (campaign.Campaign, error) {
				return campaign.Campaign{}, campaign.ErrNoValidSegment
			}}, http.StatusConflict, CodeNoValidSegment, ""},
		{"edit of an unknown campaign", "PUT", "/content", `{}`,
			&fakeService{updateContent: func(context.Context, uuid.UUID, json.RawMessage) (campaign.Campaign, error) {
				return campaign.Campaign{}, fmt.Errorf("campaign %w", campaign.ErrNotFound)
			}}, http.StatusNotFound, CodeNotFound, "campaign not found"},
		{"preview without a segment", "GET", "/preview", "",
			&fakeService{preview: func(context.Context, uuid.UUID, int) (campaign.Preview, error) {
				return campaign.Preview{}, campaign.ErrNoValidSegment
			}}, http.StatusConflict, CodeNoValidSegment, ""},
		{"preview without copy", "GET", "/preview", "",
			&fakeService{preview: func(context.Context, uuid.UUID, int) (campaign.Preview, error) {
				return campaign.Preview{}, fmt.Errorf("%w: the campaign has no copy to preview yet", campaign.ErrNotReady)
			}}, http.StatusConflict, CodeNotReady, "the campaign needs a valid segment and valid copy before approval: the campaign has no copy to preview yet"},
		{"approve with copy that no longer fits", "APPROVE", "/approve", `{"version":4}`,
			&fakeService{approve: func(context.Context, uuid.UUID, int) (campaign.ApproveResult, error) {
				return campaign.ApproveResult{}, fmt.Errorf("%w: the copy is invalid: sms: too long", campaign.ErrNotReady)
			}}, http.StatusConflict, CodeNotReady, "the campaign needs a valid segment and valid copy before approval: the copy is invalid: sms: too long"},
	}
	for _, tc := range cases {
		method := tc.method
		if method == "APPROVE" {
			method = "POST"
		}
		rec := serve(New(tc.svc, nil, Options{}), method, "/api/campaigns/"+fixtureID+tc.path, tc.body)
		var resp ErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if rec.Code != tc.status || resp.Error.Code != tc.code || (tc.message != "" && resp.Error.Message != tc.message) {
			t.Errorf("%s: %d %s, want %d %s %q", tc.name, rec.Code, rec.Body.Bytes(), tc.status, tc.code, tc.message)
		}
	}

	rec := serve(New(&fakeService{setConsent: func(context.Context, int64, campaign.ConsentPatch) (campaign.Consent, error) {
		return campaign.Consent{}, fmt.Errorf("user %w", campaign.ErrNotFound)
	}}, nil, Options{}), "PATCH", "/api/users/99/consent", `{"gdpr_optin":true}`)
	var resp ErrorResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != http.StatusNotFound || resp.Error.Code != CodeNotFound || resp.Error.Message != "user not found" {
		t.Errorf("consent of an unknown user: %d %s, want 404 not_found \"user not found\"", rec.Code, rec.Body.Bytes())
	}
}

// A preview with no recipients answers empty lists, never null.
func TestPreviewOfAnEmptyAudienceHasEmptySamples(t *testing.T) {
	svc := &fakeService{preview: func(context.Context, uuid.UUID, int) (campaign.Preview, error) {
		return campaign.Preview{}, nil
	}}
	rec := serve(New(svc, nil, Options{}), "GET", "/api/campaigns/"+fixtureID+"/preview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.Bytes())
	}
	var raw struct {
		Samples     json.RawMessage `json:"samples"`
		Measurement struct {
			SMSInfo struct {
				NonGSM json.RawMessage `json:"non_gsm"`
			} `json:"sms_info"`
		} `json:"measurement"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw.Samples) != "[]" || string(raw.Measurement.SMSInfo.NonGSM) != "[]" {
		t.Errorf("samples %s, non_gsm %s; want [] and []", raw.Samples, raw.Measurement.SMSInfo.NonGSM)
	}
}

// The content stream replays each recorded stream exactly: the deltas and
// resets in order, then exactly one content.done or content.error.
func TestContentStreamMatchesTheFixtures(t *testing.T) {
	for _, file := range []string{"content-generate.sse", "content-generate-error.sse"} {
		t.Run(file, func(t *testing.T) {
			want := readSSE(t, filepath.Join(fixtures, "sse", file))
			svc := &fakeService{generateContent: func(_ context.Context, id uuid.UUID, emit func(generation.ContentEvent)) (campaign.Campaign, error) {
				if id.String() != fixtureID {
					return campaign.Campaign{}, fmt.Errorf("campaign %s", id)
				}
				for _, e := range want {
					switch e.name {
					case EventContentDelta:
						d := decodeFixture[ContentDeltaEvent](t, []byte(e.data))
						emit(generation.ContentEvent{Kind: generation.EventDelta, Attempt: d.Attempt, Field: content.Field(d.Field), Text: d.Text})
					case EventContentReset:
						r := decodeFixture[ContentResetEvent](t, []byte(e.data))
						emit(generation.ContentEvent{Kind: generation.EventReset, Attempt: r.Attempt, Errors: validation.Errors(r.Errors)})
					case EventContentDone:
						return campaignFrom(t, decodeFixture[ContentDoneEvent](t, []byte(e.data)).Campaign), nil
					case EventContentError:
						return campaign.Campaign{}, generationErrorFrom(decodeFixture[ErrorBody](t, []byte(e.data)))
					}
				}
				return campaign.Campaign{}, errors.New("the fixture has no terminal event")
			}}

			rec := serve(New(svc, nil, Options{KeepaliveInterval: time.Hour}), "POST", "/api/campaigns/"+fixtureID+"/content/generate", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.Bytes())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
				t.Errorf("Content-Type %q", ct)
			}
			requireSameEvents(t, file, sseEvents(t, rec.Body.Bytes()), want)
		})
	}
}

// A model failure before the first delta still arrives as a stream that
// ends with content.error, because the client is already reading SSE.
func TestContentStreamReportsEarlyModelFailureAsEvent(t *testing.T) {
	svc := &fakeService{generateContent: func(context.Context, uuid.UUID, func(generation.ContentEvent)) (campaign.Campaign, error) {
		return campaign.Campaign{}, &generation.Error{Kind: generation.ErrTimeout, Attempts: 1, Err: context.DeadlineExceeded}
	}}
	rec := serve(New(svc, nil, Options{KeepaliveInterval: time.Hour}), "POST", "/api/campaigns/"+fixtureID+"/content/generate", "")
	events := sseEvents(t, rec.Body.Bytes())
	if rec.Code != http.StatusOK || len(events) != 1 || events[0].name != EventContentError {
		t.Fatalf("status %d events %+v", rec.Code, events)
	}
	body := decodeFixture[ErrorBody](t, []byte(events[0].data))
	if body.Code != CodeModelTimeout {
		t.Errorf("code %q, want %q", body.Code, CodeModelTimeout)
	}
}

// The progress stream replays the recorded stream: every changed snapshot,
// then progress.end after the completed one.
func TestProgressStreamMatchesTheFixture(t *testing.T) {
	want := readSSE(t, filepath.Join(fixtures, "sse", "progress.sse"))
	var snaps []campaign.ProgressSnapshot
	for _, e := range want {
		if e.name == EventProgress {
			snaps = append(snaps, snapshotFrom(t, decodeFixture[ProgressResponse](t, []byte(e.data))))
		}
	}
	rec := serve(New(&fakeService{progress: sequence(snaps)}, nil, Options{ProgressInterval: time.Millisecond, KeepaliveInterval: time.Hour}),
		"GET", "/api/campaigns/"+fixtureID+"/progress", "")
	if ct := rec.Header().Get("Content-Type"); rec.Code != http.StatusOK || ct != "text/event-stream" {
		t.Fatalf("status %d Content-Type %q", rec.Code, ct)
	}
	requireSameEvents(t, "progress.sse", sseEvents(t, rec.Body.Bytes()), want)
}

// A snapshot that did not change (only its timestamp did) is not sent again.
func TestProgressStreamSendsOnlyChanges(t *testing.T) {
	want := readSSE(t, filepath.Join(fixtures, "sse", "progress.sse"))
	first := snapshotFrom(t, decodeFixture[ProgressResponse](t, []byte(want[0].data)))
	last := snapshotFrom(t, decodeFixture[ProgressResponse](t, []byte(want[len(want)-2].data)))
	if last.Status != campaign.StatusCompleted {
		t.Fatal("the fixture's last snapshot is not completed")
	}
	later := first
	later.At = first.At.Add(time.Second)
	rec := serve(New(&fakeService{progress: sequence([]campaign.ProgressSnapshot{first, later, later, last})}, nil,
		Options{ProgressInterval: time.Millisecond, KeepaliveInterval: time.Hour}),
		"GET", "/api/campaigns/"+fixtureID+"/progress", "")
	got := sseEvents(t, rec.Body.Bytes())
	var names []string
	for _, e := range got {
		names = append(names, e.name)
	}
	if wantNames := []string{EventProgress, EventProgress, EventProgressEnd}; !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("events %v, want %v", names, wantNames)
	}
	requireSameJSON(t, "first snapshot", []byte(got[0].data), []byte(want[0].data))
	requireSameJSON(t, "completed snapshot", []byte(got[1].data), []byte(want[len(want)-2].data))
}

func TestProgressOfUnknownCampaignIsJSON404(t *testing.T) {
	svc := &fakeService{progress: func(context.Context, uuid.UUID) (campaign.ProgressSnapshot, error) {
		return campaign.ProgressSnapshot{}, fmt.Errorf("campaign %w", campaign.ErrNotFound)
	}}
	rec := serve(New(svc, nil, Options{}), "GET", "/api/campaigns/"+fixtureID+"/progress", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	requireSameJSON(t, "not found", rec.Body.Bytes(), readFixture(t, "http/error-not-found.json"))
}

// sequence returns snaps one per call, repeating the last one.
func sequence(snaps []campaign.ProgressSnapshot) func(context.Context, uuid.UUID) (campaign.ProgressSnapshot, error) {
	var (
		mu sync.Mutex
		i  int
	)
	return func(context.Context, uuid.UUID) (campaign.ProgressSnapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		s := snaps[min(i, len(snaps)-1)]
		i++
		return s, nil
	}
}
