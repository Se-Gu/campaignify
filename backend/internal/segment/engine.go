package segment

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// engine is the Postgres implementation of Engine. It holds no state.
type engine struct{}

var _ Engine = engine{}

// NewEngine returns the segment engine (wired in cmd/api and cmd/worker).
func NewEngine() Engine { return engine{} }

func (engine) Decode(raw []byte) (Rule, validation.Errors) {
	var r Rule
	if errs := decodeStrict(raw, &r); len(errs) > 0 {
		return Rule{}, errs
	}
	if errs := validateRule(r); len(errs) > 0 {
		return r, errs
	}
	return r, nil
}

func (engine) Validate(r Rule) validation.Errors { return validateRule(r) }

func (engine) Describe(r Rule) string { return describe(r) }

func (engine) Count(ctx context.Context, q store.Querier, r Rule, now time.Time) (Counts, error) {
	pred, args, err := compile(r, now)
	if err != nil {
		return Counts{}, err
	}
	var c Counts
	var smsRows, emailRows int64
	err = q.QueryRow(ctx, countSQL(pred), args...).Scan(
		&c.Matched,
		&c.SMS.NoConsent, &c.SMS.InvalidAddress, &smsRows, &c.SMS.Reachable,
		&c.Email.NoConsent, &c.Email.InvalidAddress, &emailRows, &c.Email.Reachable,
	)
	if err != nil {
		return Counts{}, fmt.Errorf("segment: count: %w", err)
	}
	c.SMS.DuplicateAddress = smsRows - c.SMS.Reachable
	c.Email.DuplicateAddress = emailRows - c.Email.Reachable
	return c, nil
}

func (engine) Audience(r Rule, ch channel.Channel, now time.Time) (AudienceQuery, error) {
	if !ch.Valid() {
		return AudienceQuery{}, fmt.Errorf("segment: unknown channel %q", ch)
	}
	pred, args, err := compile(r, now)
	if err != nil {
		return AudienceQuery{}, err
	}
	return AudienceQuery{SQL: audienceSQL(pred, ch), Args: args}, nil
}

func (engine) PlaceholderMaxLengths(ctx context.Context, q store.Querier, r Rule, now time.Time) (map[string]int, error) {
	pred, args, err := compile(r, now)
	if err != nil {
		return nil, err
	}
	cols := make([]string, len(content.Placeholders))
	for i, name := range content.Placeholders {
		col, ok := placeholderColumns[name]
		if !ok {
			return nil, fmt.Errorf("segment: no column for placeholder %q", name)
		}
		cols[i] = "coalesce(max(char_length(" + col + ")), 0)"
	}
	sql := "SELECT " + strings.Join(cols, ", ") + "\nFROM users u\nWHERE " + pred +
		" AND (" + reachableSQL(channel.SMS) + " OR " + reachableSQL(channel.Email) + ")"
	vals := make([]int, len(cols))
	dest := make([]any, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if err := q.QueryRow(ctx, sql, args...).Scan(dest...); err != nil {
		return nil, fmt.Errorf("segment: placeholder lengths: %w", err)
	}
	out := make(map[string]int, len(vals))
	for i, name := range content.Placeholders {
		out[name] = vals[i]
	}
	return out, nil
}

func (engine) OutputSchema() map[string]any { return outputSchema() }
