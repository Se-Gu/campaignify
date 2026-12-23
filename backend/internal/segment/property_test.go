package segment_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// randomRule draws a rule from the reference data: any shape, any
// attribute, value, event, operator and number in range. It may be invalid
// (a contradiction, say); callers skip those.
func randomRule(rng *rand.Rand) segment.Rule {
	pick := func(opts []segment.Option) string { return opts[rng.IntN(len(opts))].Value }
	logic := func() segment.Logic { return segment.Logic(pick(segment.LogicOptions)) }
	var textAttrs []segment.Attribute
	for _, a := range segment.Attributes() {
		if a.Type == segment.TypeAttributeText {
			textAttrs = append(textAttrs, a)
		}
	}
	r := segment.Rule{SegmentName: "random", GroupsOperator: logic(), Assumptions: []string{}, Unsupported: []string{}}
	for range 1 + rng.IntN(segment.MaxGroups) {
		g := segment.Group{Operator: logic()}
		for range 1 + rng.IntN(4) {
			switch rng.IntN(3) {
			case 0:
				a := textAttrs[rng.IntN(len(textAttrs))]
				n := 1 + rng.IntN(min(4, len(a.Values)))
				var vals []string
				for _, i := range rng.Perm(len(a.Values))[:n] {
					vals = append(vals, a.Values[i].Value)
				}
				g.Conditions = append(g.Conditions, text(a.Name, pick(segment.TextOperators), vals...))
			case 1:
				g.Conditions = append(g.Conditions, age(pick(segment.CompareOperators), 1+rng.IntN(segment.MaxAge-1)))
			default:
				e := segment.Events[rng.IntN(len(segment.Events))].Name
				count := rng.IntN(4) // small counts exercise the EXISTS / NOT EXISTS forms
				if rng.IntN(4) == 0 {
					count = rng.IntN(segment.MaxCount + 1)
				}
				g.Conditions = append(g.Conditions, ev(e, pick(segment.CompareOperators), count, segment.MinDays+rng.IntN(segment.MaxDays)))
			}
		}
		r.Groups = append(r.Groups, g)
	}
	return r
}

var (
	placeholderRE = regexp.MustCompile(`\$[0-9]+`)
	// The only literals the compiler writes besides the contract's
	// reachability fragments (removed before the check): casts, the date
	// part name and EXISTS' SELECT 1.
	fixedLiterals = regexp.MustCompile(`::int|::bigint|'year'|SELECT 1 `)
)

// checkNoValuesInSQL asserts that no value of r reaches the SQL text: every
// value travels as a bind argument. After removing the contract's fixed
// fragments and the $n placeholders, the text holds no quote, no digit and
// no text value or event name of the rule.
func checkNoValuesInSQL(t *testing.T, r segment.Rule, sql string, args []any) {
	t.Helper()
	stripped := sql
	for _, ch := range channel.All() {
		for _, frag := range []string{segment.ValidAddressSQL(ch), segment.ConsentSQL(ch), segment.RecipientSQL(ch)} {
			stripped = strings.ReplaceAll(stripped, frag, "")
		}
	}
	stripped = fixedLiterals.ReplaceAllString(placeholderRE.ReplaceAllString(stripped, "$"), "")
	if strings.ContainsAny(stripped, `'"`+"0123456789") {
		t.Fatalf("SQL text holds a literal:\n%s\nfrom rule %+v", sql, r)
	}
	for _, g := range r.Groups {
		for _, c := range g.Conditions {
			words := append([]string{c.Event}, c.Values...)
			for _, w := range words {
				// Short codes ("tr", "en") occur inside SQL words such as
				// btrim; the quote check above already rules out literals.
				if utf8.RuneCountInString(w) >= 5 && strings.Contains(sql, w) {
					t.Fatalf("SQL text contains the rule value %q:\n%s", w, sql)
				}
			}
		}
	}
	// Placeholders are exactly $1..$len(args).
	seen := map[int]bool{}
	for _, m := range placeholderRE.FindAllString(sql, -1) {
		n, _ := strconv.Atoi(m[1:])
		if n < 1 || n > len(args) {
			t.Fatalf("placeholder %s with %d args:\n%s", m, len(args), sql)
		}
		seen[n] = true
	}
	if len(seen) != len(args) {
		t.Fatalf("%d args but %d distinct placeholders:\n%s", len(args), len(seen), sql)
	}
}

func checkRule(t *testing.T, e segment.Engine, r segment.Rule) bool {
	t.Helper()
	if e.Validate(r) != nil {
		return false
	}
	for _, ch := range channel.All() {
		q, err := e.Audience(r, ch, now)
		if err != nil {
			t.Fatalf("Audience of a valid rule: %v\n%+v", err, r)
		}
		checkNoValuesInSQL(t, r, q.SQL, q.Args)
	}
	return true
}

