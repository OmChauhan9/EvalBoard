package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/store"
	"github.com/OmChauhan9/evalboard/internal/trace"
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
	if r.SuiteName != "code-fix" || r.Runner != "claude" || r.Model != "claude-sonnet-4-6" || r.Concurrency != 4 {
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
