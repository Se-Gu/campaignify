package ratelimit_test

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/ratelimit"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

const testRate = 95 // the deployment default

func newLimiter(t *testing.T, rdb *redis.Client, prefix string, rate int) ratelimit.Limiter {
	t.Helper()
	l, err := ratelimit.New(rdb, ratelimit.Options{Prefix: prefix, RatePerSecond: rate})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return l
}

// maxInWindow returns the largest number of grants inside any sliding
// one-second window (every window starting at a grant, not per-second buckets).
func maxInWindow(ts []time.Time) int {
	sort.Slice(ts, func(i, j int) bool { return ts[i].Before(ts[j]) })
	best, lo := 0, 0
	for hi := range ts {
		for ts[hi].Sub(ts[lo]) >= time.Second {
			lo++
		}
		if n := hi - lo + 1; n > best {
			best = n
		}
	}
	return best
}

// Three Limiter instances (as three worker processes) share one budget per
// channel: never more than 100 grants in any sliding second, the two channels
// do not share a budget, and the limiter does not starve callers.
func TestWaitSharedAcrossInstancesNeverExceedsCeiling(t *testing.T) {
	rdb, prefix := testenv.Valkey(t)
	instances := []ratelimit.Limiter{
		newLimiter(t, rdb, prefix, testRate),
		newLimiter(t, rdb, prefix, testRate),
		newLimiter(t, rdb, prefix, testRate),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	grants := map[channel.Channel][]time.Time{}
	var wg sync.WaitGroup
	for _, ch := range channel.All() {
		for _, l := range instances {
			for g := 0; g < 8; g++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						if err := l.Wait(ctx, ch); err != nil {
							if ctx.Err() == nil {
								t.Errorf("Wait(%s): %v", ch, err)
							}
							return
						}
						now := time.Now()
						mu.Lock()
						grants[ch] = append(grants[ch], now)
						mu.Unlock()
					}
				}()
			}
		}
	}
	wg.Wait()

	for _, ch := range channel.All() {
		ts := grants[ch]
		if got := maxInWindow(ts); got > 100 {
			t.Errorf("%s: %d grants inside one second, ceiling is 100", ch, got)
		}
		// 2.5 s at 95/s is about 237. If the channels shared one budget each
		// would see about 118; if Wait starved, far fewer.
		if len(ts) < 150 {
			t.Errorf("%s: only %d grants in 2.5s at %d/s; limiter starves or channels share a budget", ch, len(ts), testRate)
		}
		if len(ts) > 250 {
			t.Errorf("%s: %d grants in 2.5s at %d/s: more than the pacing allows", ch, len(ts), testRate)
		}
		t.Logf("%s: %d grants, max %d in a sliding second", ch, len(ts), maxInWindow(ts))
	}
}

