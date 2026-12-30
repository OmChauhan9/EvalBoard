package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/review"
	"github.com/OmChauhan9/evalboard/internal/store"
	"github.com/OmChauhan9/evalboard/internal/trace"
	_ "modernc.org/sqlite"
)

func TestSaveListAndGetRunRoundTrip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "nested", "evalboard.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	started := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	runID, err := st.SaveRun(context.Background(), store.RunInput{
		SuiteName:   "code-fix",
		SuitePath:   "benchmarks/code-fix.yaml",
		Runner:      "claude",
		Effort:      "high",
		Concurrency: 4,
		Source:      "import",
		Repo:        "OmChauhan9/EvalBoard",
		CommitSHA:   "abc1234",
		StartedAt:   started,
		Duration:    2500 * time.Millisecond,
		Results: []eval.CaseResult{
			{
				CaseID: "fix-limiter",
				Output: trace.Output{
					Text:     "Patched boundary check.",
					Model:    "claude-sonnet-4-6",
					Duration: 1800 * time.Millisecond,
					Diff:     "--- a/limiter.py\n+++ b/limiter.py\n",
					Usage:    trace.Usage{InputTokens: 400, OutputTokens: 120, CostUSD: 0.005},
					Spans: []trace.Span{
						{Kind: trace.SpanLLM, Name: "claude-sonnet-4-6", Duration: 900 * time.Millisecond, Usage: trace.Usage{InputTokens: 400, OutputTokens: 120}},
						{Kind: trace.SpanTool, Name: "Edit", Start: 900 * time.Millisecond, Duration: 50 * time.Millisecond, Input: `{"file":"limiter.py"}`, Output: "ok"},
					},
				},
				Verdicts: []check.Verdict{
					{Check: "tests_pass", Pass: true},
				},
			},
			{
				CaseID: "fix-retry",
				Output: trace.Output{
					Text:     "Tried fixing.",
					Duration: 700 * time.Millisecond,
					Usage:    trace.Usage{InputTokens: 200, OutputTokens: 80, CostUSD: 0.003},
				},
				Verdicts: []check.Verdict{
					{Check: "tests_pass", Pass: false, Detail: "exit status 1: assertion failed"},
				},
			},
			{
				CaseID: "crashed",
				Err:    errors.New("cli crashed"),
			},
		},
	})
	if err != nil {
		t.Fatalf("SaveRun: %v", err)
	}
	if runID != 1 {
		t.Fatalf("runID = %d, want 1", runID)
	}

	runs, err := st.ListRuns(context.Background(), 10)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1", len(runs))
	}
	r := runs[0]
	if r.SuiteName != "code-fix" || r.Runner != "claude" || r.Model != "claude-sonnet-4-6" || r.Concurrency != 4 || r.Source != "import" || r.Repo != "OmChauhan9/EvalBoard" {
		t.Errorf("summary = %+v", r)
	}
	if r.Passed != 1 || r.Failed != 1 || r.Errored != 1 || r.Total != 3 {
		t.Errorf("counts = %d/%d/%d of %d", r.Passed, r.Failed, r.Errored, r.Total)
	}
	if r.Usage.InputTokens != 600 || r.Usage.OutputTokens != 200 {
		t.Errorf("usage = %+v", r.Usage)
	}

	detail, err := st.GetRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if len(detail.Cases) != 3 {
		t.Fatalf("got %d cases, want 3", len(detail.Cases))
	}
	c0 := detail.Cases[0]
	if c0.CaseID != "fix-limiter" || c0.Status != "PASS" || len(c0.Spans) != 2 || len(c0.Verdicts) != 1 {
		t.Errorf("case 0 = %+v", c0)
	}
	if c0.Spans[1].Name != "Edit" || c0.Spans[1].Output != "ok" {
		t.Errorf("span 1 = %+v", c0.Spans[1])
	}
	if detail.Cases[1].Verdicts[0].Pass || detail.Cases[1].Verdicts[0].Detail == "" {
		t.Errorf("case 1 verdict = %+v", detail.Cases[1].Verdicts[0])
	}
	if detail.Cases[2].Status != "ERROR" || detail.Cases[2].ErrorMsg != "cli crashed" {
		t.Errorf("case 2 = %+v", detail.Cases[2])
	}

	if _, err := st.GetRun(context.Background(), 999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing run err = %v, want ErrNotFound", err)
	}
}

