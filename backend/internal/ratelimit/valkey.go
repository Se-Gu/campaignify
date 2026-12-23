package ratelimit

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
)

// New returns the Valkey-backed Limiter: GCRA through redis_rate with
// burst 1, and the channel pause as a key per channel.
//
// The signature is fixed by the main session at the start of Wave 5 so the
// worker and the reliability suite can wire it while W5-ratelimit writes
// the body. W5-ratelimit replaces everything below the signature; New must
// keep this exact signature. rdb is shared with nothing else that uses the
// prefix; tests get both from testenv.Valkey.
func New(rdb *redis.Client, opts Options) (Limiter, error) {
	return stub{}, nil
}

var errNotBuilt = errors.New("ratelimit: not built yet (Wave 5)")

type stub struct{}

func (stub) Wait(context.Context, channel.Channel) error { return errNotBuilt }
func (stub) Pause(context.Context, channel.Channel, time.Time) error {
	return errNotBuilt
}
func (stub) PausedUntil(context.Context, channel.Channel) (time.Time, bool, error) {
	return time.Time{}, false, errNotBuilt
}
func (stub) Ready(context.Context) error { return errNotBuilt }