// FuzzNoRuleValueInSQL is the property test of architecture §7.2: whatever
// valid rule the generator draws, its values only ever reach Postgres as
// bind arguments. `go test` runs the seeds; `go test -fuzz` explores.
func FuzzNoRuleValueInSQL(f *testing.F) {
	for seed := range uint64(32) {
		f.Add(seed, seed*7919)
	}
	e := segment.NewEngine()
	f.Fuzz(func(t *testing.T, s1, s2 uint64) {
		checkRule(t, e, randomRule(rand.New(rand.NewPCG(s1, s2))))
	})
}

// The same property over many fixed seeds, so a plain `go test` covers
// thousands of rules, and the generator is shown to produce mostly valid
// ones (otherwise the property would hold vacuously).
func TestNoRuleValueInSQLOverManyRules(t *testing.T) {
	e := segment.NewEngine()
	rng := rand.New(rand.NewPCG(1, 2))
	valid := 0
	const n = 3000
	for range n {
		if checkRule(t, e, randomRule(rng)) {
			valid++
		}
	}
	if valid < n/2 {
		t.Fatalf("only %d of %d random rules were valid; the property was barely exercised", valid, n)
	}
}

// No rule can select a user who has not consented on a channel. The
// dataset mixes every consent combination with every attribute and event,
// and random rules (thousands of shapes) must all keep to it, on every
// channel. Count's reachable numbers must also match the audience exactly,
// so the marketer is shown what approval would send.
func TestNoRuleSelectsAUserWithoutConsent(t *testing.T) {
	db := testenv.DB(t)
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(7, 11))
	cityList := segment.Cities
	id := int64(0)
	for _, gdpr := range []bool{false, true} {
		for _, sms := range []bool{false, true} {
			for _, email := range []bool{false, true} {
				for range 12 {
					id++
					c := cityList[rng.IntN(len(cityList))]
					bday := time.Date(1950+rng.IntN(60), time.Month(1+rng.IntN(12)), 1+rng.IntN(28), 0, 0, 0, 0, time.UTC)
					_, err := db.Exec(ctx, `INSERT INTO users
						(id, first_name, last_name, email, phone_number, city, country, language, gender, birthday, gdpr_optin, sms_optin, email_optin)
						VALUES ($1, 'U', 'V', $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
						id, fmt.Sprintf("u%d@example.com", id), fmt.Sprintf("+90555%07d", id), c.Name, c.Country,
						segment.Languages[rng.IntN(len(segment.Languages))].Value, segment.Genders[rng.IntN(len(segment.Genders))].Value,
						bday, gdpr, sms, email)
					if err != nil {
						t.Fatal(err)
					}
					for range rng.IntN(6) {
						if _, err := db.Exec(ctx, `INSERT INTO events (user_id, name, occurred_at) VALUES ($1, $2, $3)`,
							id, segment.Events[rng.IntN(len(segment.Events))].Name,
							now.Add(-time.Duration(rng.IntN(400*24))*time.Hour)); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
		}
	}

	e := segment.NewEngine()
	checked, nonEmpty := 0, 0
	for checked < 300 {
		r := randomRule(rng)
		if e.Validate(r) != nil {
			continue
		}
		checked++
		counts, err := e.Count(ctx, db, r, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range channel.All() {
			q, err := e.Audience(r, ch, now)
			if err != nil {
				t.Fatal(err)
			}
			var total, withoutConsent int64
			err = db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE NOT (`+segment.ConsentSQL(ch)+`))
				FROM (`+q.SQL+`) a JOIN users u ON u.id = a.user_id`, q.Args...).Scan(&total, &withoutConsent)
			if err != nil {
				t.Fatal(err)
			}
			if withoutConsent != 0 {
				t.Fatalf("%s: rule selected %d users without consent: %+v", ch, withoutConsent, r)
			}
			if total != counts.For(ch).Reachable {
				t.Fatalf("%s: audience has %d rows, Count says %d reachable: %+v", ch, total, counts.For(ch).Reachable, r)
			}
			if total > 0 {
				nonEmpty++
			}
			cc := counts.For(ch)
			if cc.Reachable+cc.NoConsent+cc.InvalidAddress+cc.DuplicateAddress != counts.Matched {
				t.Fatalf("%s: buckets %+v do not add up to matched %d", ch, cc, counts.Matched)
			}
		}
	}
	if nonEmpty < 50 {
		t.Fatalf("only %d non-empty audiences out of %d; the property was barely exercised", nonEmpty, 2*checked)
	}
}
