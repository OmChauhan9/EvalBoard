// Command evalboard runs benchmark suites against AI agents, imports local
// agent transcripts, grades results, and serves the local HTTP/SSE API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/demo"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/importer"
	"github.com/OmChauhan9/evalboard/internal/review"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/server"
	"github.com/OmChauhan9/evalboard/internal/store"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

const defaultDBPath = "data/evalboard.db"

const usage = `usage:
  evalboard run <suite.yaml> [--runner mock|claude|agy] [--model NAME] [--effort LEVEL]
                             [--concurrency N] [--timeout DURATION] [--db PATH]
                             [--keep-sandbox] [--allow-cli-runner]
  evalboard import <transcript.jsonl|dir> [--benchmark NAME] [--case ID] [--suite PATH]
                                          [--model NAME] [--effort LEVEL]
                                          [--repo NAME] [--commit SHA]
                                          [--recursive] [--skip-duplicates] [--db PATH]
  evalboard serve [--addr 127.0.0.1:8080] [--db PATH] [--benchmarks DIR] [--demo]
  evalboard seed [--db PATH]
  evalboard runs list [--db PATH] [--limit N]
  evalboard runs show <id> [--db PATH]

Runs benchmark suites inside temporary sandboxes, imports completed local
session transcripts, grades results, stores traces in SQLite, and serves the
local HTTP + SSE API.
Exit status: 0 success, 1 a case failed or errored, 2 usage/load/storage error.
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
	case "import":
		return runImport(args[1:], stdout, stderr)
	case "serve":
		return runServe(args[1:], stdout, stderr)
	case "seed":
		return runSeed(args[1:], stdout, stderr)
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
	if err := runner.CheckGuardrail(r.Name(), *concurrency, *allowCLIRunner, os.Getenv); err != nil {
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
			Source:      "cli",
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

func runImport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	benchmark := fs.String("benchmark", "", "benchmark name to file this session under")
	caseID := fs.String("case", "", "task/case identifier")
	suitePath := fs.String("suite", "", "optional YAML suite path to grade deterministic checks against")
	model := fs.String("model", "", "override detected model name")
	effort := fs.String("effort", "", "override detected reasoning effort")
	repo := fs.String("repo", "", "optional repository name")
	commitSHA := fs.String("commit", "", "optional commit SHA")
	recursive := fs.Bool("recursive", false, "include nested transcript files when importing a directory")
	skipDuplicates := fs.Bool("skip-duplicates", true, "skip files already imported when importing a directory")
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
		fmt.Fprintf(stderr, "evalboard: import takes one transcript .jsonl file or directory\n\n%s", usage)
		return 2
	}
	if *dbPath == "" {
		fmt.Fprintln(stderr, "evalboard: --db must not be empty")
		return 2
	}
	if info, err := os.Stat(positional[0]); err == nil && info.IsDir() {
		if strings.TrimSpace(*suitePath) != "" || strings.TrimSpace(*caseID) != "" {
			fmt.Fprintln(stderr, "evalboard: --suite and --case apply to single-file imports; directory imports save ungraded traces")
			return 2
		}
		return runImportDir(
			positional[0],
			strings.TrimSpace(*benchmark),
			strings.TrimSpace(*model),
			strings.TrimSpace(*effort),
			strings.TrimSpace(*repo),
			strings.TrimSpace(*commitSHA),
			*recursive,
			*skipDuplicates,
			*dbPath,
			stdout,
			stderr,
		)
	}

	parsed, err := importer.ParseFile(positional[0])
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: import %s: %v\n", positional[0], err)
		return 2
	}

	res := eval.CaseResult{
		CaseID: strings.TrimSpace(*caseID),
		Output: parsed.Output,
	}
	suiteName := strings.TrimSpace(*benchmark)
	storedSuitePath := "imported"

	if strings.TrimSpace(*suitePath) != "" {
		suite, err := bench.Load(*suitePath)
		if err != nil {
			fmt.Fprintf(stderr, "evalboard: %v\n", err)
			return 2
		}
		storedSuitePath = *suitePath
		if suiteName == "" {
			suiteName = suite.Name
		}
		var matched *bench.Case
		if res.CaseID != "" {
			for i := range suite.Cases {
				if suite.Cases[i].ID == res.CaseID {
					matched = &suite.Cases[i]
					break
				}
			}
			if matched == nil {
				fmt.Fprintf(stderr, "evalboard: case %q not found in suite %s\n", res.CaseID, *suitePath)
				return 2
			}
		} else if len(suite.Cases) == 1 {
			matched = &suite.Cases[0]
		} else {
			fmt.Fprintf(stderr, "evalboard: --case is required when importing against multi-case suite %s (%d cases)\n", *suitePath, len(suite.Cases))
			return 2
		}
		if matched != nil {
			if res.CaseID == "" {
				res.CaseID = matched.ID
			}
			res.Verdicts = importer.GradeChecks(context.Background(), parsed.Output, matched.Checks)
			res.GroundTruthCount = len(matched.GroundTruth)
		}
	}
	if len(res.Findings) == 0 {
		res.Findings = review.ExtractFindings(parsed.Output.Text)
	}
	if suiteName == "" {
		suiteName = "imported-sessions"
	}
	if res.CaseID == "" {
		if parsed.SessionID != "" {
			res.CaseID = parsed.SessionID
		} else {
			res.CaseID = strings.TrimSuffix(filepath.Base(positional[0]), filepath.Ext(positional[0]))
		}
	}

	resolvedModel := strings.TrimSpace(*model)
	if resolvedModel == "" {
		resolvedModel = parsed.Model
	}
	resolvedEffort := strings.TrimSpace(*effort)
	if resolvedEffort == "" {
		resolvedEffort = parsed.Effort
	}
	resolvedRepo := strings.TrimSpace(*repo)
	if resolvedRepo == "" && parsed.CWD != "" {
		resolvedRepo = filepath.Base(parsed.CWD)
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: open store: %v\n", err)
		return 2
	}
	runID, saveErr := st.SaveRun(context.Background(), store.RunInput{
		SuiteName:   suiteName,
		SuitePath:   storedSuitePath,
		Runner:      parsed.Source,
		Model:       resolvedModel,
		Effort:      resolvedEffort,
		Concurrency: 1,
		Source:      "import",
		SourcePath:  importer.CanonicalPath(positional[0]),
		Repo:        resolvedRepo,
		CommitSHA:   strings.TrimSpace(*commitSHA),
		StartedAt:   parsed.StartedAt,
		Duration:    parsed.Output.Duration,
		Results:     []eval.CaseResult{res},
	})
	closeErr := st.Close()
	if saveErr != nil {
		fmt.Fprintf(stderr, "evalboard: save imported run: %v\n", saveErr)
		return 2
	}
	if closeErr != nil {
		fmt.Fprintf(stderr, "evalboard: close store: %v\n", closeErr)
		return 2
	}

	fmt.Fprintf(stdout, "imported run #%d (%s) · suite=%s case=%s runner=%s model=%s · %d spans",
		runID, parsed.Format, suiteName, res.CaseID, parsed.Source, nonEmptyStr(resolvedModel, "-"), len(parsed.Output.Spans))
	if parsed.Output.Usage.TotalTokens() > 0 {
		fmt.Fprintf(stdout, " · %s", formatUsage(parsed.Output.Usage))
	}
	fmt.Fprintln(stdout)
	if parsed.Health.FailedToolCalls > 0 || parsed.Health.RetryLoops > 0 {
		fmt.Fprintf(stdout, "trace health: %d failed tool calls, %d retry loops\n",
			parsed.Health.FailedToolCalls, parsed.Health.RetryLoops)
	}
	if len(res.Findings) > 0 {
		fmt.Fprintf(stdout, "extracted %d review findings\n", len(res.Findings))
	}
	for _, v := range res.Verdicts {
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
	if len(res.Verdicts) == 0 && res.GroundTruthCount == 0 {
		fmt.Fprintln(stdout, "Ungraded · no applicable checks or review rubric")
	}
	if res.Status() != eval.Pass {
		return 1
	}
	return 0
}

func runImportDir(dir, benchmark, modelOverride, effortOverride, repoOverride, commitOverride string, recursive, skipDuplicates bool, dbPath string, stdout, stderr io.Writer) int {
	files, err := importer.CollectFilesInDir(dir, recursive)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: import %s: %v\n", dir, err)
		return 2
	}
	if len(files) == 0 {
		fmt.Fprintf(stdout, "no .jsonl transcripts found in %s\n", dir)
		return 0
	}

	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: open store: %v\n", err)
		return 2
	}
	defer st.Close()

	importedPaths, err := st.ImportedSourcePaths(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: load imported paths: %v\n", err)
		return 2
	}

	var importedCount, skippedCount, failedCount int
	for _, path := range files {
		if skipDuplicates && importedPaths[path] {
			skippedCount++
			fmt.Fprintf(stdout, "skipped  %s (already imported)\n", filepath.Base(path))
			continue
		}
		parsed, err := importer.ParseFile(path)
		if err != nil {
			failedCount++
			fmt.Fprintf(stdout, "failed   %s (%v)\n", filepath.Base(path), err)
			continue
		}
		resolvedRepo := repoOverride
		if resolvedRepo == "" && parsed.CWD != "" {
			resolvedRepo = filepath.Base(parsed.CWD)
		}
		suiteName := benchmark
		if suiteName == "" {
			if resolvedRepo != "" {
				suiteName = resolvedRepo
			} else {
				suiteName = filepath.Base(filepath.Dir(path))
			}
		}
		caseID := parsed.SessionID
		if caseID == "" {
			caseID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		resolvedModel := modelOverride
		if resolvedModel == "" {
			resolvedModel = parsed.Model
		}
		resolvedEffort := effortOverride
		if resolvedEffort == "" {
			resolvedEffort = parsed.Effort
		}
		runID, err := st.SaveRun(context.Background(), store.RunInput{
			SuiteName:   suiteName,
			SuitePath:   "imported",
			Runner:      parsed.Source,
			Model:       resolvedModel,
			Effort:      resolvedEffort,
			Concurrency: 1,
			Source:      "import",
			SourcePath:  path,
			Repo:        resolvedRepo,
			CommitSHA:   commitOverride,
			StartedAt:   parsed.StartedAt,
			Duration:    parsed.Output.Duration,
			Results: []eval.CaseResult{{
				CaseID:   caseID,
				Output:   parsed.Output,
				Findings: review.ExtractFindings(parsed.Output.Text),
			}},
		})
		if err != nil {
			failedCount++
			fmt.Fprintf(stdout, "failed   %s (%v)\n", filepath.Base(path), err)
			continue
		}
		importedPaths[path] = true
		importedCount++
		fmt.Fprintf(stdout, "imported #%d %s (%s · %s)\n", runID, filepath.Base(path), suiteName, nonEmptyStr(resolvedModel, parsed.Source))
	}

	fmt.Fprintf(stdout, "\nbatch import: %d imported · %d skipped · %d failed (%d total)\n",
		importedCount, skippedCount, failedCount, len(files))
	if failedCount > 0 {
		return 1
	}
	return 0
}

func runSeed(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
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
	if len(positional) != 0 {
		fmt.Fprintf(stderr, "evalboard: seed takes no positional arguments\n\n%s", usage)
		return 2
	}
	if *dbPath == "" {
		fmt.Fprintln(stderr, "evalboard: --db must not be empty")
		return 2
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: open store: %v\n", err)
		return 2
	}
	res, seedErr := demo.Seed(context.Background(), st)
	closeErr := st.Close()
	if seedErr != nil {
		fmt.Fprintf(stderr, "evalboard: seed demo data: %v\n", seedErr)
		return 2
	}
	if closeErr != nil {
		fmt.Fprintf(stderr, "evalboard: close store: %v\n", closeErr)
		return 2
	}

	if res.Skipped {
		fmt.Fprintf(stdout, "demo runs already present in %s (skipped)\n", *dbPath)
	} else {
		fmt.Fprintf(stdout, "seeded %d demo runs into %s\n", res.RunsAdded, *dbPath)
	}
	return 0
}

func runServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	addr := fs.String("addr", "127.0.0.1:8080", "HTTP listen address")
	dbPath := fs.String("db", defaultDBPath, "SQLite database path")
	benchDir := fs.String("benchmarks", "benchmarks", "directory containing YAML benchmark suites")
	demoMode := fs.Bool("demo", false, "seed realistic multi-model demo runs on startup if absent")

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
		fmt.Fprintf(stderr, "evalboard: serve takes no positional arguments\n\n%s", usage)
		return 2
	}
	if *dbPath == "" {
		fmt.Fprintln(stderr, "evalboard: --db must not be empty")
		return 2
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: open store: %v\n", err)
		return 2
	}
	defer st.Close()

	if *demoMode {
		res, err := demo.Seed(context.Background(), st)
		if err != nil {
			fmt.Fprintf(stderr, "evalboard: seed demo data: %v\n", err)
			return 2
		}
		if res.RunsAdded > 0 {
			fmt.Fprintf(stdout, "seeded %d demo runs into %s\n", res.RunsAdded, *dbPath)
		}
	}

	apiSrv := server.New(server.Config{
		Store:          st,
		BenchDir:       *benchDir,
		DiscoveryRoots: importer.DefaultRoots(),
	})
	defer apiSrv.Close()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintf(stderr, "evalboard: listen %s: %v\n", *addr, err)
		return 2
	}
	httpSrv := &http.Server{
		Handler:           apiSrv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.Serve(ln)
	}()

	fmt.Fprintf(stdout, "evalboard listening on http://%s (db=%s, benchmarks=%s)\n", ln.Addr().String(), *dbPath, *benchDir)

	select {
	case <-ctx.Done():
		apiSrv.Cancel()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return 0
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(stderr, "evalboard: server error: %v\n", err)
			return 2
		}
		return 0
	}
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
	fmt.Fprintln(tw, "ID\tSUITE\tRUNNER\tMODEL\tSOURCE\tPASS\tTIME\tTOKENS\tSTARTED")
	for _, r := range runs {
		tokens := "-"
		if r.Usage.TotalTokens() > 0 {
			tokens = formatUsage(r.Usage)
		}
		passed := fmt.Sprintf("%d/%d", r.Passed, r.Total)
		if r.Ungraded {
			passed = "ungraded"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.ID, r.SuiteName, r.Runner, nonEmptyStr(r.Model, "-"), nonEmptyStr(r.Source, "cli"),
			passed, r.Duration.Round(time.Millisecond), tokens, r.StartedAt.Format(time.RFC3339))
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

	fmt.Fprintf(stdout, "Run #%d · %s · runner=%s model=%s", detail.ID, detail.SuiteName, detail.Runner, nonEmptyStr(detail.Model, "-"))
	if detail.Effort != "" {
		fmt.Fprintf(stdout, " effort=%s", detail.Effort)
	}
	if detail.Source != "" && detail.Source != "cli" {
		fmt.Fprintf(stdout, " source=%s", detail.Source)
	}
	if detail.Repo != "" {
		fmt.Fprintf(stdout, " repo=%s", detail.Repo)
	}
	fmt.Fprintf(stdout, " concurrency=%d\n", detail.Concurrency)
	fmt.Fprintf(stdout, "Started: %s · Duration: %s", detail.StartedAt.Format(time.RFC3339), detail.Duration.Round(time.Millisecond))
	if detail.Ungraded {
		fmt.Fprint(stdout, " · Ungraded")
	} else {
		fmt.Fprintf(stdout, " · %d/%d passed · %d failed · %d errored", detail.Passed, detail.Total, detail.Failed, detail.Errored)
	}
	if detail.Usage.TotalTokens() > 0 {
		fmt.Fprintf(stdout, " · %s", formatUsage(detail.Usage))
	}
	fmt.Fprintln(stdout)
	if rm := detail.ReviewMetrics; rm != nil {
		fmt.Fprintf(stdout, "Review: %d findings · %d valid / %d plausible / %d wrong · Recall %.1f%% · Wrong %.1f%%\n",
			rm.Findings, rm.Valid, rm.Plausible, rm.Wrong, rm.RecallPct, rm.WrongPct)
	}

	for _, c := range detail.Cases {
		status := c.Status
		if detail.Ungraded {
			status = "UNGRADED"
		}
		fmt.Fprintf(stdout, "\n[%s] %s (%s", status, c.CaseID, c.Duration)
		if c.Usage.TotalTokens() > 0 {
			fmt.Fprintf(stdout, ", %s", formatUsage(c.Usage))
		}
		fmt.Fprintln(stdout, ")")
		if c.ErrorMsg != "" {
			fmt.Fprintf(stdout, "  error: %s\n", c.ErrorMsg)
		}
		if c.Health.FailedToolCalls > 0 || c.Health.RetryLoops > 0 {
			fmt.Fprintf(stdout, "  health: %d failed tool calls, %d retry loops\n", c.Health.FailedToolCalls, c.Health.RetryLoops)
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
		for _, f := range c.Findings {
			loc := f.FilePath
			if loc != "" && f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", loc, f.Line)
			}
			fmt.Fprintf(stdout, "  finding [%-10s] %s", f.Label, f.Title)
			if loc != "" {
				fmt.Fprintf(stdout, " (%s)", loc)
			}
			if f.GroundTruthID != "" {
				fmt.Fprintf(stdout, " -> %s", f.GroundTruthID)
			}
			fmt.Fprintln(stdout)
		}
		for _, t := range c.Tags {
			if t.Note != "" {
				fmt.Fprintf(stdout, "  tag   [%s] %s\n", t.Tag, t.Note)
			} else {
				fmt.Fprintf(stdout, "  tag   [%s]\n", t.Tag)
			}
		}
		for _, sp := range c.Spans {
			failMark := ""
			if sp.Failed {
				failMark = " [FAILED]"
			}
			fmt.Fprintf(stdout, "  span  +%s %-4s %-16s (%s)%s\n", sp.Start, sp.Kind, sp.Name, sp.Duration, failMark)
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

func formatUsage(u trace.Usage) string {
	if u.CostUSD > 0 {
		return fmt.Sprintf("%d tok ($%.4f)", u.TotalTokens(), u.CostUSD)
	}
	return fmt.Sprintf("%d tok", u.TotalTokens())
}

func nonEmptyStr(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
