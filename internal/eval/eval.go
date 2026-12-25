// Package eval runs a suite through a runner and grades every case.
package eval

import (
	"context"
	"fmt"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/runner"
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

// CaseResult is what happened to one case. Verdicts follow the order of the
// case's checks and are empty when Err is set.
type CaseResult struct {
	CaseID   string
	Output   trace.Output
	Verdicts []check.Verdict
	Err      error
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

// Run executes every case in order and returns one result per case.
func Run(ctx context.Context, suite bench.Suite, r runner.Runner) []CaseResult {
	results := make([]CaseResult, 0, len(suite.Cases))
	for _, c := range suite.Cases {
		out, err := r.Run(ctx, c, "")
		res := CaseResult{CaseID: c.ID, Output: out, Err: err}
		if err == nil {
			for _, ch := range c.Checks {
				res.Verdicts = append(res.Verdicts, ch.Grade(ctx, out))
			}
		}
		results = append(results, res)
	}
	return results
}
