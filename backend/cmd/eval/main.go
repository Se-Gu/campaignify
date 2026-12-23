// Command eval measures rule and copy quality (architecture §7.6, D10). It
// runs every case in evals/cases through the real generation path, with the
// LLM the environment selects (the mock when ANTHROPIC_API_KEY is empty,
// Anthropic otherwise, like cmd/api), grades the results against the seeded
// database, prints a summary and writes evals/reports/<date>-<provider>-<model>.md.
//
// Scores are measurements: the exit status is non-zero only when the harness
// breaks (bad case file, no seeded database, failed recording) or the API
// itself failed for some case (the report is still written, so an outage
// cannot pass as a low score).
//
// Flags:
//
//	-cases DIR     case files (default evals/cases, or EVAL_CASES)
//	-reports DIR   where the report goes (default evals/reports, or EVAL_REPORTS)
//	-only A,B      run only these case IDs or categories
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/eval"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/prompts"
)

const service = "eval"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "eval:", err)
		os.Exit(1)
	}
}

func run() error {
	casesDir := flag.String("cases", envOr("EVAL_CASES", "evals/cases"), "directory of case files")
	reportsDir := flag.String("reports", envOr("EVAL_REPORTS", "evals/reports"), "directory for the report")
	only := flag.String("only", "", "comma-separated case IDs or categories to run")
	flag.Parse()

	cfg, err := platform.Load(":0")
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	// The mock's pacing exists for the streaming demo; an eval has no screen.
	cfg.LLM.MockChunkDelay = 0

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	var filter []string
	if *only != "" {
		filter = strings.Split(*only, ",")
	}
	cases, err := eval.LoadCases(*casesDir)
	if err != nil {
		return err
	}
	if cases = eval.Filter(cases, filter); len(cases) == 0 {
		return fmt.Errorf("no case matches -only %q", *only)
	}

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	anchor, err := eval.AnchorTime(ctx, pool)
	if err != nil {
		return err
	}

	clock := platform.RealClock()
	client, err := llm.New(cfg.LLM, clock)
	if err != nil {
		return err
	}
	// The same engines cmd/api builds, except for the URL allowlist: the eval
	// grades "no links in the copy" the same way whatever the environment
	// allows, so reports stay comparable.
	segments := segment.NewEngine()
	contents := content.NewEngine(nil)
	gen := generation.New(generation.Config{
		LLM:      client,
		Segments: segments,
		Content:  contents,
		DB:       pool,
		Clock:    clock,
		Log:      platform.NewLogger(os.Stderr, cfg.LogLevel, service),
		Timeout:  cfg.LLM.Timeout,
	})
	h := &eval.Harness{DB: pool, Gen: gen, Segments: segments, Content: contents, Clock: clock, Now: anchor}

	fmt.Printf("running %d cases with provider %s, model %s\n", len(cases), cfg.LLM.Provider, client.Model())
	results, err := h.Run(ctx, cases)
	if err != nil {
		return err
	}

	report := eval.Report{
		Command:  strings.Join(os.Args, " "),
		Provider: cfg.LLM.Provider,
		Model:    client.Model(),
		Endpoint: endpoint(cfg.LLM),
		Prompts:  []string{prompts.SegmentVersion, prompts.ContentVersion},
		Date:     clock.Now(),
		Anchor:   anchor,
		Results:  results,
	}
	fmt.Print(report.Summary())

	if err := os.MkdirAll(*reportsDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(*reportsDir, report.FileName())
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := report.WriteMarkdown(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	slog.Info("report written", "path", path)

	if n := eval.UpstreamFailures(results); n > 0 {
		return fmt.Errorf("%d generation(s) failed because the API failed (not low scores): see %s", n, path)
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// endpoint names the host the model is called through, for the report.
func endpoint(c platform.LLMConfig) string {
	if c.Provider != platform.LLMProviderAnthropic {
		return ""
	}
	if c.BaseURL == "" {
		return "api.anthropic.com"
	}
	if u, err := url.Parse(c.BaseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return c.BaseURL
}
