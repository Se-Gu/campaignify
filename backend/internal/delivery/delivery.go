// Package delivery is the worker side of Flow B (architecture §6.2): River
// jobs that send one message each to the provider, and the periodic job that
// completes campaigns. It knows nothing about the LLM.
//
// cmd/worker wires it:
//
//	cfg, err := delivery.NewClientConfig(conf.Delivery, deps)
//	client, err := river.NewClient(riverpgxv5.New(pool), cfg)
//	client.Start(ctx)
package delivery

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/jobs"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// Deps are what the workers need. Every field is required.
type Deps struct {
	Pool *pgxpool.Pool
	// HTTP sends to the provider. Its Timeout should be PROVIDER_TIMEOUT.
	HTTP *http.Client
	// ProviderURL is the provider's base URL, such as http://mockprovider:8090.
	ProviderURL string
	// Content renders the templates (the real engine in cmd/worker, a fake in
	// tests).
	Content content.Engine
	Clock   platform.Clock
	Log     *slog.Logger
	Metrics *platform.Metrics
}

func (d Deps) validate() error {
	var errs []error
	if d.Pool == nil {
		errs = append(errs, errors.New("delivery: Pool is nil"))
	}
	if d.HTTP == nil {
		errs = append(errs, errors.New("delivery: HTTP is nil"))
	}
	if strings.TrimSpace(d.ProviderURL) == "" {
		errs = append(errs, errors.New("delivery: ProviderURL is empty"))
	}
	if d.Content == nil {
		errs = append(errs, errors.New("delivery: Content is nil"))
	}
	if d.Clock == nil {
		errs = append(errs, errors.New("delivery: Clock is nil"))
	}
	if d.Log == nil {
		errs = append(errs, errors.New("delivery: Log is nil"))
	}
	if d.Metrics == nil {
		errs = append(errs, errors.New("delivery: Metrics is nil"))
	}
	return errors.Join(errs...)
}

// AddWorkers registers the send and finalise workers on workers.
func AddWorkers(workers *river.Workers, d Deps) error {
	if err := d.validate(); err != nil {
		return err
	}
	river.AddWorker(workers, newSendWorker(d))
	river.AddWorker(workers, &FinaliseWorker{pool: d.Pool, clock: d.Clock, log: d.Log})
	return nil
}

// Queues returns one queue per channel with concurrency workers each, and
// the maintenance queue (one worker) for the finaliser.
func Queues(concurrency int) map[string]river.QueueConfig {
	q := map[string]river.QueueConfig{
		jobs.QueueMaintenance: {MaxWorkers: 1},
	}
	for _, ch := range channel.All() {
		q[string(ch)] = river.QueueConfig{MaxWorkers: concurrency}
	}
	return q
}

// NewClientConfig returns the River configuration of the worker process:
// workers, queues, the periodic finaliser, timeouts and attempts from cfg.
func NewClientConfig(cfg platform.DeliveryConfig, d Deps) (*river.Config, error) {
	workers := river.NewWorkers()
	if err := AddWorkers(workers, d); err != nil {
		return nil, err
	}
	return &river.Config{
		Logger:               d.Log,
		Queues:               Queues(cfg.Concurrency),
		Workers:              workers,
		PeriodicJobs:         []*river.PeriodicJob{FinalisePeriodicJob(cfg.FinaliseInterval)},
		JobTimeout:           cfg.JobTimeout,
		RescueStuckJobsAfter: cfg.RescueAfter,
		MaxAttempts:          cfg.MaxAttempts,
	}, nil
}
