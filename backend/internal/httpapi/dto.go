// Package httpapi is the HTTP and SSE layer: it decodes requests, calls
// campaign.Service and encodes responses. Handlers hold no business logic.
// docs/api.md documents every endpoint; contracts/fixtures holds an example
// of every response.
//
// Contract file (Wave 0): frozen after Gate 0. JSON field names here are the
// wire format; web/src/api/types.ts mirrors them.
package httpapi

import (
	"encoding/json"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Error codes, with their HTTP status.
const (
	CodeInvalidRequest   = "invalid_request"   // 400: malformed JSON body, path or query parameter
	CodeNotFound         = "not_found"         // 404
	CodeValidationFailed = "validation_failed" // 422: fields holds the errors
	CodeNoValidSegment   = "no_valid_segment"  // 409: content generation needs a valid segment
	CodeNotEditable      = "not_editable"      // 409: the campaign was approved
	CodeNotReady         = "not_ready"         // 409: approve needs a valid segment and copy
	CodeVersionConflict  = "version_conflict"  // 409: changed since reviewed
	CodeGenerationFailed = "generation_failed" // 422: still invalid after the repairs; fields, attempts, last_output
	CodeModelRefused     = "model_refused"     // 422: stop_reason refusal
	CodeModelMaxTokens   = "model_max_tokens"  // 502: stop_reason max_tokens
	CodeModelTimeout     = "model_timeout"     // 504
	CodeModelUnavailable = "model_unavailable" // 502: the API failed
	CodeInternal         = "internal"          // 500: details are logged, not returned
)

// ErrorResponse is the body of every error response:
// {"error": {"code", "message", "fields"?}}.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody is also the payload of the content.error SSE event.
type ErrorBody struct {
	Code    string                  `json:"code"`
	Message string                  `json:"message"`
	Fields  []validation.FieldError `json:"fields,omitempty"`
	// Attempts and LastOutput accompany generation errors.
	Attempts   int             `json:"attempts,omitempty"`
	LastOutput json.RawMessage `json:"last_output,omitempty"`
}

// CreateCampaignRequest is the body of POST /api/campaigns.
// PUT /api/campaigns/{id}/segment takes a segment.Rule as its body, and
// PUT /api/campaigns/{id}/content a content.Content.
type CreateCampaignRequest struct {
	Brief string `json:"brief"`
}

// ApproveRequest is the body of POST /api/campaigns/{id}/approve.
type ApproveRequest struct {
	Version int `json:"version"` // the version the marketer reviewed
}

// ConsentRequest is the body of PATCH /api/users/{id}/consent. Absent
// fields stay as they are.
type ConsentRequest struct {
	GDPROptin  *bool `json:"gdpr_optin,omitempty"`
	SMSOptin   *bool `json:"sms_optin,omitempty"`
	EmailOptin *bool `json:"email_optin,omitempty"`
}

// CampaignResponse is a campaign, as returned by GET /api/campaigns/{id} and
// by every endpoint that changes one.
type CampaignResponse struct {
	ID      string           `json:"id"`
	Brief   string           `json:"brief"`
	Status  string           `json:"status"` // draft|ready|sending|completed
	Version int              `json:"version"`
	Segment *SegmentResponse `json:"segment"` // null until a valid segment exists
	Content *content.Content `json:"content"` // null until valid copy exists
	// CopyStale is true when the segment changed after the copy was written.
	CopyStale       bool       `json:"copy_stale"`
	ApprovedVersion *int       `json:"approved_version"`
	ApprovedAt      *time.Time `json:"approved_at"`
	CompletedAt     *time.Time `json:"completed_at"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// SegmentResponse is a validated segment with its exact counts.
type SegmentResponse struct {
	Rule     segment.Rule   `json:"rule"`
	RuleText string         `json:"rule_text"`
	Counts   segment.Counts `json:"counts"`
	// PlaceholderLengths is the longest value of each placeholder among the
	// reachable audience, in code points: what the live counters fill in for
	// the worst case. Recomputed on every read, like Counts.
	PlaceholderLengths content.PlaceholderLengths `json:"placeholder_lengths"`
}

// CampaignListResponse is the body of GET /api/campaigns.
type CampaignListResponse struct {
	Campaigns []CampaignSummary `json:"campaigns"`
}

// CampaignSummary is one row of the list.
type CampaignSummary struct {
	ID          string     `json:"id"`
	Brief       string     `json:"brief"`
	SegmentName string     `json:"segment_name"` // "" before a segment exists
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ApprovedAt  *time.Time `json:"approved_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

// PreviewResponse is the body of GET /api/campaigns/{id}/preview?n=3.
type PreviewResponse struct {
	Samples     []PreviewSample     `json:"samples"`
	Measurement content.Measurement `json:"measurement"`
}

// PreviewSample is the copy rendered for one real recipient.
type PreviewSample struct {
	UserID int64         `json:"user_id"`
	Name   string        `json:"name"`
	City   string        `json:"city"`
	SMS    *PreviewSMS   `json:"sms"`   // null when not reachable by SMS
	Email  *PreviewEmail `json:"email"` // null when not reachable by email
}

// PreviewSMS is the rendered SMS.
type PreviewSMS struct {
	Text     string `json:"text"`
	Length   int    `json:"length"`
	Encoding string `json:"encoding"` // gsm7|ucs2
	Parts    int    `json:"parts"`
}

// PreviewEmail is the rendered email.
type PreviewEmail struct {
	Subject       string `json:"subject"`
	SubjectLength int    `json:"subject_length"`
	Body          string `json:"body"`
	HTML          string `json:"html"`
}

// ApproveResponse is the body of a successful approval, identical on a
// repeat of the same approval.
type ApproveResponse struct {
	CampaignID string          `json:"campaign_id"`
	Version    int             `json:"version"`
	ApprovedAt time.Time       `json:"approved_at"`
	Messages   MessagesPerChan `json:"messages"`
}

// MessagesPerChan counts per channel.
type MessagesPerChan struct {
	SMS   int64 `json:"sms"`
	Email int64 `json:"email"`
}

// ConsentResponse is a user's consent after a change.
type ConsentResponse struct {
	UserID     int64     `json:"user_id"`
	GDPROptin  bool      `json:"gdpr_optin"`
	SMSOptin   bool      `json:"sms_optin"`
	EmailOptin bool      `json:"email_optin"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// SegmentSchemaResponse is the body of GET /api/segment-schema.
type SegmentSchemaResponse = segment.BuilderSchema

// ProgressResponse is the payload of the progress SSE event.
type ProgressResponse struct {
	CampaignID   string             `json:"campaign_id"`
	Status       string             `json:"status"`
	Channels     []ChannelProgress  `json:"channels"`      // sms, then email
	RecentErrors []RecentErrorEntry `json:"recent_errors"` // newest first, at most 10
	At           time.Time          `json:"at"`
}

// ChannelProgress counts one channel's messages by status.
type ChannelProgress struct {
	Channel    string `json:"channel"`
	Total      int64  `json:"total"`
	Queued     int64  `json:"queued"`
	Sending    int64  `json:"sending"`
	Retrying   int64  `json:"retrying"`
	Sent       int64  `json:"sent"`
	Failed     int64  `json:"failed"`
	Dropped    int64  `json:"dropped"`
	SentLast5s int64  `json:"sent_last_5s"`
}

// RecentErrorEntry is a retrying, failed or dropped message, without the
// recipient's address.
type RecentErrorEntry struct {
	MessageID  string    `json:"message_id"`
	Channel    string    `json:"channel"`
	Status     string    `json:"status"`
	Error      string    `json:"error"`
	HTTPStatus *int      `json:"http_status"`
	At         time.Time `json:"at"`
}
