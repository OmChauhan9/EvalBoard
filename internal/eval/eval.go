// Package eval runs a suite through a runner and grades every case.
package eval

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/review"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/sandbox"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

// Status is the overall outcome of one case.
type Status int

const (
	Pass Status = iota
	// Fail means the runner finished but at least one check failed.
	Fail
	// Error means the runner itself failed, so no checks ran.
	Error
)

func (s Status) String() string {
	switch s {
	case Pass:
		return "PASS"
	case Fail:
		return "FAIL"
	case Error:
		return "ERROR"
	}
	return fmt.Sprintf("Status(%d)", int(s))
}

// EventType names a live lifecycle update emitted during Run.
type EventType string

const (
	EventRunStarted    EventType = "run_started"
	EventCaseStarted   EventType = "case_started"
	EventCaseCompleted EventType = "case_completed"
	EventRunCompleted  EventType = "run_completed"
)

// Event describes live progress of a suite run for streaming consumers (SSE).
type Event struct {
	Type       EventType `json:"type"`
	Suite      string    `json:"suite"`
	Total      int       `json:"total"`
	Completed  int       `json:"completed"`
	CaseIndex  int       `json:"case_index,omitempty"`
	CaseID     string    `json:"case_id,omitempty"`
	Status     string    `json:"status,omitempty"`
	DurationMs int64     `json:"duration_ms,omitempty"`
	Passed     int       `json:"passed,omitempty"`
	Failed     int       `json:"failed,omitempty"`
	Errored    int       `json:"errored,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// Options configure how Run executes a benchmark suite.
type Options struct {
	// Concurrency caps how many cases execute in parallel. Values <= 1 run
	// sequentially.
	Concurrency int
	// KeepSandbox preserves a case's temp sandbox directory on disk when the
	// case fails or errors, setting CaseResult.SandboxDir so it can be inspected.
	KeepSandbox bool
	// CaseTimeout bounds each individual case run and its checks when > 0.
	CaseTimeout time.Duration
	// OnEvent receives serialized progress updates while the suite executes.
	OnEvent func(Event)
}

// CaseResult is what happened to one case. Verdicts follow the order of the
// case's checks and are empty when Err is set.
type CaseResult struct {
	CaseID           string
	Output           trace.Output
	Verdicts         []check.Verdict
	Findings         []review.Finding
	GroundTruthCount int
	Err              error
	SandboxDir       string // set only when KeepSandbox kept a non-passing sandbox
}

// Status is Error when Err is set, Fail when any verdict failed, and Pass
// otherwise.
func (r CaseResult) Status() Status {
	if r.Err != nil {
		return Error
	}
	for _, v := range r.Verdicts {
		if !v.Pass {
			return Fail
		}
	}
	return Pass
}

type job struct {
	index int
	c     bench.Case
}

// Run executes every case inside its own temporary sandbox using up to
// opts.Concurrency parallel workers and returns results in suite order.
func Run(ctx context.Context, suite bench.Suite, r runner.Runner, opts Options) []CaseResult {
	n := len(suite.Cases)
	if n == 0 {
		return nil
	}
	workers := opts.Concurrency
	if workers < 1 {
		workers = 1
	}
	if workers > n {
		workers = n
	}

	var (
		eventMu   sync.Mutex
		completed int
		passed    int
		failed    int
		errored   int
	)
	emit := func(ev Event) {
		if opts.OnEvent == nil {
			return
		}
		eventMu.Lock()
		defer eventMu.Unlock()
		opts.OnEvent(ev)
	}

	emit(Event{
		Type:  EventRunStarted,
		Suite: suite.Name,
		Total: n,
	})

	results := make([]CaseResult, n)
	jobs := make(chan job, n)
	for i, c := range suite.Cases {
		jobs <- job{index: i, c: c}
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for j := range jobs {
				emit(Event{
					Type:      EventCaseStarted,
					Suite:     suite.Name,
					Total:     n,
					CaseIndex: j.index,
					CaseID:    j.c.ID,
				})
				res := runCase(ctx, j.c, r, opts)
				results[j.index] = res

				if opts.OnEvent != nil {
					eventMu.Lock()
					completed++
					switch res.Status() {
					case Pass:
						passed++
					case Fail:
						failed++
					case Error:
						errored++
					}
					ev := Event{
						Type:       EventCaseCompleted,
						Suite:      suite.Name,
						Total:      n,
						Completed:  completed,
						CaseIndex:  j.index,
						CaseID:     res.CaseID,
						Status:     res.Status().String(),
						DurationMs: res.Output.Duration.Milliseconds(),
						Passed:     passed,
						Failed:     failed,
						Errored:    errored,
					}
					if res.Err != nil {
						ev.Error = res.Err.Error()
					}
					opts.OnEvent(ev)
					eventMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	emit(Event{
		Type:      EventRunCompleted,
		Suite:     suite.Name,
		Total:     n,
		Completed: n,
		Passed:    passed,
		Failed:    failed,
		Errored:   errored,
	})
	return results
}

func runCase(ctx context.Context, c bench.Case, r runner.Runner, opts Options) CaseResult {
	if err := ctx.Err(); err != nil {
		return CaseResult{CaseID: c.ID, GroundTruthCount: len(c.GroundTruth), Err: err}
	}

	sb, err := sandbox.Create(c.SandboxDir)
	if err != nil {
		return CaseResult{CaseID: c.ID, GroundTruthCount: len(c.GroundTruth), Err: err}
	}

	caseCtx := ctx
	var cancel context.CancelFunc
	if opts.CaseTimeout > 0 {
		caseCtx, cancel = context.WithTimeout(ctx, opts.CaseTimeout)
		defer cancel()
	}

	start := time.Now()
	out, err := r.Run(caseCtx, c, sb.Path())
	if out.Duration == 0 && r.Name() != "mock" {
		out.Duration = time.Since(start)
	}
	if diff, diffErr := sb.Diff(); diffErr == nil {
		out.Diff = diff
	}
	out.SandboxDir = sb.Path()

	res := CaseResult{
		CaseID:           c.ID,
		Output:           out,
		GroundTruthCount: len(c.GroundTruth),
		Err:              err,
	}
	if err == nil {
		for _, ch := range c.Checks {
			res.Verdicts = append(res.Verdicts, ch.Grade(caseCtx, out))
		}
		if r.Name() == "mock" && c.Mock != nil && len(c.Mock.Findings) > 0 {
			res.Findings = slices.Clone(c.Mock.Findings)
		} else if len(c.GroundTruth) > 0 {
			res.Findings = review.ExtractFindings(out.Text)
		}
	}

	if opts.KeepSandbox && res.Status() != Pass {
		res.SandboxDir = sb.Path()
	} else {
		_ = sb.Cleanup()
		res.Output.SandboxDir = ""
	}
	return res
}
