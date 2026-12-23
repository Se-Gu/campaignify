package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// ProgressSource reads a campaign's live delivery snapshot. Package progress
// provides it; it is injected because progress imports this package for
// ProgressSnapshot, so this package cannot import progress.
type ProgressSource interface {
	Snapshot(ctx context.Context, id uuid.UUID) (ProgressSnapshot, error)
}

// Deps are the collaborators of the Postgres-backed Service.
type Deps struct {
	Pool *pgxpool.Pool
	// River inserts the send jobs at approval. An insert-only client (no
	// queues, no workers) is enough. Its Config.MaxAttempts becomes each
	// job's max_attempts, so it must be SEND_MAX_ATTEMPTS.
	River      *river.Client[pgx.Tx]
	Generation generation.Service
	Segments   segment.Engine
	// Content validates, measures and renders copy: human edits (PUT
	// content), the preview and the approval-time check all go through it,
	// the same engine that validates model output (architecture §7.3).
	Content  content.Engine
	Progress ProgressSource
	Clock    platform.Clock
	Log      *slog.Logger
	// SendDeadline is how long after approval a message may still be sent
	// (SEND_DEADLINE); it becomes messages.deadline_at.
	SendDeadline time.Duration
}

type service struct {
	pool     *pgxpool.Pool
	river    *river.Client[pgx.Tx]
	gen      generation.Service
	seg      segment.Engine
	content  content.Engine
	progress ProgressSource
	clock    platform.Clock
	log      *slog.Logger
	deadline time.Duration
}

var _ Service = (*service)(nil)

// New returns the Postgres-backed Service.
func New(d Deps) (Service, error) {
	switch {
	case d.Pool == nil:
		return nil, errors.New("campaign: Pool is required")
	case d.River == nil:
		return nil, errors.New("campaign: River is required")
	case d.Generation == nil:
		return nil, errors.New("campaign: Generation is required")
	case d.Segments == nil:
		return nil, errors.New("campaign: Segments is required")
	case d.Content == nil:
		return nil, errors.New("campaign: Content is required")
	case d.Progress == nil:
		return nil, errors.New("campaign: Progress is required")
	case d.Clock == nil:
		return nil, errors.New("campaign: Clock is required")
	case d.SendDeadline <= 0:
		return nil, errors.New("campaign: SendDeadline must be positive")
	}
	log := d.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &service{
		pool: d.Pool, river: d.River, gen: d.Generation, seg: d.Segments, content: d.Content,
		progress: d.Progress, clock: d.Clock, log: log, deadline: d.SendDeadline,
	}, nil
}

// notFound wraps ErrNotFound so the message names the resource.
func notFound() error { return fmt.Errorf("campaign %w", ErrNotFound) }

// --- create, read, list -----------------------------------------------------

