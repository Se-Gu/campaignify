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

// newDeps is the only place in this suite that touches delivery.Deps.Limiter.
//
// GATE: delivery.Deps gains a `Limiter ratelimit.Limiter` field in W5-delivery,
// which is not on this branch. At the gate, add the single line
//
//	Limiter: lim,
//
// to the literal below (at the GATE comment). Until then lim is unused and the
// workers run without a rate limit, so the peak-rate test is red by design.
func newDeps(in depsInput, lim ratelimit.Limiter) delivery.Deps {
	return delivery.Deps{
		Pool:        in.pool,
		HTTP:        in.httpClient,
		ProviderURL: in.providerURL,
		Content:     content.NewEngine(nil),
		Clock:       platform.RealClock(),
		Log:         in.log,
		Metrics:     in.metrics,
		// GATE: add `Limiter: lim,` on the next line.
	}
}
