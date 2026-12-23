// Command worker runs the River delivery workers and the campaign finaliser
// (architecture §6.2), with /healthz and /readyz on HTTP_ADDR (default
// :8081). It never talks to the LLM. Several replicas run at once.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/delivery"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/ratelimit"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

const (
	service     = "worker"
	defaultAddr = ":8081"
)

func main() {
	cfg, err := platform.Load(defaultAddr)
	if err != nil {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", service).Error("invalid configuration", slog.Any("err", err))
		os.Exit(1)
	}
	log := platform.NewLogger(os.Stdout, cfg.LogLevel, service)
	if err := run(cfg, log); err != nil {
		log.Error("worker failed", slog.Any("err", err))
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

	// Valkey holds the shared rate limit and channel pause (D4). The client
	// connects on first use; /readyz reports it through limiter.Ready.
	rdb := platform.NewValkey(cfg.ValkeyAddr)
	defer rdb.Close()
	limiter, err := ratelimit.New(rdb, ratelimit.Options{Prefix: "", RatePerSecond: cfg.Delivery.RatePerSecond})
	if err != nil {
		return err
	}

	reg, metrics := platform.NewRegistry()
	rcfg, err := delivery.NewClientConfig(cfg.Delivery, delivery.Deps{
		Pool:        pool,
		HTTP:        &http.Client{Timeout: cfg.Delivery.ProviderTimeout},
		ProviderURL: cfg.Delivery.ProviderURL,
		Content:     content.NewEngine(cfg.Content.URLAllowlist),
		Clock:       platform.RealClock(),
		Log:         log,
		Metrics:     metrics,
		Limiter:     limiter,
	})
	if err != nil {
		return err
	}
	rc, err := river.NewClient[pgx.Tx](riverpgxv5.New(pool), rcfg)
	if err != nil {
		return err
	}
	if err := rc.Start(ctx); err != nil {
		return err
	}

	mux := http.NewServeMux()
	platform.MountHealth(mux,
		platform.Check{Name: "postgres", Fn: pool.Ping},
		platform.Check{Name: "valkey", Fn: limiter.Ready},
	)
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	log.Info("starting", slog.Any("config", cfg))
	serveErr := platform.Serve(ctx, srv, log, 10*time.Second)

	// Let running sends finish (bounded by JOB_TIMEOUT); unfinished jobs are
	// rescued by another worker after RESCUE_STUCK_AFTER.
	stopCtx, cancel := context.WithTimeout(context.Background(), cfg.Delivery.JobTimeout+5*time.Second)
	defer cancel()
	return errors.Join(serveErr, rc.Stop(stopCtx))
}