// SanitizeBrief removes control characters other than newline and tab,
// plus the invisible characters that can hide instructions from the
// marketer while the model still reads them (Unicode tag characters,
// bidirectional overrides, zero-width space, word joiner, byte-order mark),
// and trims surrounding whitespace (architecture §5, §7.5). Zero-width
// joiners stay: emoji and several scripts need them.
func SanitizeBrief(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || isInvisibleFormat(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

func isInvisibleFormat(r rune) bool {
	switch {
	case r == 0x200B || r == 0x2060 || r == 0xFEFF: // zero-width space, word joiner, BOM
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069: // bidi embeddings, overrides, isolates
		return true
	case r >= 0xE0000 && r <= 0xE007F: // tag characters ("ASCII smuggling")
		return true
	}
	return false
}

func validateBrief(brief string) validation.Errors {
	if brief == "" {
		return validation.Errors{{Path: "brief", Code: validation.CodeRequired, Message: "the brief is empty"}}
	}
	if n := utf8.RuneCountInString(brief); n > MaxBriefLength {
		return validation.Errors{{Path: "brief", Code: validation.CodeTooLong,
			Message: fmt.Sprintf("the brief is %d characters; the limit is %d", n, MaxBriefLength)}}
	}
	return nil
}

func (s *service) Create(ctx context.Context, brief string) (Campaign, error) {
	brief = SanitizeBrief(brief)
	if errs := validateBrief(brief); len(errs) > 0 {
		return Campaign{}, errs
	}
	now := s.clock.Now()
	var id uuid.UUID
	err := s.pool.QueryRow(ctx,
		`INSERT INTO campaigns (brief, created_at, updated_at) VALUES ($1, $2, $2) RETURNING id`,
		brief, now).Scan(&id)
	if err != nil {
		return Campaign{}, fmt.Errorf("insert campaign: %w", err)
	}
	return s.Get(ctx, id)
}

const campaignColumns = `id, brief, status, version, rule, rule_text, sms_template, email_subject,
	email_body, content_rule_text, approved_version, approved_at, completed_at, created_at, updated_at`

// load reads a campaign without counting its audience.
func (s *service) load(ctx context.Context, q store.Querier, id uuid.UUID) (Campaign, error) {
	var (
		c                                 Campaign
		status                            string
		rule                              []byte
		ruleText, sms, subject, body, crt *string
	)
	err := q.QueryRow(ctx, `SELECT `+campaignColumns+` FROM campaigns WHERE id = $1`, id).Scan(
		&c.ID, &c.Brief, &status, &c.Version, &rule, &ruleText, &sms, &subject,
		&body, &crt, &c.ApprovedVersion, &c.ApprovedAt, &c.CompletedAt, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Campaign{}, notFound()
	}
	if err != nil {
		return Campaign{}, fmt.Errorf("load campaign: %w", err)
	}
	c.Status = Status(status)
	if rule != nil {
		var r segment.Rule
		if err := json.Unmarshal(rule, &r); err != nil {
			return Campaign{}, fmt.Errorf("decode stored rule: %w", err)
		}
		c.Segment = &Segment{Rule: normaliseRule(r), RuleText: deref(ruleText)}
	}
	if sms != nil {
		c.Content = &content.Content{SMS: *sms, EmailSubject: deref(subject), EmailBody: deref(body)}
		c.ContentRuleText = deref(crt)
	}
	return c, nil
}

func (s *service) Get(ctx context.Context, id uuid.UUID) (Campaign, error) {
	c, err := s.load(ctx, s.pool, id)
	if err != nil {
		return Campaign{}, err
	}
	if c.Segment != nil {
		// Recounted on every read: consent can change (docs/api.md).
		counts, err := s.seg.Count(ctx, s.pool, c.Segment.Rule, s.clock.Now())
		if err != nil {
			return Campaign{}, fmt.Errorf("count audience: %w", err)
		}
		c.Segment.Counts = counts
		lengths, err := s.seg.PlaceholderMaxLengths(ctx, s.pool, c.Segment.Rule, s.clock.Now())
		if err != nil {
			return Campaign{}, fmt.Errorf("placeholder lengths: %w", err)
		}
		c.Segment.PlaceholderLengths = lengths
	}
	return c, nil
}

func (s *service) List(ctx context.Context) ([]Summary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, brief, coalesce(segment_name, ''), status, created_at, approved_at, completed_at
		FROM campaigns ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list campaigns: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Summary, error) {
		var (
			sum    Summary
			status string
		)
		err := row.Scan(&sum.ID, &sum.Brief, &sum.SegmentName, &status, &sum.CreatedAt, &sum.ApprovedAt, &sum.CompletedAt)
		sum.Status = Status(status)
		return sum, err
	})
	if err != nil {
		return nil, fmt.Errorf("list campaigns: %w", err)
	}
	if out == nil {
		out = []Summary{}
	}
	return out, nil
}

// --- generation -------------------------------------------------------------

func editable(st Status) bool { return st == StatusDraft || st == StatusReady }

