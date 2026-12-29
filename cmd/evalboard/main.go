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
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/store"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

const defaultDBPath = "data/evalboard.db"

const usage = `usage:
  evalboard run <suite.yaml> [--runner mock|claude|agy] [--model NAME] [--effort LEVEL]
                             [--concurrency N] [--timeout DURATION] [--db PATH]
                             [--keep-sandbox] [--allow-cli-runner]
  evalboard runs list [--db PATH] [--limit N]
  evalboard runs show <id> [--db PATH]

Runs benchmark suites inside temporary sandboxes, grades each case, and stores
results in SQLite.
Exit status: 0 all cases passed, 1 a case failed or errored, 2 usage/load/storage error.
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
	case "runs":
		return runHistory(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "evalboard: unknown command %q\n\n%s", args[0], usage)
	return 2
}

func runSuite(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	runnerName := fs.String("runner", "mock", "runner that executes each case (mock, claude, agy)")
	model := fs.String("model", "", "optional model override for CLI runners")
	effort := fs.String("effort", "", "optional reasoning effort for CLI runners")
	concurrency := fs.Int("concurrency", 1, "maximum cases to execute in parallel")
	timeout := fs.Duration("timeout", 0, "optional per-case timeout (e.g. 2m)")
	dbPath := fs.String("db", defaultDBPath, "SQLite database path (empty disables saving)")
	keepSandbox := fs.Bool("keep-sandbox", false, "keep temp sandbox directories for failed/errored cases")
	allowCLIRunner := fs.Bool("allow-cli-runner", false, "explicit opt-in for non-API-key claude runs or parallel agy runs")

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
	if *concurrency < 1 {
		fmt.Fprintf(stderr, "evalboard: --concurrency must be at least 1, got %d\n", *concurrency)
		return 2
	}
	if *timeout < 0 {
		fmt.Fprintf(stderr, "evalboard: --timeout must not be negative, got %s\n", *timeout)
		return 2
	}

	r, err := runner.New(*runnerName, runner.Config{Model: *model, Effort: *effort})
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: %v\n", err)
		return 2
	}
	if err := checkRunnerGuardrail(r.Name(), *concurrency, *allowCLIRunner, os.Getenv); err != nil {
		fmt.Fprintf(stderr, "evalboard: %v\n", err)
		return 2
	}
	suitePath := positional[0]
	suite, err := bench.Load(suitePath)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: %v\n", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	started := time.Now().UTC()
	results := eval.Run(ctx, suite, r, eval.Options{
		Concurrency: *concurrency,
		KeepSandbox: *keepSandbox,
		CaseTimeout: *timeout,
	})
	elapsed := time.Since(started)

	counts := map[eval.Status]int{}
	var totalUsage trace.Usage
	for _, res := range results {
		counts[res.Status()]++
		totalUsage = totalUsage.Add(res.Output.Usage)
	}

	printTable(stdout, results)
	fmt.Fprintf(stdout, "\n%d/%d passed · %d failed · %d errored",
		counts[eval.Pass], len(results), counts[eval.Fail], counts[eval.Error])
	if totalUsage.TotalTokens() > 0 {
		fmt.Fprintf(stdout, " · %s", formatUsage(totalUsage))
	}
	fmt.Fprintln(stdout)

	for _, res := range results {
		if res.SandboxDir != "" {
			fmt.Fprintf(stdout, "kept sandbox for %s: %s\n", res.CaseID, res.SandboxDir)
		}
	}

	if *dbPath != "" {
		st, err := store.Open(*dbPath)
		if err != nil {
			fmt.Fprintf(stderr, "evalboard: open store: %v\n", err)
			return 2
		}
		suiteName := suite.Name
		if suiteName == "" {
			suiteName = suitePath
		}
		runID, saveErr := st.SaveRun(context.Background(), store.RunInput{
			SuiteName:   suiteName,
			SuitePath:   suitePath,
			Runner:      r.Name(),
			Model:       *model,
			Effort:      *effort,
			Concurrency: *concurrency,
			StartedAt:   started,
			Duration:    elapsed,
			Results:     results,
		})
		closeErr := st.Close()
		if saveErr != nil {
			fmt.Fprintf(stderr, "evalboard: save run: %v\n", saveErr)
			return 2
		}
		if closeErr != nil {
			fmt.Fprintf(stderr, "evalboard: close store: %v\n", closeErr)
			return 2
		}
		fmt.Fprintf(stdout, "saved run #%d to %s\n", runID, *dbPath)
	}

	if counts[eval.Pass] != len(results) {
		return 1
	}
	return 0
}

func runHistory(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "evalboard: runs requires a subcommand (list, show)\n\n%s", usage)
		return 2
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "list":
		return runsList(args[1:], stdout, stderr)
	case "show":
		return runsShow(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "evalboard: unknown runs subcommand %q (expected list or show)\n\n%s", args[0], usage)
	return 2
}

func runsList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("runs list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	dbPath := fs.String("db", defaultDBPath, "SQLite database path")
	limit := fs.Int("limit", 20, "maximum number of runs to display")

	positional, err := parseInterspersed(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if err != nil {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if len(positional) != 0 {
		fmt.Fprintf(stderr, "evalboard: runs list takes no positional arguments\n\n%s", usage)
		return 2
	}
	if *limit < 1 {
		fmt.Fprintf(stderr, "evalboard: --limit must be at least 1, got %d\n", *limit)
		return 2
	}
	if *dbPath == "" {
		fmt.Fprintln(stderr, "evalboard: --db must not be empty")
		return 2
	}
	if _, err := os.Stat(*dbPath); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stdout, "No runs recorded yet.")
		return 0
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: open store: %v\n", err)
		return 2
	}
	defer st.Close()

	runs, err := st.ListRuns(context.Background(), *limit)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: list runs: %v\n", err)
		return 2
	}
	if len(runs) == 0 {
		fmt.Fprintln(stdout, "No runs recorded yet.")
		return 0
	}

	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSUITE\tRUNNER\tMODEL\tPASS\tTIME\tTOKENS\tSTARTED")
	for _, r := range runs {
		model := r.Model
		if model == "" {
			model = "-"
		}
		tokens := "-"
		if r.Usage.TotalTokens() > 0 {
			tokens = formatUsage(r.Usage)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%d/%d\t%s\t%s\t%s\n",
			r.ID, r.SuiteName, r.Runner, model, r.Passed, r.Total,
			r.Duration.Round(time.Millisecond), tokens, r.StartedAt.Format(time.RFC3339))
	}
	tw.Flush()
	return 0
}

func runsShow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("runs show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	dbPath := fs.String("db", defaultDBPath, "SQLite database path")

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
		fmt.Fprintf(stderr, "evalboard: runs show takes one run id\n\n%s", usage)
		return 2
	}
	id, err := strconv.ParseInt(positional[0], 10, 64)
	if err != nil || id < 1 {
		fmt.Fprintf(stderr, "evalboard: invalid run id %q\n", positional[0])
		return 2
	}
	if *dbPath == "" {
		fmt.Fprintln(stderr, "evalboard: --db must not be empty")
		return 2
	}
	if _, err := os.Stat(*dbPath); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "evalboard: run #%d not found\n", id)
		return 2
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: open store: %v\n", err)
		return 2
	}
	defer st.Close()

	detail, err := st.GetRun(context.Background(), id)
	if errors.Is(err, store.ErrNotFound) {
		fmt.Fprintf(stderr, "evalboard: run #%d not found\n", id)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: get run: %v\n", err)
		return 2
	}

	model := detail.Model
	if model == "" {
		model = "-"
	}
	fmt.Fprintf(stdout, "Run #%d · %s · runner=%s model=%s", detail.ID, detail.SuiteName, detail.Runner, model)
	if detail.Effort != "" {
		fmt.Fprintf(stdout, " effort=%s", detail.Effort)
	}
	fmt.Fprintf(stdout, " concurrency=%d\n", detail.Concurrency)
	fmt.Fprintf(stdout, "Started: %s · Duration: %s · %d/%d passed · %d failed · %d errored",
		detail.StartedAt.Format(time.RFC3339), detail.Duration.Round(time.Millisecond),
		detail.Passed, detail.Total, detail.Failed, detail.Errored)
	if detail.Usage.TotalTokens() > 0 {
		fmt.Fprintf(stdout, " · %s", formatUsage(detail.Usage))
	}
	fmt.Fprintln(stdout)

	for _, c := range detail.Cases {
		fmt.Fprintf(stdout, "\n[%s] %s (%s", c.Status, c.CaseID, c.Duration)
		if c.Usage.TotalTokens() > 0 {
			fmt.Fprintf(stdout, ", %s", formatUsage(c.Usage))
		}
		fmt.Fprintln(stdout, ")")
		if c.ErrorMsg != "" {
			fmt.Fprintf(stdout, "  error: %s\n", c.ErrorMsg)
		}
		for _, v := range c.Verdicts {
			mark := "PASS"
			if !v.Pass {
				mark = "FAIL"
			}
			if v.Detail != "" {
				fmt.Fprintf(stdout, "  check %-15s %s  %s\n", v.Check, mark, v.Detail)
			} else {
				fmt.Fprintf(stdout, "  check %-15s %s\n", v.Check, mark)
			}
		}
		for _, sp := range c.Spans {
			fmt.Fprintf(stdout, "  span  +%s %-4s %-16s (%s)\n", sp.Start, sp.Kind, sp.Name, sp.Duration)
		}
		if c.Diff != "" {
			fmt.Fprintln(stdout, "  diff:")
			for _, line := range strings.Split(strings.TrimRight(c.Diff, "\n"), "\n") {
				fmt.Fprintf(stdout, "    %s\n", line)
			}
		}
	}
	return 0
}

func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for len(args) > 0 {
		if args[0] == "--" {
			return append(positional, args[1:]...), nil
		}
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		rem := fs.Args()
		// If fs.Parse stopped because it consumed "--", every remaining arg is positional.
		if consumedDoubleDash(args, rem) {
			return append(positional, rem...), nil
		}
		positional = append(positional, rem[0])
		args = rem[1:]
	}
	return positional, nil
}

func consumedDoubleDash(before, rem []string) bool {
	idx := len(before) - len(rem) - 1
	return idx >= 0 && before[idx] == "--"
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

func checkRunnerGuardrail(runnerName string, concurrency int, allowCLI bool, getenv func(string) string) error {
	switch runnerName {
	case "claude":
		if strings.TrimSpace(getenv("ANTHROPIC_API_KEY")) == "" {
			if !allowCLI {
				return errors.New("refusing --runner claude without ANTHROPIC_API_KEY: automated headless runs on consumer OAuth logins risk ToS enforcement; set ANTHROPIC_API_KEY, pass --allow-cli-runner with --concurrency 1 to opt in, or use --runner mock")
			}
			if concurrency > 1 {
				return fmt.Errorf("refusing --runner claude with --concurrency %d without ANTHROPIC_API_KEY: parallel headless runs require a Commercial API key (use --concurrency 1 with --allow-cli-runner, or set ANTHROPIC_API_KEY)", concurrency)
			}
		}
	case "agy":
		if concurrency > 1 && !allowCLI {
			return fmt.Errorf("refusing --runner agy with --concurrency %d: agy runs are limited to single-user sequential execution (--concurrency 1) unless --allow-cli-runner is explicitly passed", concurrency)
		}
	}
	return nil
}

func formatUsage(u trace.Usage) string {
	if u.CostUSD > 0 {
		return fmt.Sprintf("%d tok ($%.4f)", u.TotalTokens(), u.CostUSD)
	}
	return fmt.Sprintf("%d tok", u.TotalTokens())
}
