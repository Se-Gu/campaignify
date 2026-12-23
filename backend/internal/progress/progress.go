// Package progress reads a campaign's live delivery state from Postgres:
// message counts per channel and status, throughput over the last five
// seconds and the most recent errors (architecture §6.6). It only reads;
// the worker writes the message statuses.
package progress

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// ThroughputWindow is the window of ChannelProgress.SentLast5s.
const ThroughputWindow = 5 * time.Second

// MaxRecentErrors caps ProgressSnapshot.RecentErrors.
const MaxRecentErrors = 10

// Reader builds snapshots. It implements campaign.ProgressSource.
type Reader struct {
	db    store.Querier
	clock platform.Clock
}

var _ campaign.ProgressSource = (*Reader)(nil)

// New returns a Reader on db (normally the pool).
func New(db store.Querier, clock platform.Clock) *Reader {
	return &Reader{db: db, clock: clock}
}

// Snapshot returns the campaign's current delivery state, or
// campaign.ErrNotFound. Every channel is listed, in channel.All() order,
// even when it has no messages.
func (r *Reader) Snapshot(ctx context.Context, id uuid.UUID) (campaign.ProgressSnapshot, error) {
	now := r.clock.Now()
	snap := campaign.ProgressSnapshot{CampaignID: id, At: now, RecentErrors: []campaign.RecentError{}}

	var status string
	err := r.db.QueryRow(ctx, `SELECT status FROM campaigns WHERE id = $1`, id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return campaign.ProgressSnapshot{}, fmt.Errorf("campaign %w", campaign.ErrNotFound)
	}
	if err != nil {
		return campaign.ProgressSnapshot{}, fmt.Errorf("load campaign status: %w", err)
	}
	snap.Status = campaign.Status(status)

	byChannel := map[channel.Channel]*campaign.ChannelProgress{}
	for _, ch := range channel.All() {
		byChannel[ch] = &campaign.ChannelProgress{Channel: ch}
	}

	rows, err := r.db.Query(ctx, `
		SELECT channel, status, count(*),
		       count(*) FILTER (WHERE status = 'sent' AND sent_at > $2)
		FROM messages WHERE campaign_id = $1
		GROUP BY channel, status`, id, now.Add(-ThroughputWindow))
	if err != nil {
		return campaign.ProgressSnapshot{}, fmt.Errorf("count messages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			ch, st    string
			n, recent int64
		)
		if err := rows.Scan(&ch, &st, &n, &recent); err != nil {
			return campaign.ProgressSnapshot{}, fmt.Errorf("count messages: %w", err)
		}
		cp, ok := byChannel[channel.Channel(ch)]
		if !ok {
			continue // the schema allows only sms and email
		}
		cp.Total += n
		cp.SentLast5s += recent
		switch st {
		case "queued":
			cp.Queued += n
		case "sending":
			cp.Sending += n
		case "retrying":
			cp.Retrying += n
		case "sent":
			cp.Sent += n
		case "failed":
			cp.Failed += n
		case "dropped":
			cp.Dropped += n
		}
	}
	if err := rows.Err(); err != nil {
		return campaign.ProgressSnapshot{}, fmt.Errorf("count messages: %w", err)
	}
	for _, ch := range channel.All() {
		snap.Channels = append(snap.Channels, *byChannel[ch])
	}

	// Recent errors: the current state of retrying, failed and dropped
	// messages, newest change first. Recipient addresses are not selected.
	erows, err := r.db.Query(ctx, `
		SELECT id, channel, status,
		       CASE WHEN status = 'dropped' THEN coalesce(drop_reason, '') ELSE coalesce(last_error, '') END,
		       last_http_status, updated_at
		FROM messages
		WHERE campaign_id = $1 AND status IN ('retrying', 'failed', 'dropped')
		ORDER BY updated_at DESC, id
		LIMIT $2`, id, MaxRecentErrors)
	if err != nil {
		return campaign.ProgressSnapshot{}, fmt.Errorf("recent errors: %w", err)
	}
	recent, err := pgx.CollectRows(erows, func(row pgx.CollectableRow) (campaign.RecentError, error) {
		var (
			e  campaign.RecentError
			ch string
		)
		err := row.Scan(&e.MessageID, &ch, &e.Status, &e.Error, &e.HTTPStatus, &e.At)
		e.Channel = channel.Channel(ch)
		return e, err
	})
	if err != nil {
		return campaign.ProgressSnapshot{}, fmt.Errorf("recent errors: %w", err)
	}
	snap.RecentErrors = append(snap.RecentErrors, recent...)
	return snap, nil
}
