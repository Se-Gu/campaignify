package campaign_test

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/progress"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// toggleEngine is fakeEngine whose validity and description the test
// changes while a campaign exists: reference data that moved, or a segment
// edited after the copy was written.
type toggleEngine struct {
	fakeEngine
	invalid atomic.Bool
	text    atomic.Value // string; empty means fakeEngine's
}

func (e *toggleEngine) Validate(segment.Rule) validation.Errors {
	if e.invalid.Load() {
		return validation.Errors{{Path: "groups[0].conditions[0].attribute", Code: "unknown_attribute", Message: "no such attribute"}}
	}
	return nil
}

func (e *toggleEngine) Describe(r segment.Rule) string {
	if s, _ := e.text.Load().(string); s != "" {
		return s
	}
	return e.fakeEngine.Describe(r)
}

// failingGen is the scripted generator whose copy generation fails.
type failingGen struct {
	*fakeGen
	fail atomic.Bool
}

func (g *failingGen) GenerateContent(ctx context.Context, req generation.ContentRequest, emit func(generation.ContentEvent)) (generation.ContentResult, error) {
	if g.fail.Load() {
		return generation.ContentResult{}, &generation.Error{Kind: generation.ErrTimeout, Attempts: 1}
	}
	return g.fakeGen.GenerateContent(ctx, req, emit)
}

