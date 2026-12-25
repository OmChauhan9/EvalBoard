// Command evalboard runs benchmark suites against AI agents and grades the
// results.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/runner"
)

const usage = `usage: evalboard run <suite.yaml> [--runner mock]

Runs every case in a benchmark suite and prints a pass/fail table.
Exit status: 0 all cases passed, 1 a case failed or errored, 2 usage or load error.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "run":
		return runSuite(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "evalboard: unknown command %q\n\n%s", args[0], usage)
	return 2
}

func runSuite(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	runnerName := fs.String("runner", "mock", "runner that executes each case")

	positional, err := parseInterspersed(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintf(stderr, "evalboard: run takes exactly one suite file\n\n%s", usage)
		return 2
	}

	r, err := runner.Lookup(*runnerName)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: %v\n", err)
		return 2
	}
	suite, err := bench.Load(positional[0])
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: %v\n", err)
		return 2
	}

	results := eval.Run(context.Background(), suite, r, eval.Options{})
	counts := map[eval.Status]int{}
	for _, res := range results {
		counts[res.Status()]++
	}
	printTable(stdout, results)
	fmt.Fprintf(stdout, "\n%d/%d passed · %d failed · %d errored\n",
		counts[eval.Pass], len(results), counts[eval.Fail], counts[eval.Error])
	if counts[eval.Pass] != len(results) {
		return 1
	}
	return 0
}

func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func printTable(w io.Writer, results []eval.CaseResult) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CASE\tSTATUS\tTIME\tDETAILS")
	for _, r := range results {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.CaseID, r.Status(), r.Output.Duration, details(r))
	}
	tw.Flush()
}

func details(r eval.CaseResult) string {
	if r.Err != nil {
		return r.Err.Error()
	}
	var failed []string
	for _, v := range r.Verdicts {
		if !v.Pass {
			failed = append(failed, v.Check+": "+v.Detail)
		}
	}
	return strings.Join(failed, "; ")
}
