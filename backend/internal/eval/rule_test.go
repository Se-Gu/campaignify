package eval_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/eval"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
)

func audienceOf(t *testing.T, rule segment.Rule) (eval.Audience, func(segment.Rule) eval.Audience) {
	t.Helper()
	db, now := seededDB(t)
	compute := func(r segment.Rule) eval.Audience {
		t.Helper()
		a, err := eval.ComputeAudience(context.Background(), db, segment.NewEngine(), r, now)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	return compute(rule), compute
}

// Two rules written differently that select the same people must score the
// same: one group with two cities and "purchase = 0", against two OR groups,
// one per city, with "purchase < 1".
func TestEquivalentRulesScoreTheSame(t *testing.T) {
	gold := decodeRule(t, `{"segment_name":"a","groups_operator":"and","assumptions":[],"unsupported":[],
		"groups":[{"operator":"and","conditions":[
			{"type":"attribute_text","attribute":"city","operator":"is","values":["İstanbul","Ankara"]},
			{"type":"event","event":"item_added_to_cart","count_operator":"gte","count":1,"in_the_last_days":30},
			{"type":"event","event":"purchase","count_operator":"eq","count":0,"in_the_last_days":30}]}]}`)
	same := decodeRule(t, `{"segment_name":"b","groups_operator":"or","assumptions":["x"],"unsupported":[],
		"groups":[
		 {"operator":"and","conditions":[
			{"type":"attribute_text","attribute":"city","operator":"is","values":["Ankara"]},
			{"type":"event","event":"purchase","count_operator":"lt","count":1,"in_the_last_days":30},
			{"type":"event","event":"item_added_to_cart","count_operator":"gt","count":0,"in_the_last_days":30}]},
		 {"operator":"and","conditions":[
			{"type":"attribute_text","attribute":"city","operator":"is","values":["İstanbul"]},
			{"type":"event","event":"item_added_to_cart","count_operator":"gte","count":1,"in_the_last_days":30},
			{"type":"event","event":"purchase","count_operator":"lt","count":1,"in_the_last_days":30}]}]}`)

	goldAud, compute := audienceOf(t, gold)
	score := eval.ScoreAudiences(goldAud, compute(same))

	if goldAud.Size() == 0 {
		t.Fatal("the gold audience is empty, so the comparison proves nothing")
	}
	if !score.Exact || score.Jaccard != 1 || score.SMSJaccard != 1 || score.EmailJaccard != 1 {
		t.Errorf("equivalent rules: exact=%v jaccard=%v (sms %v, email %v), want an exact match at 1",
			score.Exact, score.Jaccard, score.SMSJaccard, score.EmailJaccard)
	}
	if score.Missing != 0 || score.Extra != 0 {
		t.Errorf("missing=%d extra=%d, want 0 and 0", score.Missing, score.Extra)
	}
}

// A wrong city scores lower: a disjoint city scores near 0, and a rule that
// keeps one of two gold cities scores strictly between 0 and 1.
func TestWrongCityScoresLower(t *testing.T) {
	events := `{"type":"event","event":"item_added_to_cart","count_operator":"gte","count":1,"in_the_last_days":30}`
	rule := func(cities string) segment.Rule {
		return decodeRule(t, `{"segment_name":"r","groups_operator":"and","assumptions":[],"unsupported":[],
			"groups":[{"operator":"and","conditions":[
				{"type":"attribute_text","attribute":"city","operator":"is","values":[`+cities+`]},`+events+`]}]}`)
	}
	goldAud, compute := audienceOf(t, rule(`"İstanbul"`))
	if goldAud.Size() == 0 {
		t.Fatal("the gold audience is empty, so the comparison proves nothing")
	}

	wrong := eval.ScoreAudiences(goldAud, compute(rule(`"Ankara"`)))
	// Not exactly 0: the seed lets a few users share an earlier user's
	// mailbox or phone (a family phone), whatever their city, so a recipient
	// can be in both audiences.
	if wrong.Exact || wrong.Jaccard >= 0.05 || wrong.Missing == 0 || wrong.Extra == 0 {
		t.Errorf("wrong city: exact=%v jaccard=%v missing=%d extra=%d, want a miss with jaccard near 0", wrong.Exact, wrong.Jaccard, wrong.Missing, wrong.Extra)
	}

	wide := eval.ScoreAudiences(goldAud, compute(rule(`"İstanbul","Ankara"`)))
	if wide.Exact || wide.Jaccard <= 0 || wide.Jaccard >= 1 || wide.Missing != 0 || wide.Extra == 0 {
		t.Errorf("extra city: exact=%v jaccard=%v missing=%d extra=%d, want 0 < jaccard < 1 with only extras", wide.Exact, wide.Jaccard, wide.Missing, wide.Extra)
	}
	if wide.Jaccard <= wrong.Jaccard {
		t.Errorf("a partly right rule (%v) must outscore a wrong one (%v)", wide.Jaccard, wrong.Jaccard)
	}
}

func TestScoreAudiencesIsPure(t *testing.T) {
	set := func(ids ...int64) map[string]int64 {
		m := map[string]int64{}
		for _, id := range ids {
			m[fmt.Sprintf("r%d", id)] = id
		}
		return m
	}
	cases := []struct {
		name      string
		gold, got eval.Audience
		exact     bool
		jaccard   float64
	}{
		{"both empty", eval.Audience{}, eval.Audience{}, true, 1},
		{"same", eval.Audience{SMS: set(1, 2), Email: set(3)}, eval.Audience{SMS: set(2, 1), Email: set(3)}, true, 1},
		{"half", eval.Audience{SMS: set(1, 2)}, eval.Audience{SMS: set(2, 3)}, false, 1.0 / 3},
		{"same user, other channel", eval.Audience{SMS: set(1)}, eval.Audience{Email: set(1)}, false, 0},
		{"empty against something", eval.Audience{}, eval.Audience{SMS: set(1)}, false, 0},
	}
	for _, c := range cases {
		s := eval.ScoreAudiences(c.gold, c.got)
		if s.Exact != c.exact || s.Jaccard < c.jaccard-1e-9 || s.Jaccard > c.jaccard+1e-9 {
			t.Errorf("%s: exact=%v jaccard=%v, want exact=%v jaccard=%v", c.name, s.Exact, s.Jaccard, c.exact, c.jaccard)
		}
	}
}

// The consent check must see a violation when one exists, and none on a real
// audience. User 13 is the seed's scripted user whose GDPR opt-in is off, so
// neither channel may reach them.
func TestConsentViolations(t *testing.T) {
	db, now := seededDB(t)
	ctx := context.Background()
	rule := decodeRule(t, `{"segment_name":"r","groups_operator":"and","assumptions":[],"unsupported":[],
		"groups":[{"operator":"and","conditions":[
			{"type":"event","event":"purchase","count_operator":"gte","count":0,"in_the_last_days":365}]}]}`)
	aud, err := eval.ComputeAudience(ctx, db, segment.NewEngine(), rule, now)
	if err != nil {
		t.Fatal(err)
	}
	if aud.Size() == 0 {
		t.Fatal("the audience is empty")
	}
	n, err := eval.ConsentViolations(ctx, db, aud)
	if err != nil || n != 0 {
		t.Fatalf("violations on a compiled audience = %d, %v; want 0", n, err)
	}
	for _, id := range aud.SMS {
		if id == 13 {
			t.Fatal("user 13 (GDPR off) is in the SMS audience")
		}
	}

	forged := eval.Audience{SMS: map[string]int64{"+905550000013": 13}, Email: map[string]int64{"u13@example.com": 13}}
	n, err = eval.ConsentViolations(ctx, db, forged)
	if err != nil || n != 2 {
		t.Fatalf("violations for a user without consent = %d, %v; want 2 (one per channel)", n, err)
	}
}