// Wait sleeps for the pacing interval instead of returning early: at 10/s,
// sequential grants are about 100 ms apart.
func TestWaitPacesGrants(t *testing.T) {
	rdb, prefix := testenv.Valkey(t)
	l := newLimiter(t, rdb, prefix, 10)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := l.Wait(ctx, channel.SMS); err != nil { // first grant is immediate
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 5; i++ {
		if err := l.Wait(ctx, channel.SMS); err != nil {
			t.Fatal(err)
		}
	}
	// 5 further grants need at least 5 intervals of 100 ms (minus slack).
	if el := time.Since(start); el < 400*time.Millisecond {
		t.Errorf("5 grants at 10/s took %v, want >= ~500ms", el)
	}
}

func TestWaitReturnsWhenContextEnds(t *testing.T) {
	rdb, prefix := testenv.Valkey(t)
	l := newLimiter(t, rdb, prefix, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := l.Wait(ctx, channel.SMS); err != nil { // uses the single token
		t.Fatal(err)
	}
	short, cancelShort := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelShort()
	start := time.Now()
	err := l.Wait(short, channel.SMS) // next grant is ~1s away
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v, want context.DeadlineExceeded", err)
	}
	if errors.Is(err, ratelimit.ErrUnavailable) {
		t.Errorf("a caller's deadline must not look like Valkey being down: %v", err)
	}
	if el := time.Since(start); el > 900*time.Millisecond {
		t.Errorf("Wait took %v to notice its context ended", el)
	}
}

func TestNewValidatesOptions(t *testing.T) {
	rdb, prefix := testenv.Valkey(t)
	for _, rate := range []int{-1, 0, 101, 1000} {
		if _, err := ratelimit.New(rdb, ratelimit.Options{Prefix: prefix, RatePerSecond: rate}); err == nil {
			t.Errorf("RatePerSecond %d accepted, want an error", rate)
		}
	}
	for _, rate := range []int{1, 95, 100} {
		if _, err := ratelimit.New(rdb, ratelimit.Options{Prefix: prefix, RatePerSecond: rate}); err != nil {
			t.Errorf("RatePerSecond %d rejected: %v", rate, err)
		}
	}
	if _, err := ratelimit.New(nil, ratelimit.Options{RatePerSecond: 50}); err == nil {
		t.Error("nil client accepted")
	}
}

// A pause set through one instance is seen by another, only ever extends,
// is per channel, and expires on its own (the key is gone, not just ignored).
func TestPauseSharedExtendOnlyAndExpires(t *testing.T) {
	rdb, prefix := testenv.Valkey(t)
	a := newLimiter(t, rdb, prefix, testRate)
	b := newLimiter(t, rdb, prefix, testRate)
	ctx := context.Background()

	if _, paused, err := b.PausedUntil(ctx, channel.SMS); err != nil || paused {
		t.Fatalf("fresh: paused=%v err=%v, want not paused", paused, err)
	}

	first := time.Now().Add(1500 * time.Millisecond)
	if err := a.Pause(ctx, channel.SMS, first); err != nil {
		t.Fatal(err)
	}
	got, paused, err := b.PausedUntil(ctx, channel.SMS)
	if err != nil || !paused || got.UnixMilli() != first.UnixMilli() {
		t.Fatalf("b sees (%v, %v, %v), want paused until %v", got, paused, err, first)
	}
	if _, paused, _ := b.PausedUntil(ctx, channel.Email); paused {
		t.Error("pausing sms paused email")
	}

	// A shorter pause, from either instance, changes nothing.
	if err := b.Pause(ctx, channel.SMS, time.Now().Add(300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := a.PausedUntil(ctx, channel.SMS); got.UnixMilli() != first.UnixMilli() {
		t.Errorf("a shorter pause moved the end to %v, want %v", got, first)
	}

	// A longer one extends it.
	longer := time.Now().Add(2500 * time.Millisecond)
	if err := b.Pause(ctx, channel.SMS, longer); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := a.PausedUntil(ctx, channel.SMS); got.UnixMilli() != longer.UnixMilli() {
		t.Errorf("extension: end is %v, want %v", got, longer)
	}

	// A pause that is already over is a no-op, and never creates a key.
	if err := a.Pause(ctx, channel.Email, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, paused, _ := a.PausedUntil(ctx, channel.Email); paused {
		t.Error("a pause in the past paused the channel")
	}

	// Expiry: poll for the end instead of sleeping a fixed time.
	deadline := time.Now().Add(6 * time.Second)
	for {
		n, err := rdb.Exists(ctx, ratelimit.PauseKey(prefix, channel.SMS)).Result()
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pause key still present long after its end: no expiry")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, paused, _ := b.PausedUntil(ctx, channel.SMS); paused {
		t.Error("still paused after the key expired")
	}
}

// Many concurrent Pause calls with different ends leave the maximum.
func TestPauseConcurrentKeepsMaximum(t *testing.T) {
	rdb, prefix := testenv.Valkey(t)
	ctx := context.Background()
	base := time.Now().Add(5 * time.Second)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		l := newLimiter(t, rdb, prefix, testRate)
		until := base.Add(time.Duration(i) * 10 * time.Millisecond)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Pause(ctx, channel.SMS, until); err != nil {
				t.Errorf("Pause: %v", err)
			}
		}()
	}
	wg.Wait()
	want := base.Add(39 * 10 * time.Millisecond)
	got, paused, err := newLimiter(t, rdb, prefix, testRate).PausedUntil(ctx, channel.SMS)
	if err != nil || !paused || got.UnixMilli() != want.UnixMilli() {
		t.Fatalf("PausedUntil = (%v, %v, %v), want the largest end %v", got, paused, err, want)
	}
}

func TestReadyAgainstRealValkey(t *testing.T) {
	rdb, prefix := testenv.Valkey(t)
	if err := newLimiter(t, rdb, prefix, testRate).Ready(context.Background()); err != nil {
		t.Fatalf("Ready: %v", err)
	}
}

// With Valkey unreachable every method returns an error wrapping
// ErrUnavailable, and Wait never grants.
func TestValkeyUnreachableFailsClosed(t *testing.T) {
	dead := redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1", // nothing listens here
		DialTimeout: 300 * time.Millisecond,
		MaxRetries:  -1,
	})
	t.Cleanup(func() { _ = dead.Close() })
	l := newLimiter(t, dead, "t:dead:", testRate)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := l.Wait(ctx, channel.SMS); !errors.Is(err, ratelimit.ErrUnavailable) {
		t.Errorf("Wait = %v, want ErrUnavailable (and no grant)", err)
	}
	if err := l.Pause(ctx, channel.SMS, time.Now().Add(time.Minute)); !errors.Is(err, ratelimit.ErrUnavailable) {
		t.Errorf("Pause = %v, want ErrUnavailable", err)
	}
	if _, paused, err := l.PausedUntil(ctx, channel.SMS); !errors.Is(err, ratelimit.ErrUnavailable) || paused {
		t.Errorf("PausedUntil = paused %v, err %v, want ErrUnavailable and not paused", paused, err)
	}
	if err := l.Ready(ctx); !errors.Is(err, ratelimit.ErrUnavailable) {
		t.Errorf("Ready = %v, want ErrUnavailable", err)
	}
}