// checkStoredSegment returns ErrNoValidSegment when the campaign has no
// segment, or when the stored rule no longer passes the validator
// (reference data or the validator itself may have changed since it was
// saved). Copy is written, edited and previewed only for an audience that
// can actually be selected.
func (s *service) checkStoredSegment(ctx context.Context, c Campaign) error {
	if c.Segment == nil {
		return ErrNoValidSegment
	}
	if errs := s.seg.Validate(c.Segment.Rule); len(errs) > 0 {
		s.log.WarnContext(ctx, "stored segment rule no longer validates",
			slog.String("campaign_id", c.ID.String()), slog.String("errors", errs.Error()))
		return ErrNoValidSegment
	}
	return nil
}

func (s *service) GenerateSegment(ctx context.Context, id uuid.UUID) (Campaign, error) {
	c, err := s.load(ctx, s.pool, id)
	if err != nil {
		return Campaign{}, err
	}
	if !editable(c.Status) {
		return Campaign{}, ErrNotEditable
	}
	// The model call runs outside any transaction: it can take seconds.
	res, err := s.gen.GenerateSegment(ctx, generation.SegmentRequest{CampaignID: id, Brief: c.Brief})
	if err != nil {
		return Campaign{}, err
	}
	return s.saveSegment(ctx, id, res.Rule)
}

