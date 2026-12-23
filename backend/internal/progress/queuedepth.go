package progress

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// SampleQueueDepth sets platform.Metrics.QueueDepth{channel} to the number
// of messages not yet final (queued, sending, retrying) on each channel,
// counted in Postgres. A channel with nothing pending is set to 0, so the
// gauge falls when a campaign drains instead of keeping its last value.
//
// Only campaigns in status sending are scanned: the messages index starts
// with campaign_id, and a completed campaign has no pending messages. Scale
// limit: the cost grows with the number of campaigns being sent at once and
// their pending messages; past that, count in the worker's own transitions
// instead of sampling.
func SampleQueueDepth(ctx context.Context, db store.Querier, m *platform.Metrics) error {
	rows, err := db.Query(ctx, `
		SELECT m.channel, count(*)
		FROM campaigns c
		JOIN messages m ON m.campaign_id = c.id
		WHERE c.status = 'sending' AND m.status IN ('queued', 'sending', 'retrying')
		GROUP BY m.channel`)
	if err != nil {
		return fmt.Errorf("count queue depth: %w", err)
	}
	defer rows.Close()
	depth := map[channel.Channel]int64{}
	for rows.Next() {
		var (
			ch string
			n  int64
		)
		if err := rows.Scan(&ch, &n); err != nil {
			return fmt.Errorf("count queue depth: %w", err)
		}
		depth[channel.Channel(ch)] = n
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("count queue depth: %w", err)
	}
	for _, ch := range channel.All() {
		m.QueueDepth.WithLabelValues(string(ch)).Set(float64(depth[ch]))
	}
	return nil
}

// RunQueueDepth samples the queue depth at once and then every interval
// until ctx is done. A failed sample is logged and leaves the gauge as it
// was; the next tick tries again. log may be nil. cmd/api starts it in its
// own goroutine.
func RunQueueDepth(ctx context.Context, db store.Querier, m *platform.Metrics, every time.Duration, log *slog.Logger) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if every <= 0 {
		every = 5 * time.Second
	}
	sample := func() {
		if err := SampleQueueDepth(ctx, db, m); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "queue depth sample failed", slog.Any("err", err))
		}
	}
	sample()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sample()
		}
	}
}