// serviceOver builds a second service over e's database, with its own
// engine and generator.
func serviceOver(t *testing.T, e env, gen generation.Service, seg segment.Engine) campaign.Service {
	t.Helper()
	rc, err := river.NewClient(riverpgxv5.New(e.pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := campaign.New(campaign.Deps{
		Pool: e.pool, River: rc, Generation: gen, Segments: seg, Content: content.NewEngine(nil),
		Progress: progress.New(e.pool, e.clock), Clock: e.clock, SendDeadline: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func storedCopy(t *testing.T, e env, id uuid.UUID) (sms, ruleText *string) {
	t.Helper()
	err := e.pool.QueryRow(context.Background(),
		`SELECT sms_template, content_rule_text FROM campaigns WHERE id = $1`, id).Scan(&sms, &ruleText)
	if err != nil {
		t.Fatal(err)
	}
	return sms, ruleText
}

// The content endpoint answers ErrNoValidSegment (HTTP 409) not only when
// no segment was ever saved but also when the saved rule no longer
// validates: the model is never asked to write for an audience that cannot
// be selected, and nothing is stored.
func TestGenerateContentRefusesAStoredRuleThatNoLongerValidates(t *testing.T) {
	e := newEnv(t)
	eng := &toggleEngine{fakeEngine: fakeEngine{city: "İstanbul"}}
	svc := serviceOver(t, e, e.gen, eng)
	ctx := context.Background()

	c, err := svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {}); !errors.Is(err, campaign.ErrNoValidSegment) {
		t.Fatalf("no segment at all: %v, want ErrNoValidSegment", err)
	}
	if _, err := svc.GenerateSegment(ctx, c.ID); err != nil {
		t.Fatal(err)
	}

	eng.invalid.Store(true)
	if _, err := svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {}); !errors.Is(err, campaign.ErrNoValidSegment) {
		t.Fatalf("invalid stored rule: %v, want ErrNoValidSegment", err)
	}
	if n := len(e.gen.requests); n != 0 {
		t.Errorf("the generator was called %d times for a campaign without a valid segment", n)
	}
	got, err := svc.Get(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != nil || got.Status != campaign.StatusDraft || got.Version != 2 {
		t.Errorf("campaign changed by a refused generation: %+v", got)
	}

	// Not sticky: once the rule validates again, copy is generated.
	eng.invalid.Store(false)
	got, err = svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {})
	if err != nil || got.Content == nil || got.Status != campaign.StatusReady {
		t.Fatalf("after the rule validates again: %+v, %v", got, err)
	}
}

// content_rule_text is the rule_text the copy was written for, so a later
// segment change shows as stale copy; and a failed generation changes
// nothing, not the old copy and not the version.
func TestGenerateContentStoresRuleTextAndKeepsOldCopyOnFailure(t *testing.T) {
	e := newEnv(t)
	eng := &toggleEngine{fakeEngine: fakeEngine{city: "İstanbul"}}
	gen := &failingGen{fakeGen: e.gen}
	svc := serviceOver(t, e, gen, eng)
	ctx := context.Background()

	eng.text.Store("Segment A")
	c, err := svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GenerateSegment(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if sms, rt := storedCopy(t, e, c.ID); sms != nil || rt != nil {
		t.Fatalf("copy before generation: %v, %v", sms, rt)
	}

	// A failure before any copy exists stores nothing.
	gen.fail.Store(true)
	_, err = svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {})
	var gerr *generation.Error
	if !errors.As(err, &gerr) || gerr.Kind != generation.ErrTimeout {
		t.Fatalf("failed generation: %v, want a generation timeout", err)
	}
	if sms, rt := storedCopy(t, e, c.ID); sms != nil || rt != nil {
		t.Errorf("a failed generation stored %v, %v", sms, rt)
	}

	gen.fail.Store(false)
	c, err = svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if sms, rt := storedCopy(t, e, c.ID); sms == nil || *sms != e.gen.copy.SMS || rt == nil || *rt != "Segment A" {
		t.Fatalf("stored copy %v, rule text %v; want the copy and %q", sms, rt, "Segment A")
	}
	if c.ContentRuleText != "Segment A" || c.CopyIsStale() {
		t.Errorf("campaign: rule text %q, stale %v", c.ContentRuleText, c.CopyIsStale())
	}

	// A new segment leaves the copy as it was, marked as written for A.
	eng.text.Store("Segment B")
	c, err = svc.GenerateSegment(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !c.CopyIsStale() || c.ContentRuleText != "Segment A" || c.Segment.RuleText != "Segment B" {
		t.Errorf("after a new segment: stale %v, content rule text %q, segment rule text %q", c.CopyIsStale(), c.ContentRuleText, c.Segment.RuleText)
	}

	// A failed regeneration keeps the copy, its rule text and the version.
	version := c.Version
	gen.fail.Store(true)
	if _, err := svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {}); !errors.As(err, &gerr) {
		t.Fatalf("failed regeneration: %v", err)
	}
	got, err := svc.Get(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != version || got.Content == nil || *got.Content != e.gen.copy || got.ContentRuleText != "Segment A" {
		t.Errorf("after a failed regeneration: %+v", got)
	}

	// Regenerating for segment B records B.
	gen.fail.Store(false)
	got, err = svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if got.ContentRuleText != "Segment B" || got.CopyIsStale() || got.Version != version+1 {
		t.Errorf("after regenerating: rule text %q, stale %v, version %d", got.ContentRuleText, got.CopyIsStale(), got.Version)
	}
}

// The placeholder lengths handed to the generator come from the real
// segment engine, in code points (never bytes) and over the audience that
// can actually be reached: seedUsers has İstanbul users 1 to 5, of whom
// only 1 and 5 (and 4, a duplicate of 1 that never gets a message) can be
// reached. Users 2 and 3, who cannot, have the longest first name (six
// letters) and must not count.
func TestGenerateContentPassesRealPlaceholderLengths(t *testing.T) {
	e := newEnv(t)
	svc := serviceOver(t, e, e.gen, segment.NewEngine())
	ctx := context.Background()

	c, err := svc.Create(ctx, brief)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GenerateSegment(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GenerateContent(ctx, c.ID, func(generation.ContentEvent) {}); err != nil {
		t.Fatal(err)
	}
	if len(e.gen.requests) != 1 {
		t.Fatalf("%d content requests, want 1", len(e.gen.requests))
	}
	// Ayşe 4, Elif 4 (Ali 3); Yılmaz 6, Şahin 5 (Çelik 5); "İstanbul" is
	// 8 code points in 9 bytes.
	want := content.PlaceholderLengths{"first_name": 4, "last_name": 6, "city": 8}
	if got := e.gen.requests[0].Lengths; !reflect.DeepEqual(got, want) {
		t.Errorf("placeholder lengths = %v, want %v", got, want)
	}
	// The composer's counters get the same numbers on every read (D20).
	got, err := svc.Get(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Segment.PlaceholderLengths, want) {
		t.Errorf("Get placeholder lengths = %v, want %v", got.Segment.PlaceholderLengths, want)
	}
}
