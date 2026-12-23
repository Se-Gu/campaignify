// Command setup is the one-shot job that runs before the other services:
// it applies the migrations (ours, then River's), then seeds the database
// deterministically. Both steps are idempotent, so it is safe on every
// `docker compose up`: a re-run inserts nothing and only moves the seeded
// events forward by the time since the first run (seed.Run). It exits 0 on success and 1 on any failure.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/seed"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := platform.Load("")
	if err != nil {
		platform.NewLogger(os.Stderr, slog.LevelInfo, "setup").Error("invalid configuration", "error", err)
		return 1
	}
	log := platform.NewLogger(os.Stdout, cfg.LogLevel, "setup")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("open database", "error", err)
		return 1
	}
	defer pool.Close()

	start := time.Now()
	if err := store.Migrate(ctx, pool); err != nil {
		log.Error("migrate", "error", err)
		return 1
	}
	log.Info("migrations applied", "duration_ms", time.Since(start).Milliseconds())

	clock := platform.RealClock()
	start = time.Now()
	res, err := seed.Run(ctx, pool, cfg.Seed, clock.Now())
	if err != nil {
		log.Error("seed", "error", err)
		return 1
	}
	switch {
	case res.Skipped && res.AnchorMissing:
		log.Warn("seed skipped: the database has users this seed did not write (no anchor event); event times left as they are")
	case res.Skipped:
		log.Info("seed skipped: the database already has users; events moved forward to keep their age",
			"shifted", res.Shifted.String())
	default:
		log.Info("seeded", "users", res.Users, "events", res.Events, "seed", cfg.Seed.Seed,
			"duration_ms", time.Since(start).Milliseconds())
	}
	return 0
}
