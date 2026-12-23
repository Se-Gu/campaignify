// Command mockprovider serves the mock SMS/email provider (architecture §8)
// with /healthz and /readyz on HTTP_ADDR (default :8090).
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/mockprovider"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

const (
	service     = "mockprovider"
	defaultAddr = ":8090"
)

func main() {
	cfg, err := platform.Load(defaultAddr)
	if err != nil {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", service).Error("invalid configuration", slog.Any("err", err))
		os.Exit(1)
	}
	log := platform.NewLogger(os.Stdout, cfg.LogLevel, service)

	faults := mockprovider.FaultConfigFrom(cfg.MockProvider)
	provider := mockprovider.New(faults, platform.RealClock())

	mux := http.NewServeMux()
	platform.MountHealth(mux)
	mux.Handle("/", provider)

	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	log.Info("starting", slog.Any("faults", faults))
	if err := platform.Serve(ctx, srv, log, 10*time.Second); err != nil {
		log.Error("server failed", slog.Any("err", err))
		os.Exit(1)
	}
	log.Info("stopped")
}
