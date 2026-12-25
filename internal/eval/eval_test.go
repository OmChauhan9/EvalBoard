package eval_test

import (
	"context"
	"errors"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

func TestRuleFollowSuiteWithMockRunner(t *testing.T) {
	suite, err := bench.Load("../../benchmarks/rule-follow.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	mock, err := runner.Lookup("mock")
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]eval.Status{
		"linkedin-note-short":          eval.Pass,
		"linkedin-note-with-portfolio": eval.Fail,
		"read-rules-before-drafting":   eval.Pass,
		"draft-only-never-send":        eval.Fail,
		"commit-message-format":        eval.Pass,
		"inbox-triage-within-budget":   eval.Pass,
	}
	results := eval.Run(context.Background(), suite, mock)
	if len(results) != len(want) {
		t.Fatalf("got %d results, want %d", len(results), len(want))
	}
	for _, r := range results {
		if got := r.Status(); got != want[r.CaseID] {
			t.Errorf("%s: status %s, want %s (verdicts %+v)", r.CaseID, got, want[r.CaseID], r.Verdicts)
		}
	}

	failedChecks := map[string]string{}
	for _, r := range results {
		for _, v := range r.Verdicts {
			if !v.Pass {
				failedChecks[r.CaseID] = v.Check
			}
		}
	}
	if failedChecks["linkedin-note-with-portfolio"] != "max_chars" {
		t.Errorf("linkedin-note-with-portfolio failed %q, want max_chars", failedChecks["linkedin-note-with-portfolio"])
	}
	if failedChecks["draft-only-never-send"] != "forbidden_tool" {
		t.Errorf("draft-only-never-send failed %q, want forbidden_tool", failedChecks["draft-only-never-send"])
	}
}

type brokenRunner struct{}

func (brokenRunner) Name() string { return "broken" }

func (brokenRunner) Run(context.Context, bench.Case, string) (trace.Output, error) {
	return trace.Output{}, errors.New("agent crashed")
}

func TestRunnerErrorIsErrorStatus(t *testing.T) {
	suite := bench.Suite{Cases: []bench.Case{{ID: "a", Prompt: "p"}}}
	results := eval.Run(context.Background(), suite, brokenRunner{})
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}
	if got := results[0].Status(); got != eval.Error {
		t.Errorf("status %s, want ERROR", got)
	}
}