func TestReviewFindingsTagsStandingsAndErrorAnalysis(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	runID, err := st.SaveRun(ctx, store.RunInput{
		SuiteName: "code-review",
		SuitePath: "benchmarks/code-review.yaml",
		Runner:    "agy",
		Model:     "gemini-4-neon",
		Effort:    "high",
		Source:    "demo",
		Duration:  2 * time.Second,
		Results: []eval.CaseResult{
			{
				CaseID:           "pr-sql",
				GroundTruthCount: 2,
				Output: trace.Output{
					Duration: 2 * time.Second,
					Usage:    trace.Usage{InputTokens: 1000, OutputTokens: 250},
					Spans: []trace.Span{
						{Kind: trace.SpanTool, Name: "read_file", Input: `{"p":"a"}`, Output: "ok"},
						{Kind: trace.SpanTool, Name: "read_file", Input: `{"p":"a"}`, Output: "Error: boom", Failed: true},
					},
				},
				Findings: []review.Finding{
					{Title: "SQLi", FilePath: "h.go", Line: 3, Label: review.LabelUnreviewed},
					{Title: "False positive", FilePath: "h.go", Line: 9, Label: review.LabelWrong},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("SaveRun: %v", err)
	}

	detail, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if len(detail.Cases[0].Findings) != 2 {
		t.Fatalf("got %d findings, want 2", len(detail.Cases[0].Findings))
	}

	// Triage finding #1 as valid matching bug-1.
	lblValid := review.LabelValid
	gtBug := "bug-1"
	updated, metrics, err := st.UpdateFinding(ctx, detail.Cases[0].Findings[0].ID, &lblValid, &gtBug)
	if err != nil {
		t.Fatalf("UpdateFinding: %v", err)
	}
	if updated.Label != review.LabelValid || updated.GroundTruthID != "bug-1" {
		t.Errorf("updated finding = %+v", updated)
	}
	if metrics.RecallPct != 50.0 || metrics.WrongPct != 50.0 {
		t.Errorf("metrics = %+v, want recall=50 wrong=50", metrics)
	}

	// Add a failure tag on span #2 and verify ErrorAnalysis.
	spanID := detail.Cases[0].Spans[1].ID
	tag, err := st.AddTag(ctx, detail.Cases[0].ID, &spanID, "tool_loop", "retried same file")
	if err != nil {
		t.Fatalf("AddTag: %v", err)
	}

	standings, err := st.Standings(ctx, store.RunFilter{})
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if len(standings) != 1 || standings[0].ScorePct != 50.0 || standings[0].WrongPct != 50.0 {
		t.Errorf("standings = %+v", standings)
	}

	ea, err := st.ErrorAnalysis(ctx, "code-review")
	if err != nil {
		t.Fatalf("ErrorAnalysis: %v", err)
	}
	if ea.TotalFailedToolCalls != 1 || ea.TotalRetryLoops != 1 || len(ea.Tags) != 1 || ea.Tags[0].Tag != "tool_loop" {
		t.Errorf("error analysis = %+v", ea)
	}

	if err := st.DeleteTag(ctx, tag.ID); err != nil {
		t.Fatalf("DeleteTag: %v", err)
	}
}

func TestOpenUpgradesMilestone2Database(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-m2.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Minimal Milestone 2 schema without source/repo/commit_sha/failed/findings/tags.
	_, err = raw.Exec(`
		CREATE TABLE runs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			suite_name TEXT NOT NULL, suite_path TEXT NOT NULL, runner TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '', effort TEXT NOT NULL DEFAULT '',
			concurrency INTEGER NOT NULL DEFAULT 1, started_at TEXT NOT NULL,
			duration_ns INTEGER NOT NULL, passed INTEGER NOT NULL, failed INTEGER NOT NULL,
			errored INTEGER NOT NULL, total INTEGER NOT NULL,
			input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0
		);
		CREATE TABLE case_results (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id INTEGER NOT NULL, case_index INTEGER NOT NULL, case_id TEXT NOT NULL,
			status TEXT NOT NULL, output_text TEXT NOT NULL DEFAULT '', diff TEXT NOT NULL DEFAULT '',
			error_msg TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
			duration_ns INTEGER NOT NULL, input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0, cost_usd REAL NOT NULL DEFAULT 0
		);
		CREATE TABLE spans (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			case_result_id INTEGER NOT NULL, span_index INTEGER NOT NULL, kind TEXT NOT NULL,
			name TEXT NOT NULL, start_ns INTEGER NOT NULL, duration_ns INTEGER NOT NULL,
			input TEXT NOT NULL DEFAULT '', output TEXT NOT NULL DEFAULT '',
			input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0
		);
		CREATE TABLE verdicts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			case_result_id INTEGER NOT NULL, verdict_index INTEGER NOT NULL,
			check_kind TEXT NOT NULL, pass INTEGER NOT NULL, detail TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO runs (suite_name, suite_path, runner, model, started_at, duration_ns, passed, failed, errored, total)
		VALUES ('rule-follow', 'benchmarks/rule-follow.yaml', 'mock', 'mock-model', '2026-12-25T00:00:00Z', 1000000, 4, 2, 0, 6);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy DB: %v", err)
	}
	defer st.Close()

	runs, err := st.ListRuns(context.Background(), 10)
	if err != nil {
		t.Fatalf("ListRuns after migration: %v", err)
	}
	if len(runs) != 1 || runs[0].Source != "cli" {
		t.Errorf("migrated runs = %+v", runs)
	}

	// Verify source_path tracking works after migration.
	if _, err := st.SaveRun(context.Background(), store.RunInput{
		SuiteName:  "proj",
		SuitePath:  "imported",
		Runner:     "claude",
		Source:     "import",
		SourcePath: "/tmp/sessions/a.jsonl",
		Results:    []eval.CaseResult{{CaseID: "a"}},
	}); err != nil {
		t.Fatalf("SaveRun with SourcePath: %v", err)
	}
	paths, err := st.ImportedSourcePaths(context.Background())
	if err != nil {
		t.Fatalf("ImportedSourcePaths: %v", err)
	}
	if !paths["/tmp/sessions/a.jsonl"] || len(paths) != 1 {
		t.Errorf("paths = %+v, want {/tmp/sessions/a.jsonl: true}", paths)
	}
}
