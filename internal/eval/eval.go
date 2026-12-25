// Package eval runs a suite through a runner and grades every case.
package eval

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/check"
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
}

// CaseResult is what happened to one case. Verdicts follow the order of the
// case's checks and are empty when Err is set.
type CaseResult struct {
	CaseID     string
	Output     trace.Output
	Verdicts   []check.Verdict
	Err        error
	SandboxDir string // set only when KeepSandbox kept a non-passing sandbox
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
				results[j.index] = runCase(ctx, j.c, r, opts)
			}
		}()
	}
	wg.Wait()
	return results
}

func runCase(ctx context.Context, c bench.Case, r runner.Runner, opts Options) CaseResult {
	if err := ctx.Err(); err != nil {
		return CaseResult{CaseID: c.ID, Err: err}
	}

	sb, err := sandbox.Create(c.SandboxDir)
	if err != nil {
		return CaseResult{CaseID: c.ID, Err: err}
	}

	caseCtx := ctx
	var cancel context.CancelFunc
	if opts.CaseTimeout > 0 {
		caseCtx, cancel = context.WithTimeout(ctx, opts.CaseTimeout)
		defer cancel()
	}

	start := time.Now()
	out, err := r.Run(caseCtx, c, sb.Path())
	if err == nil && out.Duration == 0 && r.Name() != "mock" {
		out.Duration = time.Since(start)
	}
	if diff, diffErr := sb.Diff(); diffErr == nil {
		out.Diff = diff
	}
	out.SandboxDir = sb.Path()

	res := CaseResult{CaseID: c.ID, Output: out, Err: err}
	if err == nil {
		for _, ch := range c.Checks {
			res.Verdicts = append(res.Verdicts, ch.Grade(caseCtx, out))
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
