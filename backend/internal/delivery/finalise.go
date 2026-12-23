package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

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
	pool  *pgxpool.Pool
	clock platform.Clock
	log   *slog.Logger
}

// Work implements river.Worker.
func (w *FinaliseWorker) Work(ctx context.Context, _ *river.Job[jobs.FinaliseCampaigns]) error {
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
