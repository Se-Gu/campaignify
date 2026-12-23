package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// FinalisePeriodicJob inserts a FinaliseCampaigns job every interval on the
// maintenance queue. One attempt only: a failed run is simply replaced by the
// next one, so retries would only pile up.
func FinalisePeriodicJob(interval time.Duration) *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(interval),
		func() (river.JobArgs, *river.InsertOpts) {
			return jobs.FinaliseCampaigns{}, &river.InsertOpts{Queue: jobs.QueueMaintenance, MaxAttempts: 1}
		},
		&river.PeriodicJobOpts{ID: jobs.FinaliseCampaigns{}.Kind(), RunOnStart: true},
	)
}

// FinaliseWorker runs FinaliseCampaigns.
type FinaliseWorker struct {
	river.WorkerDefaults[jobs.FinaliseCampaigns]
	pool    *pgxpool.Pool
	clock   platform.Clock
	log     *slog.Logger
	metrics *platform.Metrics
}

// Work implements river.Worker.
func (w *FinaliseWorker) Work(ctx context.Context, _ *river.Job[jobs.FinaliseCampaigns]) error {
	// First fail what River gave up on, so the campaign below can complete.
	// A failure here must not stop campaigns from completing.
	failed, err := FailAbandonedMessages(ctx, w.pool, w.clock.Now())
	if err != nil {
		w.log.Warn("could not fail abandoned messages", slog.Any("err", err))
	}
	for ch, n := range failed {
		if w.metrics != nil {
			w.metrics.Messages.WithLabelValues(string(ch), "failed").Add(float64(n))
		}
		w.log.Warn("messages failed: their job was discarded or cancelled", slog.String("channel", string(ch)), slog.Int("count", n))
	}
	n, err := FinaliseCampaigns(ctx, w.pool, w.clock.Now())
	if err != nil {
		return err
	}
	if n > 0 {
		w.log.Info("campaigns completed", slog.Int64("count", n))
	}
	return nil
}

// FinaliseCampaigns moves every sending campaign with no queued, sending or
// retrying message to completed, and returns how many it moved.
//
// It is one conditional UPDATE, so concurrent runs cannot both complete a
// campaign. It is safe against a message changing under it: approval inserts
// the messages in the same transaction that sets the campaign to sending, and
// a final message never becomes non-final again (trigger), so "no non-final
// message" cannot stop being true once it is observed.
func FinaliseCampaigns(ctx context.Context, q store.Querier, now time.Time) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE campaigns c
		   SET status = 'completed', completed_at = $1, updated_at = $1
		 WHERE c.status = 'sending'
		   AND NOT EXISTS (
		         SELECT 1 FROM messages m
		          WHERE m.campaign_id = c.id
		            AND m.status IN ('queued', 'sending', 'retrying'))`, now)
	if err != nil {
		return 0, fmt.Errorf("finalise campaigns: %w", err)
	}
	return tag.RowsAffected(), nil
}

// AbandonedNote is in last_error of a message whose job River gave up on.
const AbandonedNote = "the send job was discarded or cancelled before the message was final (attempts or rescues used up); " + AmbiguousNote

// FailAbandonedMessages marks failed every non-final message whose send job
// River discarded or cancelled with no other job left for it, and returns how
// many per channel.
//
// The worker marks a message failed itself on its last attempt, but it cannot
// when it never runs again: a worker killed on the last attempt, or a job
// that timed out repeatedly, is discarded by River's rescuer without calling
// Work. Without this, such a message would stay sending for good and its
// campaign would never complete. The provider may have accepted it, so the
// note says so (D6). It is one conditional UPDATE and never touches a final
// message.
func FailAbandonedMessages(ctx context.Context, q store.Querier, now time.Time) (map[channel.Channel]int, error) {
	rows, err := q.Query(ctx, `
		UPDATE messages m
		   SET status = 'failed', last_error = $2, updated_at = $1
		  FROM river_job j
		 WHERE j.kind = $3
		   AND j.state IN ('discarded', 'cancelled')
		   AND j.args->>'message_id' = m.id::text
		   AND m.status IN ('queued', 'sending', 'retrying')
		   AND NOT EXISTS (
		         SELECT 1 FROM river_job live
		          WHERE live.kind = $3
		            AND live.args->>'message_id' = m.id::text
		            AND live.state NOT IN ('discarded', 'cancelled', 'completed'))
		RETURNING m.channel`, now, AbandonedNote, jobs.SendMessage{}.Kind())
	if err != nil {
		return nil, fmt.Errorf("fail abandoned messages: %w", err)
	}
	defer rows.Close()
	out := map[channel.Channel]int{}
	for rows.Next() {
		var ch string
		if err := rows.Scan(&ch); err != nil {
			return nil, fmt.Errorf("fail abandoned messages: %w", err)
		}
		out[channel.Channel(ch)]++
	}
	return out, rows.Err()
}
