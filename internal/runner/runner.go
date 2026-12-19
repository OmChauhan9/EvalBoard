// Package runner executes a benchmark case against an agent and records a
// trace of what it did.
package runner

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

// Runner sends one case's prompt to an agent and returns what it observed.
// An error means the run itself failed, not that the output was wrong.
type Runner interface {
	Name() string
	Run(ctx context.Context, c bench.Case) (trace.Output, error)
}

var runners = map[string]Runner{
	"mock": Mock{},
}

// Lookup returns the runner registered under name, or an error that lists
// the known runners.
func Lookup(name string) (Runner, error) {
	r, ok := runners[name]
	if !ok {
		known := slices.Sorted(maps.Keys(runners))
		return nil, fmt.Errorf("unknown runner %q (known: %s)", name, strings.Join(known, ", "))
	}
	return r, nil
}
