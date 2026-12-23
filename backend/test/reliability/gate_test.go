package reliability

import (
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/delivery"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/ratelimit"
)

// depsInput is everything a worker needs except the shared limiter.
type depsInput struct {
	pool        *pgxpool.Pool
	httpClient  *http.Client
	providerURL string
	log         *slog.Logger
	metrics     *platform.Metrics
}

// newDeps is the only place in this suite that builds delivery.Deps.
func newDeps(in depsInput, lim ratelimit.Limiter) delivery.Deps {
	return delivery.Deps{
		Pool:        in.pool,
		HTTP:        in.httpClient,
		ProviderURL: in.providerURL,
		Content:     content.NewEngine(nil),
		Clock:       platform.RealClock(),
		Log:         in.log,
		Metrics:     in.metrics,
		Limiter:     lim,
	}
}
