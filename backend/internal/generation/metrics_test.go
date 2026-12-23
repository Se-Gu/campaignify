package generation_test

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

func newMetered(t *testing.T, steps ...llm.Step) (*platform.Metrics, *generation.Generator) {
	t.Helper()
	clock := platform.NewFakeClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	mock := llm.NewMock(clock, 0)
	mock.Script(steps...)
	m := platform.NewMetrics(prometheus.NewRegistry())
	g := generation.New(generation.Config{
		LLM: mock, Segments: segment.NewEngine(), Content: content.NewEngine(nil),
		DB: testenv.DB(t), Clock: clock, Metrics: m,
	})
	return m, g
}

func requests(m *platform.Metrics, kind, outcome string) float64 {
	return testutil.ToFloat64(m.LLMRequests.WithLabelValues(kind, outcome))
}

func failures(m *platform.Metrics, kind, rule string) float64 {
	return testutil.ToFloat64(m.LLMValidationFailures.WithLabelValues(kind, rule))
}

// One invalid attempt then a valid one: two requests (one invalid, one ok)
// and one validation failure per error code of the invalid output.
func TestSegmentMetricsAfterARepair(t *testing.T) {
	m, g := newMetered(t, llm.Step{Text: unknownCity})
	if res, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief}); err != nil || res.Attempts != 2 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if got := requests(m, "segment", platform.LLMOutcomeInvalid); got != 1 {
		t.Errorf("segment invalid requests = %v, want 1", got)
	}
	if got := requests(m, "segment", platform.LLMOutcomeOK); got != 1 {
		t.Errorf("segment ok requests = %v, want 1", got)
	}
	_, want := segment.NewEngine().Decode([]byte(unknownCity))
	if len(want) == 0 {
		t.Fatal("the fixture should be invalid")
	}
	perCode := map[string]float64{}
	for _, e := range want {
		perCode[e.Code]++
	}
	for code, n := range perCode {
		if got := failures(m, "segment", code); got != n {
			t.Errorf("segment validation failures for %q = %v, want %v", code, got, n)
		}
	}
	if got := requests(m, "content", platform.LLMOutcomeOK); got != 0 {
		t.Errorf("a segment generation counted %v content requests", got)
	}
}

func TestContentMetricsAfterARepair(t *testing.T) {
	m, g := newMetered(t, llm.Step{Text: tooLongSMS})
	emit, _ := collect()
	if res, err := g.GenerateContent(context.Background(), contentRequest(), emit); err != nil || res.Attempts != 2 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if got := requests(m, "content", platform.LLMOutcomeInvalid); got != 1 {
		t.Errorf("content invalid requests = %v, want 1", got)
	}
	if got := requests(m, "content", platform.LLMOutcomeOK); got != 1 {
		t.Errorf("content ok requests = %v, want 1", got)
	}
	_, want := content.NewEngine(nil).Decode([]byte(tooLongSMS), contentLengths)
	if len(want) == 0 {
		t.Fatal("the fixture should be invalid")
	}
	for _, e := range want {
		if got := failures(m, "content", e.Code); got < 1 {
			t.Errorf("content validation failures for %q = %v, want at least 1", e.Code, got)
		}
	}
}

// A stop or a timeout is its own outcome and never a validation failure.
func TestMetricsCountStopsAndTimeouts(t *testing.T) {
	for _, tc := range []struct {
		fault   llm.Fault
		outcome string
	}{
		{llm.FaultRefusal, platform.LLMOutcomeRefusal},
		{llm.FaultMaxTokens, platform.LLMOutcomeMaxTokens},
		{llm.FaultTimeout, platform.LLMOutcomeError},
	} {
		t.Run(string(tc.fault), func(t *testing.T) {
			m, g := newMetered(t, llm.Step{Fault: tc.fault})
			if _, err := g.GenerateSegment(context.Background(), generation.SegmentRequest{Brief: brief}); err == nil {
				t.Fatal("want an error")
			}
			if got := requests(m, "segment", tc.outcome); got != 1 {
				t.Errorf("segment %s requests = %v, want 1", tc.outcome, got)
			}
			if n := testutil.CollectAndCount(m.LLMValidationFailures); n != 0 {
				t.Errorf("%d validation failure series after a %s", n, tc.fault)
			}

			m, g = newMetered(t, llm.Step{Fault: tc.fault})
			emit, _ := collect()
			if _, err := g.GenerateContent(context.Background(), contentRequest(), emit); err == nil {
				t.Fatal("want an error")
			}
			if got := requests(m, "content", tc.outcome); got != 1 {
				t.Errorf("content %s requests = %v, want 1", tc.outcome, got)
			}
		})
	}
}
