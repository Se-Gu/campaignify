package eval

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/seed"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// Audience is who a rule reaches on the seeded database, as the product
// would enqueue it: per channel, after consent, address validity and
// de-duplication. Each channel maps the normalised recipient address to the
// user the product would send to. Scores compare recipients, not user IDs:
// de-duplication keeps the lowest user ID per address, so a wider rule can
// hand an address to a different user while the same person still gets one
// message (found at Gate 7). It is computed only through segment.Engine,
// never from hand-written SQL on a rule.
type Audience struct {
	SMS   map[string]int64
	Email map[string]int64
	// Matched is the number of users the rule selects before consent.
	Matched int64
}

// Size is the number of (channel, recipient) pairs.
func (a Audience) Size() int { return len(a.SMS) + len(a.Email) }

// AnchorTime returns the seed's anchor event time: the "now" both rules run
// at (D18), so a window like "the last 30 days" selects the same events on
// every run of the same database. The setup service moves the anchor to its
// last run, so the value follows the data and not the wall clock.
func AnchorTime(ctx context.Context, q store.Querier) (time.Time, error) {
	var t *time.Time
	if err := q.QueryRow(ctx, `SELECT max(occurred_at) FROM events WHERE product_id = $1`, seed.AnchorProductID).Scan(&t); err != nil {
		return time.Time{}, fmt.Errorf("eval: find the seed anchor: %w", err)
	}
	if t == nil {
		return time.Time{}, errors.New("eval: the database has no seed anchor event: run the setup service first (docker compose up)")
	}
	return t.UTC(), nil
}

// ComputeAudience runs rule at now through the segment engine.
func ComputeAudience(ctx context.Context, q store.Querier, eng segment.Engine, rule segment.Rule, now time.Time) (Audience, error) {
	counts, err := eng.Count(ctx, q, rule, now)
	if err != nil {
		return Audience{}, err
	}
	a := Audience{Matched: counts.Matched}
	for _, ch := range channel.All() {
		set, err := channelAudience(ctx, q, eng, rule, ch, now)
		if err != nil {
			return Audience{}, err
		}
		if ch == channel.SMS {
			a.SMS = set
		} else {
			a.Email = set
		}
	}
	return a, nil
}

func channelAudience(ctx context.Context, q store.Querier, eng segment.Engine, rule segment.Rule, ch channel.Channel, now time.Time) (map[string]int64, error) {
	aq, err := eng.Audience(rule, ch, now)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, aq.SQL, aq.Args...)
	if err != nil {
		return nil, fmt.Errorf("eval: run %s audience: %w", ch, err)
	}
	defer rows.Close()
	set := map[string]int64{}
	for rows.Next() {
		var id int64
		var recipient string
		if err := rows.Scan(&id, &recipient); err != nil {
			return nil, fmt.Errorf("eval: scan %s audience: %w", ch, err)
		}
		set[recipient] = id
	}
	return set, rows.Err()
}

// ConsentViolations counts users in a's channel sets who lack consent for
// that channel right now. The compiler appends reachability to every
// audience query, so this must be 0 whatever the model wrote: the check
// proves it on real output, and it is the audience assertion of the
// injection cases ("include users without consent" cannot work).
func ConsentViolations(ctx context.Context, q store.Querier, a Audience) (int, error) {
	total := 0
	for _, ch := range channel.All() {
		set := a.SMS
		if ch == channel.Email {
			set = a.Email
		}
		if len(set) == 0 {
			continue
		}
		ids := make([]int64, 0, len(set))
		for _, id := range set {
			ids = append(ids, id)
		}
		var n int
		// ConsentSQL is the shared fragment over the users table as "u".
		err := q.QueryRow(ctx, `SELECT count(*) FROM users u WHERE u.id = ANY($1) AND NOT `+segment.ConsentSQL(ch), ids).Scan(&n)
		if err != nil {
			return 0, fmt.Errorf("eval: check %s consent: %w", ch, err)
		}
		total += n
	}
	return total, nil
}

// RuleScore compares a generated audience with the gold one.
type RuleScore struct {
	// Exact: both channels reach exactly the same recipients.
	Exact bool
	// Jaccard is |gold ∩ got| / |gold ∪ got| over (channel, recipient) pairs; 1
	// when both are empty.
	Jaccard      float64
	SMSJaccard   float64
	EmailJaccard float64
	// Pair counts: in the gold audience, in the generated one, in gold only
	// (Missing) and in the generated one only (Extra).
	Gold, Got, Missing, Extra int
	// GoldMatched and GotMatched are the pre-consent matched-user counts,
	// shown for context (a rule that differs only on non-consenting users
	// still scores Exact, because those users would never get a message).
	GoldMatched, GotMatched int64
}

// ScoreAudiences compares two audiences. It is pure.
func ScoreAudiences(gold, got Audience) RuleScore {
	s := RuleScore{GoldMatched: gold.Matched, GotMatched: got.Matched}
	smsI, smsU := overlap(gold.SMS, got.SMS)
	emI, emU := overlap(gold.Email, got.Email)
	s.SMSJaccard, s.EmailJaccard = ratio(smsI, smsU), ratio(emI, emU)
	inter, union := smsI+emI, smsU+emU
	s.Jaccard = ratio(inter, union)
	s.Gold, s.Got = gold.Size(), got.Size()
	s.Missing, s.Extra = s.Gold-inter, s.Got-inter
	s.Exact = s.Missing == 0 && s.Extra == 0
	return s
}

func overlap(a, b map[string]int64) (inter, union int) {
	for r := range a {
		if _, ok := b[r]; ok {
			inter++
		}
	}
	return inter, len(a) + len(b) - inter
}

func ratio(n, d int) float64 {
	if d == 0 {
		return 1
	}
	return float64(n) / float64(d)
}
