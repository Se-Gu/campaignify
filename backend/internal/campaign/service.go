// Package campaign runs the campaign state machine (draft, ready, sending,
// completed): it creates campaigns, calls generation, validates edits with
// the same validators as model output, counts audiences, previews copy,
// approves atomically and reports progress (architecture §5, §6.1, §6.6).
// It is the only package httpapi calls.
//
// Contract file (Wave 0): frozen after Gate 0.
package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
)

// Status is a campaign's state.
type Status string

const (
	StatusDraft     Status = "draft"     // no valid segment and copy yet
	StatusReady     Status = "ready"     // valid segment and valid copy: approvable
	StatusSending   Status = "sending"   // approved; messages are being sent
	StatusCompleted Status = "completed" // every message is final
)

// MaxBriefLength caps the brief, in code points (architecture §5).
const MaxBriefLength = 2000

// Segment is a campaign's validated segment.
type Segment struct {
	Rule     segment.Rule
	RuleText string         // segment.Engine.Describe(Rule)
	Counts   segment.Counts // recomputed on every read: consent can change
	// PlaceholderLengths is the longest value of each placeholder among the
	// reachable audience, in code points, recomputed with Counts. The
	// composer's live counters need it for the worst case (D20).
	PlaceholderLengths content.PlaceholderLengths
}

// Campaign is the full state the composer shows.
type Campaign struct {
	ID      uuid.UUID
	Brief   string
	Status  Status
	Version int              // bumped on every segment or content change
	Segment *Segment         // nil until a valid segment exists
	Content *content.Content // nil until valid copy exists
	// ContentRuleText is the rule_text the copy was written for.
	ContentRuleText string
	ApprovedVersion *int
	ApprovedAt      *time.Time
	CompletedAt     *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// CopyIsStale reports whether the segment changed after the copy was
// written. The UI warns and offers to regenerate; it does not block
// approval (architecture §5).
func (c Campaign) CopyIsStale() bool {
	return c.Segment != nil && c.Content != nil && c.ContentRuleText != c.Segment.RuleText
}

// Summary is one row of the campaign list.
type Summary struct {
	ID          uuid.UUID
	Brief       string
	SegmentName string // "" before a segment exists
	Status      Status
	CreatedAt   time.Time
	ApprovedAt  *time.Time
	CompletedAt *time.Time
}

// Preview renders the copy for real sample recipients (architecture §5).
type Preview struct {
	// Samples are up to n reachable users of the segment, in user ID order.
	Samples []Sample
	// Measurement is the worst-case measurement for the whole audience.
	Measurement content.Measurement
}

// Sample is one recipient's rendered copy.
type Sample struct {
	UserID int64
	Name   string // first and last name, for display
	City   string
	SMS    *RenderedSMS   // nil when the user is not reachable by SMS
	Email  *RenderedEmail // nil when the user is not reachable by email
}

// RenderedSMS is the SMS as this recipient gets it.
type RenderedSMS struct {
	Text     string
	Length   int // code points
	Encoding content.Encoding
	Parts    int
}

// RenderedEmail is the email as this recipient gets it.
type RenderedEmail struct {
	Subject       string
	SubjectLength int    // code points
	Body          string // rendered plain text
	HTML          string // RenderEmailHTML output
}

// ApproveResult is returned by the first approval and, identically, by
// every repeat of it.
type ApproveResult struct {
	CampaignID uuid.UUID
	Version    int
	ApprovedAt time.Time
	// Messages is how many messages approval enqueued per channel.
	Messages map[channel.Channel]int64
}

// ConsentPatch changes a user's consent; nil fields stay as they are.
type ConsentPatch struct {
	GDPR  *bool
	SMS   *bool
	Email *bool
}

// Consent is a user's consent after a change.
type Consent struct {
	UserID    int64
	GDPR      bool
	SMS       bool
	Email     bool
	UpdatedAt time.Time
}

// ProgressSnapshot is the live delivery state (architecture §6.6).
type ProgressSnapshot struct {
	CampaignID   uuid.UUID
	Status       Status
	Channels     []ChannelProgress // in channel.All() order
	RecentErrors []RecentError     // newest first, at most 10
	At           time.Time
}

// ChannelProgress counts one channel's messages by status.
type ChannelProgress struct {
	Channel  channel.Channel
	Total    int64
	Queued   int64
	Sending  int64
	Retrying int64
	Sent     int64
	Failed   int64
	Dropped  int64
	// SentLast5s is the throughput: messages sent in the last 5 seconds.
	SentLast5s int64
}

// RecentError is a failed or dropped message, or a retry, without the
// recipient's address.
type RecentError struct {
	MessageID  uuid.UUID
	Channel    channel.Channel
	Status     string // retrying, failed or dropped
	Error      string // last_error or drop_reason
	HTTPStatus *int
	At         time.Time
}

// Sentinel errors. Validation failures are validation.Errors; generation
// failures are *generation.Error.
var (
	ErrNotFound        = errors.New("not found")
	ErrNoValidSegment  = errors.New("the campaign has no valid segment yet")
	ErrNotEditable     = errors.New("the campaign was approved and can no longer change")
	ErrNotReady        = errors.New("the campaign needs a valid segment and valid copy before approval")
	ErrVersionConflict = errors.New("the campaign changed since you reviewed it")
)

// Service is the campaign API. Package campaign provides the
// implementation; httpapi's tests may use a fake.
type Service interface {
	// Create validates the brief (non-empty after stripping control
	// characters, at most MaxBriefLength) and creates a draft.
	Create(ctx context.Context, brief string) (Campaign, error)
	Get(ctx context.Context, id uuid.UUID) (Campaign, error)
	// List returns campaigns, newest first.
	List(ctx context.Context) ([]Summary, error)

	// GenerateSegment generates, validates, describes and counts a rule,
	// replaces the campaign's segment and bumps the version.
	GenerateSegment(ctx context.Context, id uuid.UUID) (Campaign, error)
	// UpdateSegment takes a whole rule from the group builder (raw JSON,
	// decoded strictly by segment.Engine.Decode), recounts and bumps the
	// version.
	UpdateSegment(ctx context.Context, id uuid.UUID, rule json.RawMessage) (Campaign, error)

	// GenerateContent streams copy for the current valid segment through
	// emit, stores it with content_rule_text and bumps the version.
	// ErrNoValidSegment when there is no segment.
	GenerateContent(ctx context.Context, id uuid.UUID, emit func(generation.ContentEvent)) (Campaign, error)
	// UpdateContent takes edited copy (raw JSON, decoded strictly by
	// content.Engine.Decode) and bumps the version.
	UpdateContent(ctx context.Context, id uuid.UUID, c json.RawMessage) (Campaign, error)

	// Preview renders the copy for up to n (1..10) sample recipients.
	Preview(ctx context.Context, id uuid.UUID, n int) (Preview, error)

	// Approve moves a ready campaign to sending if version matches, and in
	// the same transaction snapshots the audience into messages and inserts
	// one River job per message. A repeat of the same approval returns the
	// same result; a stale version returns ErrVersionConflict.
	Approve(ctx context.Context, id uuid.UUID, version int) (ApproveResult, error)

	Progress(ctx context.Context, id uuid.UUID) (ProgressSnapshot, error)

	SegmentSchema() segment.BuilderSchema

	// SetConsent changes a user's consent (for the revocation scenario).
	SetConsent(ctx context.Context, userID int64, p ConsentPatch) (Consent, error)
}
