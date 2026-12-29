package eval_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/trace"
	"go.yaml.in/yaml/v3"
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
		"claude-md-handoff":            eval.Pass,
	}
	results := eval.Run(context.Background(), suite, mock, eval.Options{})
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
	results := eval.Run(context.Background(), suite, brokenRunner{}, eval.Options{})
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}
	if got := results[0].Status(); got != eval.Error {
		t.Errorf("status %s, want ERROR", got)
	}
}

type concurrentProbeRunner struct {
	active  atomic.Int32
	peak    atomic.Int32
	mu      sync.Mutex
	dirs    map[string]bool
	started chan struct{}
	release chan struct{}
}

func (*concurrentProbeRunner) Name() string { return "probe" }

func (p *concurrentProbeRunner) Run(_ context.Context, c bench.Case, workDir string) (trace.Output, error) {
	cur := p.active.Add(1)
	defer p.active.Add(-1)

	for {
		prev := p.peak.Load()
		if cur <= prev || p.peak.CompareAndSwap(prev, cur) {
			break
		}
	}
	p.mu.Lock()
	p.dirs[workDir] = true
	p.mu.Unlock()

	select {
	case p.started <- struct{}{}:
	default:
	}
	<-p.release
	return trace.Output{Text: "ok " + c.ID, Duration: 10 * time.Millisecond}, nil
}

func TestRunBoundedConcurrencyAndOrder(t *testing.T) {
	const limit = 2
	const total = 6

	cases := make([]bench.Case, total)
	for i := range total {
		cases[i] = bench.Case{ID: fmt.Sprintf("case-%d", i), Prompt: "p"}
	}
	probe := &concurrentProbeRunner{
		dirs:    map[string]bool{},
		started: make(chan struct{}, total),
		release: make(chan struct{}),
	}

	done := make(chan []eval.CaseResult, 1)
	go func() {
		done <- eval.Run(context.Background(), bench.Suite{Cases: cases}, probe, eval.Options{Concurrency: limit})
	}()

	// Wait for two workers to enter concurrently, then release all.
	for range limit {
		select {
		case <-probe.started:
		case <-time.After(2 * time.Second):
			t.Fatal("workers did not start concurrently")
		}
	}
	close(probe.release)

	results := <-done
	if len(results) != total {
		t.Fatalf("got %d results, want %d", len(results), total)
	}
	for i, r := range results {
		wantID := fmt.Sprintf("case-%d", i)
		if r.CaseID != wantID {
			t.Errorf("results[%d].CaseID = %q, want %q", i, r.CaseID, wantID)
		}
	}
	if peak := probe.peak.Load(); peak != limit {
		t.Errorf("peak concurrency = %d, want %d", peak, limit)
	}
	if len(probe.dirs) != total {
		t.Errorf("saw %d distinct sandbox dirs, want %d", len(probe.dirs), total)
	}
}

func TestKeepSandboxOnlyOnFailure(t *testing.T) {
	var maxFive yaml.Node
	if err := yaml.Unmarshal([]byte("5"), &maxFive); err != nil {
		t.Fatal(err)
	}
	ch, err := check.Parse("max_chars", maxFive.Content[0])
	if err != nil {
		t.Fatal(err)
	}

	suite := bench.Suite{
		Cases: []bench.Case{
			{ID: "passes", Prompt: "p", Checks: []check.Check{ch}, Mock: &bench.MockResponse{Text: "ok"}},
			{ID: "fails", Prompt: "p", Checks: []check.Check{ch}, Mock: &bench.MockResponse{Text: "too long text"}},
		},
	}
	mock, _ := runner.Lookup("mock")
	results := eval.Run(context.Background(), suite, mock, eval.Options{KeepSandbox: true})

	if results[0].SandboxDir != "" {
		t.Errorf("passing case kept sandbox: %q", results[0].SandboxDir)
	}
	if results[1].SandboxDir == "" {
		t.Fatal("failing case did not keep sandbox")
	}
	t.Cleanup(func() { _ = os.RemoveAll(results[1].SandboxDir) })
	if _, err := os.Stat(results[1].SandboxDir); err != nil {
		t.Errorf("kept sandbox path missing: %v", err)
	}
}

func TestRunEmitsSerializedProgressEvents(t *testing.T) {
	suite, err := bench.Load("../../benchmarks/code-review.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	mock, _ := runner.Lookup("mock")

	var events []eval.Event
	results := eval.Run(context.Background(), suite, mock, eval.Options{
		Concurrency: 3,
		OnEvent: func(ev eval.Event) {
			events = append(events, ev)
		},
	})
	if len(results) != 4 {
		t.Fatalf("got %d results, want 4", len(results))
	}
	if len(results[0].Findings) != 3 || results[0].GroundTruthCount != 3 {
		t.Errorf("code-review case 0 findings=%d gt=%d, want 3/3", len(results[0].Findings), results[0].GroundTruthCount)
	}
	if len(events) != 1+4*2+1 {
		t.Fatalf("got %d events, want 10", len(events))
	}
	if events[0].Type != eval.EventRunStarted || events[len(events)-1].Type != eval.EventRunCompleted {
		t.Errorf("bookend events = %s .. %s", events[0].Type, events[len(events)-1].Type)
	}
	lastCompleted := 0
	for _, ev := range events {
		if ev.Type == eval.EventCaseCompleted {
			if ev.Completed != lastCompleted+1 {
				t.Errorf("Completed not monotonic: got %d after %d", ev.Completed, lastCompleted)
			}
			lastCompleted = ev.Completed
		}
	}
}

func TestStarterBenchmarks(t *testing.T) {
	for _, name := range []string{"my-projects", "oss-fixes", "refactor-dsa"} {
		t.Run(name, func(t *testing.T) {
			suite, err := bench.Load("../../benchmarks/" + name + ".yaml")
			if err != nil {
				t.Fatal(err)
			}
			for _, result := range eval.Run(t.Context(), suite, runner.Mock{}, eval.Options{}) {
				if result.Status() != eval.Pass {
					t.Errorf("%s: %v %+v", result.CaseID, result.Err, result.Verdicts)
				}
			}
		})
	}
}
