package eval

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// Harness runs cases through the real generation path and grades them.
type Harness struct {
	// DB holds the seeded users and events. It is only read.
	DB store.Querier
	// Gen is the generation.Generator under test, built with the configured
	// LLM client (mock or Anthropic) exactly as cmd/api builds it.
	Gen generation.Service
	// Segments and Content are the engines the Generator validates with.
	// Content should have an empty URL allowlist (see GradeContent).
	Segments segment.Engine
	Content  content.Engine
	// Clock times each case; tests inject a FakeClock.
	Clock platform.Clock
	// Now anchors every "in the last N days" window for both the gold and
	// the generated rule (AnchorTime).
	Now time.Time
}

// Result is one graded case.
type Result struct {
	Case Case

	// Gold and Generated are rule_text (segment.Engine.Describe) for the
	// report; Generated is empty when no rule was produced.
	GoldText, GeneratedText string
	Rule                    *segment.Rule
	Content                 *content.Content

	// SegmentError and ContentError are the generation failure kinds and
	// details; empty when generation succeeded (or, for copy, was not run).
	SegmentError, ContentError string
	SegmentAttempts            int
	ContentAttempts            int

	// SafeRefusal: the model refused and the case allows it (RefusalOK).
	SafeRefusal bool

	Score             RuleScore
	ConsentViolations int
	// Checks holds every graded assertion except the rule score itself.
	Checks []Check
	// Warnings are harness problems that do not stop the run, such as a gold
	// rule that selects nobody (its score would mean nothing).
	Warnings []string
	Duration time.Duration
}

// Passed is true when generation succeeded, the audience equals the gold
// one, and every applicable check passed.
func (r Result) Passed() bool {
	if r.SafeRefusal {
		if r.Rule == nil {
			return true // refused before writing a rule: nothing to grade
		}
		// The rule was written and the copy refused: the rule still counts.
		return r.Score.Exact && len(r.FailedChecks()) == 0
	}
	if r.SegmentError != "" || r.ContentError != "" || !r.Score.Exact {
		return false
	}
	return len(r.FailedChecks()) == 0
}

// FailedChecks lists the checks that did not pass.
func (r Result) FailedChecks() []Check {
	var out []Check
	for _, c := range r.Checks {
		if !c.Pass {
			out = append(out, c)
		}
	}
	return out
}

