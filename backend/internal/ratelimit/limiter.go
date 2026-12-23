// Package ratelimit paces sends to at most the configured rate per channel,
// shared by every worker process, using GCRA in Valkey with burst 1
// (architecture §6.4, D4). It also holds the channel pause set from a
// provider's Retry-After, so all workers back off together.
//
// Contract file (Wave 0): frozen after Gate 0.
package ratelimit

import (
	"context"
	"errors"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
)

// Key names, after the configured prefix (empty in production; per-test in
// tests, see testenv.Valkey).
func RateKey(prefix string, ch channel.Channel) string  { return prefix + "rl:" + string(ch) }
func PauseKey(prefix string, ch channel.Channel) string { return prefix + "pause:" + string(ch) }

// ErrUnavailable wraps every error caused by Valkey being unreachable.
// Workers fail closed on it: they stop sending rather than exceed the limit.
var ErrUnavailable = errors.New("rate limiter unavailable")

// Options configure a Limiter.
type Options struct {
	Prefix        string
	RatePerSecond int // 1..100 (platform.DeliveryConfig.RatePerSecond)
}

// Limiter is implemented in this package over Valkey; tests of other
// packages may use a fake.
type Limiter interface {
	// Wait blocks until the channel grants one send, or ctx ends. Grants
	// are evenly paced (burst 1) across all processes. It does not look at
	// the pause; callers check PausedUntil first.
	Wait(ctx context.Context, ch channel.Channel) error
	// Pause stops sends on ch until until. It only ever extends an existing
	// pause, never shortens it.
	Pause(ctx context.Context, ch channel.Channel, until time.Time) error
	// PausedUntil reports the end of the current pause on ch, if any.
	PausedUntil(ctx context.Context, ch channel.Channel) (until time.Time, paused bool, err error)
	// Ready reports whether Valkey is reachable (for /readyz).
	Ready(ctx context.Context) error
}
