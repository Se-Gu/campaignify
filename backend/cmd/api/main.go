// Command api serves the HTTP API and its SSE streams (architecture §9) with
// /healthz and /readyz on HTTP_ADDR (default :8080). It runs no migrations:
// the setup service does that before the api starts.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/httpapi"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

const (
	service     = "api"
	defaultAddr = ":8080"
)

func main() {
	cfg, err := platform.Load(defaultAddr)
	if err != nil {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", service).Error("invalid configuration", slog.Any("err", err))
		os.Exit(1)
	}
	log := platform.NewLogger(os.Stdout, cfg.LogLevel, service)
	if err := run(cfg, log); err != nil {
		log.Error("api failed", slog.Any("err", err))
		os.Exit(1)
	}
	log.Info("stopped")
}

func run(cfg platform.Config, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	clock := platform.RealClock()
	client, err := llm.New(cfg.LLM, clock)
	if err != nil {
		return err
	}
	segments := segment.NewEngine()
	// One content engine: model output and human edits pass the same
	// validator.
	contents := content.NewEngine(cfg.Content.URLAllowlist)
	reg, metrics := platform.NewRegistry()
	gen := generation.New(generation.Config{
		LLM:      client,
		Segments: segments,
		Content:  contents,
		DB:       pool,
		Clock:    clock,
		Log:      log,
		Timeout:  cfg.LLM.Timeout,
		Metrics:  metrics,
	})

	// Insert-only River client: approval inserts the send jobs in its own
	// transaction. River copies Config.MaxAttempts into every inserted job,
	// so it must be the configured value, not River's default.
	rc, err := river.NewClient[pgx.Tx](riverpgxv5.New(pool), &river.Config{MaxAttempts: cfg.Delivery.MaxAttempts})
	if err != nil {
		return err
	}

	svc, err := campaign.New(campaign.Deps{
		Pool:         pool,
		River:        rc,
		Generation:   gen,
		Segments:     segments,
		Content:      contents,
		Progress:     progress.New(pool, clock),
		Clock:        clock,
		Log:          log,
		SendDeadline: cfg.Delivery.Deadline,
	})
	if err != nil {
		return err
	}

	// The api owns queue_depth: one sampler for the deployment, not one per
	// worker.
	go progress.RunQueueDepth(ctx, pool, metrics, 5*time.Second, log)

	// Valkey is checked for readiness only: the api itself never paces sends.
	rdb := platform.NewValkey(cfg.ValkeyAddr)
	defer rdb.Close()

	mux := http.NewServeMux()
	platform.MountHealth(mux, httpapi.ReadinessChecks(pool, rdb)...)
	mux.Handle("GET /metrics", httpapi.MetricsHandler(reg))
	mux.Handle("/api/", httpapi.New(svc, log, httpapi.Options{}))

	// No WriteTimeout: SSE responses stay open for as long as the stream runs.
	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Info("starting", slog.Any("config", cfg))
	return platform.Serve(ctx, srv, log, 10*time.Second)
}