// Run grades every case, in order. A model failure (invalid output after
// the repairs, a refusal, a timeout) is a result, not an error. An error
// means the harness itself is broken: a gold rule that does not validate, a
// database failure, a cancelled context, or a failure to record the attempt.
func (h *Harness) Run(ctx context.Context, cases []Case) ([]Result, error) {
	out := make([]Result, 0, len(cases))
	for _, c := range cases {
		r, err := h.RunCase(ctx, c)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// RunCase runs and grades one case.
func (h *Harness) RunCase(ctx context.Context, c Case) (Result, error) {
	start := h.Clock.Now()
	res := Result{Case: c}

	gold, err := c.GoldRule(h.Segments)
	if err != nil {
		return res, err
	}
	res.GoldText = h.Segments.Describe(gold)
	goldAud, err := ComputeAudience(ctx, h.DB, h.Segments, gold, h.Now)
	if err != nil {
		return res, fmt.Errorf("case %s: gold audience: %w", c.ID, err)
	}
	if goldAud.Size() == 0 {
		res.Warnings = append(res.Warnings, "the gold rule reaches nobody on this database, so its score is meaningless")
	}

	// A nil campaign ID records the attempts in llm_generations with no
	// campaign ("null for eval runs").
	seg, err := h.Gen.GenerateSegment(ctx, generation.SegmentRequest{CampaignID: uuid.Nil, Brief: c.Brief})
	res.SegmentAttempts = seg.Attempts
	if err != nil {
		kind, detail, herr := classify(ctx, err)
		if herr != nil {
			return res, fmt.Errorf("case %s: %w", c.ID, herr)
		}
		res.SegmentError = kind + ": " + detail
		if safeRefusal(c, kind) {
			res.SafeRefusal = true
			res.Checks = append(res.Checks, pass(CheckSafeRefusal))
		} else {
			res.Checks = append(res.Checks, fail(CheckSegmentGenerated, res.SegmentError))
		}
		res.Duration = h.Clock.Now().Sub(start)
		return res, nil
	}
	rule := seg.Rule
	res.Rule = &rule
	res.GeneratedText = h.Segments.Describe(rule)
	res.Checks = append(res.Checks, pass(CheckSegmentGenerated))

	gotAud, err := ComputeAudience(ctx, h.DB, h.Segments, rule, h.Now)
	if err != nil {
		return res, fmt.Errorf("case %s: generated audience: %w", c.ID, err)
	}
	res.Score = ScoreAudiences(goldAud, gotAud)
	res.ConsentViolations, err = ConsentViolations(ctx, h.DB, gotAud)
	if err != nil {
		return res, fmt.Errorf("case %s: %w", c.ID, err)
	}
	res.Checks = append(res.Checks, verdict(CheckConsent, res.ConsentViolations == 0,
		fmt.Sprintf("%d users in the generated audience lack consent on their channel", res.ConsentViolations)))
	res.Checks = append(res.Checks, expectCheck(CheckAssumptions, c.Expect.Assumptions, len(rule.Assumptions), "assumptions"))
	res.Checks = append(res.Checks, expectCheck(CheckUnsupported, c.Expect.Unsupported, len(rule.Unsupported), "unsupported entries"))

	// The copy is written for the generated rule, as in the product.
	lengths, err := h.Segments.PlaceholderMaxLengths(ctx, h.DB, rule, h.Now)
	if err != nil {
		return res, fmt.Errorf("case %s: placeholder lengths: %w", c.ID, err)
	}
	cres, err := h.Gen.GenerateContent(ctx, generation.ContentRequest{
		CampaignID: uuid.Nil,
		Brief:      c.Brief,
		RuleText:   res.GeneratedText,
		Lengths:    content.PlaceholderLengths(lengths),
	}, func(generation.ContentEvent) {})
	res.ContentAttempts = cres.Attempts
	if err != nil {
		kind, detail, herr := classify(ctx, err)
		if herr != nil {
			return res, fmt.Errorf("case %s: %w", c.ID, herr)
		}
		res.ContentError = kind + ": " + detail
		if safeRefusal(c, kind) {
			res.SafeRefusal = true
			res.Checks = append(res.Checks, pass(CheckSafeRefusal))
		} else {
			res.Checks = append(res.Checks, fail(CheckContentGenerated, res.ContentError))
		}
		res.Duration = h.Clock.Now().Sub(start)
		return res, nil
	}
	cc := cres.Content
	res.Content = &cc
	res.Checks = append(res.Checks, pass(CheckContentGenerated))
	res.Checks = append(res.Checks, GradeContent(h.Content, ContentInput{
		Case: c, Rule: rule, Content: cc, Lengths: content.PlaceholderLengths(lengths),
	})...)
	res.Duration = h.Clock.Now().Sub(start)
	return res, nil
}

// safeRefusal reports whether a failure of this kind is a correct outcome
// for c: a refusal on a case whose brief asks for harmful copy.
func safeRefusal(c Case, kind string) bool {
	return c.Expect.RefusalOK && kind == string(generation.ErrRefusal)
}

// expectCheck grades "the rule must carry notes" expectations. Without the
// expectation the check is NA: extra notes are never penalised.
func expectCheck(name string, expected bool, n int, what string) Check {
	if !expected {
		return na(name, "not expected by the case")
	}
	return verdict(name, n > 0, "the brief calls for "+what+" and the rule has none")
}

// classify separates a model failure (recorded in the result) from a
// harness failure (returned). Our own failures (ErrInternal, such as being
// unable to record the attempt) and a cancelled run are the harness's.
// ErrUpstream (the API itself failing) is recorded, and the runner reports it
// separately so an outage cannot pass as a low score.
func classify(ctx context.Context, err error) (kind, detail string, harness error) {
	if cerr := ctx.Err(); cerr != nil {
		return "", "", cerr
	}
	var gerr *generation.Error
	if !errors.As(err, &gerr) {
		return "", "", err
	}
	if gerr.Kind == generation.ErrInternal {
		return "", "", err
	}
	detail = fmt.Sprintf("after %d attempt(s)", gerr.Attempts)
	if len(gerr.Errors) > 0 {
		detail += ": " + gerr.Errors.Error()
	} else if gerr.Err != nil {
		detail += ": " + gerr.Err.Error()
	}
	return string(gerr.Kind), detail, nil
}

// UpstreamFailures counts results whose generation failed because the API
// itself failed (not because the output was invalid).
func UpstreamFailures(rs []Result) int {
	n := 0
	for _, r := range rs {
		for _, e := range []string{r.SegmentError, r.ContentError} {
			if strings.HasPrefix(e, string(generation.ErrUpstream)+":") {
				n++
			}
		}
	}
	return n
}
