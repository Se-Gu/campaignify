package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
)

// minSleep guards Wait against a zero or negative RetryAfter on a denied
// result, which would turn the loop into a busy loop.
const minSleep = time.Millisecond

// pauseScript sets the pause key only if it would extend the stored value.
// KEYS[1] pause key; ARGV[1] end of the pause (unix ms); ARGV[2] time to
// live (ms, > 0). Compare and set run atomically inside Valkey, so two
// workers pausing at once cannot shorten each other's pause. It returns the
// value that holds afterwards.
var pauseScript = redis.NewScript(`
local cur = redis.call('GET', KEYS[1])
local want = tonumber(ARGV[1])
if cur and tonumber(cur) >= want then
  return tonumber(cur)
end
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
return want
`)

type valkeyLimiter struct {
	rdb    *redis.Client
	gcra   *redis_rate.Limiter
	limit  redis_rate.Limit
	prefix string
}

// New returns the Valkey-backed Limiter: GCRA through redis_rate with
// burst 1, and the channel pause as a key per channel. Valkey errors are
// wrapped so that errors.Is(err, ErrUnavailable) holds; callers fail closed.
//
// rdb is shared with nothing else that uses the prefix; tests get both from
// testenv.Valkey. The GCRA clock is Valkey's own (redis_rate reads TIME in
// its script), so every process shares one clock.
func New(rdb *redis.Client, opts Options) (Limiter, error) {
	if rdb == nil {
		return nil, errors.New("ratelimit: nil Valkey client")
	}
	if opts.RatePerSecond < 1 || opts.RatePerSecond > 100 {
		return nil, fmt.Errorf("ratelimit: RatePerSecond %d out of range 1..100", opts.RatePerSecond)
	}
	return &valkeyLimiter{
		rdb:  rdb,
		gcra: redis_rate.NewLimiter(rdb),
		// redis_rate.PerSecond sets Burst = Rate; burst 1 is what keeps any
		// one-second window at the provider close to the rate (§6.4).
		limit:  redis_rate.Limit{Rate: opts.RatePerSecond, Burst: 1, Period: time.Second},
		prefix: opts.Prefix,
	}, nil
}

// unavailable classifies an error from Valkey. A context that has ended is
// the caller's doing and is returned as such; anything else is treated as
// Valkey being unavailable (fail closed).
func unavailable(ctx context.Context, op string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return fmt.Errorf("%w: %s: %w", ErrUnavailable, op, err)
}

func (l *valkeyLimiter) Wait(ctx context.Context, ch channel.Channel) error {
	key := RateKey(l.prefix, ch)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := l.gcra.Allow(ctx, key, l.limit)
		if err != nil {
			return unavailable(ctx, "rate limit check", err)
		}
		if res.Allowed >= 1 {
			return nil
		}
		d := res.RetryAfter
		if d < minSleep {
			d = minSleep
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (l *valkeyLimiter) Pause(ctx context.Context, ch channel.Channel, until time.Time) error {
	ttl := time.Until(until)
	if ttl < time.Millisecond {
		return nil // already over: nothing to extend
	}
	err := pauseScript.Run(ctx, l.rdb, []string{PauseKey(l.prefix, ch)},
		until.UnixMilli(), ttl.Milliseconds()).Err()
	if err != nil {
		return unavailable(ctx, "pause", err)
	}
	return nil
}

func (l *valkeyLimiter) PausedUntil(ctx context.Context, ch channel.Channel) (time.Time, bool, error) {
	val, err := l.rdb.Get(ctx, PauseKey(l.prefix, ch)).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, unavailable(ctx, "read pause", err)
	}
	ms, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("%w: read pause: bad value %q", ErrUnavailable, val)
	}
	until := time.UnixMilli(ms)
	if !until.After(time.Now()) {
		return time.Time{}, false, nil
	}
	return until, true, nil
}

func (l *valkeyLimiter) Ready(ctx context.Context) error {
	if err := l.rdb.Ping(ctx).Err(); err != nil {
		return unavailable(ctx, "ping", err)
	}
	return nil
}