// saveSegment stores a rule, its rule_text and name, and bumps the version.
// The campaign is ready when copy already exists (the copy may then be
// stale, which the UI shows; approval is still allowed).
func (s *service) saveSegment(ctx context.Context, id uuid.UUID, rule segment.Rule) (Campaign, error) {
	// Defence in depth: generation already validated the rule.
	if errs := s.seg.Validate(rule); len(errs) > 0 {
		return Campaign{}, errs
	}
	rule = normaliseRule(rule)
	raw, err := json.Marshal(rule)
	if err != nil {
		return Campaign{}, fmt.Errorf("encode rule: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE campaigns
		SET rule = $2, rule_text = $3, segment_name = $4, version = version + 1,
		    status = CASE WHEN sms_template IS NULL THEN 'draft' ELSE 'ready' END,
		    updated_at = $5
		WHERE id = $1 AND status IN ('draft', 'ready')`,
		id, raw, s.seg.Describe(rule), rule.SegmentName, s.clock.Now())
	if err != nil {
		return Campaign{}, fmt.Errorf("save segment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return Campaign{}, s.whyNotEditable(ctx, id)
	}
	return s.Get(ctx, id)
}

func (s *service) GenerateContent(ctx context.Context, id uuid.UUID, emit func(generation.ContentEvent)) (Campaign, error) {
	c, err := s.load(ctx, s.pool, id)
	if err != nil {
		return Campaign{}, err
	}
	if !editable(c.Status) {
		return Campaign{}, ErrNotEditable
	}
	if c.Segment == nil {
		return Campaign{}, ErrNoValidSegment
	}
	if err := s.checkStoredSegment(ctx, c); err != nil {
		return Campaign{}, err
	}
	lengths, err := s.seg.PlaceholderMaxLengths(ctx, s.pool, c.Segment.Rule, s.clock.Now())
	if err != nil {
		return Campaign{}, fmt.Errorf("placeholder lengths: %w", err)
	}
	res, err := s.gen.GenerateContent(ctx, generation.ContentRequest{
		CampaignID: id,
		Brief:      c.Brief,
		RuleText:   c.Segment.RuleText,
		Lengths:    content.PlaceholderLengths(lengths),
	}, emit)
	if err != nil {
		return Campaign{}, err
	}
	// content_rule_text records the rule_text the copy was written for, so
	// a later segment change shows as stale copy.
	tag, err := s.pool.Exec(ctx, `
		UPDATE campaigns
		SET sms_template = $2, email_subject = $3, email_body = $4, content_rule_text = $5,
		    version = version + 1, status = 'ready', updated_at = $6
		WHERE id = $1 AND status IN ('draft', 'ready') AND rule IS NOT NULL`,
		id, res.Content.SMS, res.Content.EmailSubject, res.Content.EmailBody, c.Segment.RuleText, s.clock.Now())
	if err != nil {
		return Campaign{}, fmt.Errorf("save content: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return Campaign{}, s.whyNotEditable(ctx, id)
	}
	return s.Get(ctx, id)
}

// whyNotEditable explains a conditional update that changed nothing.
func (s *service) whyNotEditable(ctx context.Context, id uuid.UUID) error {
	c, err := s.load(ctx, s.pool, id)
	if err != nil {
		return err
	}
	if !editable(c.Status) {
		return ErrNotEditable
	}
	if c.Segment == nil {
		return ErrNoValidSegment
	}
	return fmt.Errorf("campaign %s: conditional update matched no row", id)
}

// --- approval ---------------------------------------------------------------

// Approve runs architecture §6.1 in one transaction: compare-and-set
// ready→sending on the reviewed version, snapshot the audience into
// messages (the unique constraint makes a duplicate row impossible), and
// insert one River job per new message. Nothing is committed unless all of
// it succeeds.
func (s *service) Approve(ctx context.Context, id uuid.UUID, version int) (ApproveResult, error) {
	var res ApproveResult
	err := store.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		now := s.clock.Now()
		tag, err := tx.Exec(ctx, `
			UPDATE campaigns
			SET status = 'sending', approved_version = $2, approved_at = $3, updated_at = $3
			WHERE id = $1 AND status = 'ready' AND version = $2`,
			id, version, now)
		if err != nil {
			return fmt.Errorf("approve campaign: %w", err)
		}
		if tag.RowsAffected() == 0 {
			// Not ours to approve now: a repeat, a stale version, or not ready.
			if err := s.rejectApproval(ctx, tx, id, version); err != nil {
				return err
			}
			res, err = approveResult(ctx, tx, id)
			return err
		}

		// The row is locked by our update, so what we read now is what we
		// approve. Everything below uses tx, never the pool: a waiting
		// approval must not starve the pool the winner needs.
		c, err := s.load(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := s.checkApprovable(ctx, tx, c, now); err != nil {
			return err // rolls back the status change
		}
		rule := c.Segment.Rule

		deadline := now.Add(s.deadline)
		var params []river.InsertManyParams
		for _, ch := range channel.All() {
			ids, err := s.snapshotAudience(ctx, tx, id, rule, ch, now, deadline)
			if err != nil {
				return err
			}
			for _, mid := range ids {
				params = append(params, jobs.SendMessageParams(mid, ch))
			}
		}
		if len(params) > 0 { // River rejects an empty batch
			if _, err := s.river.InsertManyFastTx(ctx, tx, params); err != nil {
				return fmt.Errorf("insert send jobs: %w", err)
			}
		}
		res, err = approveResult(ctx, tx, id)
		return err
	})
	if err != nil {
		return ApproveResult{}, err
	}
	return res, nil
}

// checkApprovable re-validates the segment and the copy at approval, against
// the worst-case lengths of the audience as it is now: consent or an edit
// may have changed them since the marketer last saw the counters. An
// invalid pair is "not ready", with the validator's errors in the message.
func (s *service) checkApprovable(ctx context.Context, q store.Querier, c Campaign, now time.Time) error {
	if c.Segment == nil || c.Content == nil {
		return ErrNotReady
	}
	if errs := s.seg.Validate(c.Segment.Rule); len(errs) > 0 {
		return fmt.Errorf("%w: the segment rule is invalid: %s", ErrNotReady, errs.Error())
	}
	lengths, err := s.seg.PlaceholderMaxLengths(ctx, q, c.Segment.Rule, now)
	if err != nil {
		return fmt.Errorf("placeholder lengths: %w", err)
	}
	if errs := s.content.Validate(*c.Content, content.PlaceholderLengths(lengths)); len(errs) > 0 {
		return fmt.Errorf("%w: the copy is invalid: %s", ErrNotReady, errs.Error())
	}
	return nil
}

// rejectApproval returns nil when the campaign was already approved at
// version (the caller then returns the stored result), or the error that
// explains why it cannot be approved.
func (s *service) rejectApproval(ctx context.Context, q store.Querier, id uuid.UUID, version int) error {
	var (
		status          string
		current         int
		approvedVersion *int
	)
	err := q.QueryRow(ctx, `SELECT status, version, approved_version FROM campaigns WHERE id = $1`, id).
		Scan(&status, &current, &approvedVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound()
	}
	if err != nil {
		return fmt.Errorf("load campaign: %w", err)
	}
	switch {
	case approvedVersion != nil && *approvedVersion == version:
		return nil
	case current != version || approvedVersion != nil:
		return fmt.Errorf("%w (you reviewed version %d, it is now version %d)", ErrVersionConflict, version, current)
	default:
		return ErrNotReady
	}
}

// snapshotAudience inserts one queued message per reachable recipient of
// ch and returns the IDs of the rows it inserted. The audience SQL comes
// from segment (parameterised, $1..$n); our own arguments follow it.
func (s *service) snapshotAudience(ctx context.Context, tx pgx.Tx, id uuid.UUID, rule segment.Rule,
	ch channel.Channel, now, deadline time.Time) ([]uuid.UUID, error) {
	aq, err := s.seg.Audience(rule, ch, now)
	if err != nil {
		return nil, fmt.Errorf("audience %s: %w", ch, err)
	}
	n := len(aq.Args)
	sql := fmt.Sprintf(`
		INSERT INTO messages (campaign_id, user_id, channel, recipient, deadline_at, created_at, updated_at)
		SELECT $%[1]d::uuid, a.user_id, $%[2]d::text, a.recipient, $%[3]d::timestamptz, $%[4]d::timestamptz, $%[4]d::timestamptz
		FROM (%[5]s) a
		ON CONFLICT (campaign_id, channel, recipient) DO NOTHING
		RETURNING id`, n+1, n+2, n+3, n+4, aq.SQL)
	args := make([]any, 0, n+4)
	args = append(args, aq.Args...)
	args = append(args, id, string(ch), deadline, now)
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("snapshot %s audience: %w", ch, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("snapshot %s audience: %w", ch, err)
	}
	return ids, nil
}

// approveResult reads the approval back from the database, so the first
// approval and every repeat of it return the same value.
func approveResult(ctx context.Context, q store.Querier, id uuid.UUID) (ApproveResult, error) {
	var (
		version    *int
		approvedAt *time.Time
		sms, email int64
	)
	err := q.QueryRow(ctx, `
		SELECT c.approved_version, c.approved_at,
		       count(m.id) FILTER (WHERE m.channel = 'sms'),
		       count(m.id) FILTER (WHERE m.channel = 'email')
		FROM campaigns c LEFT JOIN messages m ON m.campaign_id = c.id
		WHERE c.id = $1
		GROUP BY c.id`, id).Scan(&version, &approvedAt, &sms, &email)
	if err != nil {
		return ApproveResult{}, fmt.Errorf("read approval: %w", err)
	}
	if version == nil || approvedAt == nil {
		return ApproveResult{}, fmt.Errorf("campaign %s: approval not recorded", id)
	}
	return ApproveResult{
		CampaignID: id,
		Version:    *version,
		ApprovedAt: *approvedAt,
		Messages:   map[channel.Channel]int64{channel.SMS: sms, channel.Email: email},
	}, nil
}

// --- progress, schema -------------------------------------------------------

func (s *service) Progress(ctx context.Context, id uuid.UUID) (ProgressSnapshot, error) {
	return s.progress.Snapshot(ctx, id)
}

func (s *service) SegmentSchema() segment.BuilderSchema { return segment.Schema() }

// --- edits, preview, consent ---------------------------------------------------

// UpdateSegment stores a whole rule from the group builder. The rule goes
// through the same strict decoder and validator as the model's output, then
// the same save as a generated one: recount, rule_text, version + 1. Copy
// written for the old rule_text shows as stale.
func (s *service) UpdateSegment(ctx context.Context, id uuid.UUID, raw json.RawMessage) (Campaign, error) {
	c, err := s.load(ctx, s.pool, id)
	if err != nil {
		return Campaign{}, err
	}
	if !editable(c.Status) {
		return Campaign{}, ErrNotEditable
	}
	rule, errs := s.seg.Decode(raw)
	if len(errs) > 0 {
		return Campaign{}, errs
	}
	return s.saveSegment(ctx, id, rule)
}

// UpdateContent stores edited copy. It goes through the same validator as
// the model's output, with the worst-case lengths of the current audience.
// The copy now belongs to the current rule_text: a marketer who edits it
// after a segment change has seen the new audience, so the stale warning
// clears (architecture §5: "the marketer may have edited the copy to match").
func (s *service) UpdateContent(ctx context.Context, id uuid.UUID, raw json.RawMessage) (Campaign, error) {
	c, err := s.load(ctx, s.pool, id)
	if err != nil {
		return Campaign{}, err
	}
	if !editable(c.Status) {
		return Campaign{}, ErrNotEditable
	}
	if err := s.checkStoredSegment(ctx, c); err != nil {
		return Campaign{}, err
	}
	lengths, err := s.seg.PlaceholderMaxLengths(ctx, s.pool, c.Segment.Rule, s.clock.Now())
	if err != nil {
		return Campaign{}, fmt.Errorf("placeholder lengths: %w", err)
	}
	cc, errs := s.content.Decode(raw, content.PlaceholderLengths(lengths))
	if len(errs) > 0 {
		return Campaign{}, errs
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE campaigns
		SET sms_template = $2, email_subject = $3, email_body = $4, content_rule_text = $5,
		    version = version + 1, status = 'ready', updated_at = $6
		WHERE id = $1 AND status IN ('draft', 'ready') AND rule IS NOT NULL`,
		id, cc.SMS, cc.EmailSubject, cc.EmailBody, c.Segment.RuleText, s.clock.Now())
	if err != nil {
		return Campaign{}, fmt.Errorf("save content: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return Campaign{}, s.whyNotEditable(ctx, id)
	}
	return s.Get(ctx, id)
}

// MaxPreviewSamples is the most recipients one preview renders.
const MaxPreviewSamples = 10

// Preview renders the copy for the first n reachable recipients of the
// segment (user ID order, a user reachable on either channel), and measures
// the worst case for the whole audience.
func (s *service) Preview(ctx context.Context, id uuid.UUID, n int) (Preview, error) {
	n = min(max(n, 1), MaxPreviewSamples)
	c, err := s.load(ctx, s.pool, id)
	if err != nil {
		return Preview{}, err
	}
	if err := s.checkStoredSegment(ctx, c); err != nil {
		return Preview{}, err
	}
	if c.Content == nil {
		return Preview{}, fmt.Errorf("%w: the campaign has no copy to preview yet", ErrNotReady)
	}
	now := s.clock.Now()
	rule := c.Segment.Rule

	// The n lowest user IDs of each channel's audience. The n lowest of the
	// union are among them, and a user in the union is on a channel exactly
	// when that channel's list holds them (their rank there is no worse).
	reach := make(map[channel.Channel]map[int64]bool, 2)
	seen := map[int64]bool{}
	var ids []int64
	for _, ch := range channel.All() {
		aq, err := s.seg.Audience(rule, ch, now)
		if err != nil {
			return Preview{}, fmt.Errorf("audience %s: %w", ch, err)
		}
		sql := fmt.Sprintf(`SELECT a.user_id FROM (%s) a ORDER BY a.user_id LIMIT $%d`, aq.SQL, len(aq.Args)+1)
		rows, err := s.pool.Query(ctx, sql, append(aq.Args[:len(aq.Args):len(aq.Args)], n)...)
		if err != nil {
			return Preview{}, fmt.Errorf("sample %s audience: %w", ch, err)
		}
		users, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return Preview{}, fmt.Errorf("sample %s audience: %w", ch, err)
		}
		reach[ch] = make(map[int64]bool, len(users))
		for _, u := range users {
			reach[ch][u] = true
			if !seen[u] {
				seen[u] = true
				ids = append(ids, u)
			}
		}
	}
	slices.Sort(ids)
	if len(ids) > n {
		ids = ids[:n]
	}

	type person struct {
		id                      int64
		first, last, city, name string
	}
	people := make([]person, 0, len(ids))
	if len(ids) > 0 {
		rows, err := s.pool.Query(ctx,
			`SELECT id, first_name, last_name, city FROM users WHERE id = ANY($1) ORDER BY id`, ids)
		if err != nil {
			return Preview{}, fmt.Errorf("load sample users: %w", err)
		}
		people, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (person, error) {
			var p person
			err := row.Scan(&p.id, &p.first, &p.last, &p.city)
			p.name = strings.TrimSpace(p.first + " " + p.last)
			return p, err
		})
		if err != nil {
			return Preview{}, fmt.Errorf("load sample users: %w", err)
		}
	}

	cc := *c.Content
	samples := make([]Sample, 0, len(people))
	for _, p := range people {
		vars := content.Vars{"first_name": p.first, "last_name": p.last, "city": p.city}
		smp := Sample{UserID: p.id, Name: p.name, City: p.city}
		if reach[channel.SMS][p.id] {
			text := s.content.Render(cc.SMS, vars)
			info := content.RenderedSMSInfo(text)
			smp.SMS = &RenderedSMS{Text: text, Length: utf8.RuneCountInString(text), Encoding: info.Encoding, Parts: info.Parts}
		}
		if reach[channel.Email][p.id] {
			subject := s.content.Render(cc.EmailSubject, vars)
			smp.Email = &RenderedEmail{
				Subject:       subject,
				SubjectLength: utf8.RuneCountInString(subject),
				Body:          s.content.Render(cc.EmailBody, vars),
				HTML:          s.content.RenderEmailHTML(cc.EmailSubject, cc.EmailBody, vars),
			}
		}
		samples = append(samples, smp)
	}

	lengths, err := s.seg.PlaceholderMaxLengths(ctx, s.pool, rule, now)
	if err != nil {
		return Preview{}, fmt.Errorf("placeholder lengths: %w", err)
	}
	return Preview{Samples: samples, Measurement: s.content.Measure(cc, content.PlaceholderLengths(lengths))}, nil
}

