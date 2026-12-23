package httpapi

import (
	"context"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// MetricsHandler serves GET /metrics in the Prometheus text format from g,
// normally the registry returned by platform.NewRegistry. Mount it with
// mux.Handle("GET /metrics", httpapi.MetricsHandler(reg)).
func MetricsHandler(g prometheus.Gatherer) http.Handler {
	return promhttp.HandlerFor(g, promhttp.HandlerOpts{})
}

// Pinger is what a Postgres pool offers (*pgxpool.Pool).
type Pinger interface {
	Ping(ctx context.Context) error
}

// ReadinessChecks are the checks behind /readyz (architecture §6.6):
// Postgres and Valkey reachable. Pass them to platform.MountHealth, which
// answers 503 naming the failed ones.
func ReadinessChecks(postgres Pinger, valkey *redis.Client) []platform.Check {
	return []platform.Check{
		{Name: "postgres", Fn: postgres.Ping},
		{Name: "valkey", Fn: func(ctx context.Context) error { return valkey.Ping(ctx).Err() }},
	}
}