// SetConsent changes a user's consent. Absent fields keep their value, and
// consent_updated_at moves only when a value actually changes. A message
// already queued to a user who lost consent is dropped by the worker's
// send-time re-check (architecture §6.5); this method does not touch
// messages.
func (s *service) SetConsent(ctx context.Context, userID int64, p ConsentPatch) (Consent, error) {
	var c Consent
	c.UserID = userID
	err := s.pool.QueryRow(ctx, `
		UPDATE users SET
		    consent_updated_at = CASE
		        WHEN ($2::boolean IS NOT NULL AND $2::boolean IS DISTINCT FROM gdpr_optin)
		          OR ($3::boolean IS NOT NULL AND $3::boolean IS DISTINCT FROM sms_optin)
		          OR ($4::boolean IS NOT NULL AND $4::boolean IS DISTINCT FROM email_optin)
		        THEN $5::timestamptz ELSE consent_updated_at END,
		    gdpr_optin  = coalesce($2::boolean, gdpr_optin),
		    sms_optin   = coalesce($3::boolean, sms_optin),
		    email_optin = coalesce($4::boolean, email_optin)
		WHERE id = $1
		RETURNING gdpr_optin, sms_optin, email_optin, coalesce(consent_updated_at, created_at)`,
		userID, p.GDPR, p.SMS, p.Email, s.clock.Now()).Scan(&c.GDPR, &c.SMS, &c.Email, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Consent{}, fmt.Errorf("user %w", ErrNotFound)
	}
	if err != nil {
		return Consent{}, fmt.Errorf("set consent: %w", err)
	}
	return c, nil
}

// --- helpers ------------------------------------------------------------------

// normaliseRule turns absent note lists into empty ones, so the API always
// returns [] rather than null.
func normaliseRule(r segment.Rule) segment.Rule {
	if r.Assumptions == nil {
		r.Assumptions = []string{}
	}
	if r.Unsupported == nil {
		r.Unsupported = []string{}
	}
	return r
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
