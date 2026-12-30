package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/store"
)

func TestRunRuleFollowSuiteAndHistory(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "evalboard.db")

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "../../benchmarks/rule-follow.yaml", "--runner", "mock", "--concurrency", "3", "--db", dbPath}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit code %d, want 1 (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "5/7 passed · 2 failed · 0 errored") {
		t.Errorf("summary line missing from output:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "saved run #1") {
		t.Errorf("expected saved run #1 message:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"runs", "list", "--db", dbPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("runs list exit %d (stderr: %s)", code, stderr.String())
	}
	for _, want := range []string{"rule-follow", "mock", "5/7"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("runs list output missing %q:\n%s", want, stdout.String())
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"runs", "show", "1", "--db", dbPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("runs show exit %d (stderr: %s)", code, stderr.String())
	}
	for _, want := range []string{"Run #1 · rule-follow", "linkedin-note-with-portfolio", "max_chars", "span"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("runs show output missing %q:\n%s", want, stdout.String())
		}
	}
}

func TestRunCodeFixSuiteWithRealUnitTests(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "code-fix.db")

	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "../../benchmarks/code-fix.yaml", "--runner", "mock", "--concurrency", "3", "--db", dbPath}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit code %d, want 1 (stdout:\n%s\nstderr:\n%s)", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "2/3 passed · 1 failed · 0 errored") {
		t.Errorf("unexpected summary:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"runs", "show", "1", "--db", dbPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("runs show exit %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "diff:") || !strings.Contains(stdout.String(), "rate_limiter.py") {
		t.Errorf("expected sandbox diff in runs show:\n%s", stdout.String())
	}
}

func TestRunsListOnMissingDB(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"runs", "list", "--db", filepath.Join(t.TempDir(), "missing.db")}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code %d, want 0 (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "No runs recorded yet.") {
		t.Errorf("unexpected output: %q", stdout.String())
	}
}

func TestRunMissingFile(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "nope.yaml", "--runner", "mock", "--db", ""}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "nope.yaml") {
		t.Errorf("stderr does not name the missing file: %q", stderr.String())
	}
}

func TestRunUsageErrors(t *testing.T) {
	missingDB := filepath.Join(t.TempDir(), "missing.db")
	tests := [][]string{
		{},
		{"bogus"},
		{"run"},
		{"run", "a.yaml", "b.yaml"},
		{"run", "--", "a.yaml", "--runner", "mock"},
		{"run", "../../benchmarks/rule-follow.yaml", "--runner", "nope", "--db", ""},
		{"run", "../../benchmarks/rule-follow.yaml", "--concurrency", "0", "--db", ""},
		{"run", "../../benchmarks/rule-follow.yaml", "--timeout", "-1s", "--db", ""},
		{"run", "--bad-flag", "a.yaml"},
		{"runs"},
		{"runs", "bogus"},
		{"runs", "list", "extra"},
		{"runs", "list", "--limit", "0"},
		{"runs", "show"},
		{"runs", "show", "abc"},
		{"runs", "show", "99", "--db", missingDB},
	}
	for _, args := range tests {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) exit code %d, want 2 (stdout=%q stderr=%q)", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestRunnerGuardrails(t *testing.T) {
	noEnv := func(string) string { return "" }
	withKey := func(k string) string {
		if k == "ANTHROPIC_API_KEY" {
			return "sk-ant-test"
		}
		return ""
	}

	if err := runner.CheckGuardrail("mock", 8, false, noEnv); err != nil {
		t.Errorf("mock should always be allowed: %v", err)
	}
	if err := runner.CheckGuardrail("claude", 1, false, noEnv); err == nil {
		t.Error("expected claude without ANTHROPIC_API_KEY or --allow-cli-runner to be blocked")
	}
	if err := runner.CheckGuardrail("claude", 2, true, noEnv); err == nil {
		t.Error("expected parallel claude without ANTHROPIC_API_KEY to be blocked even with --allow-cli-runner")
	}
	if err := runner.CheckGuardrail("claude", 1, true, noEnv); err != nil {
		t.Errorf("expected sequential claude with --allow-cli-runner to pass: %v", err)
	}
	if err := runner.CheckGuardrail("claude", 4, false, withKey); err != nil {
		t.Errorf("expected claude with ANTHROPIC_API_KEY to pass: %v", err)
	}
	if err := runner.CheckGuardrail("agy", 1, false, noEnv); err != nil {
		t.Errorf("expected sequential agy to pass: %v", err)
	}
	if err := runner.CheckGuardrail("agy", 2, false, noEnv); err == nil {
		t.Error("expected parallel agy without --allow-cli-runner to be blocked")
	}
	if err := runner.CheckGuardrail("agy", 2, true, noEnv); err != nil {
		t.Errorf("expected parallel agy with --allow-cli-runner to pass: %v", err)
	}

	// Verify CLI surfaces the guardrail with exit code 2 when ANTHROPIC_API_KEY is unset.
	t.Setenv("ANTHROPIC_API_KEY", "")
	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "../../benchmarks/rule-follow.yaml", "--runner", "claude", "--db", ""}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "ANTHROPIC_API_KEY") {
		t.Errorf("cli guardrail = exit %d, stderr=%q; want exit 2 mentioning ANTHROPIC_API_KEY", code, stderr.String())
	}
}

func TestSeedAndImportCommands(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "evalboard.db")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"seed", "--db", dbPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("seed exit %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "seeded") {
		t.Errorf("seed output = %q", stdout.String())
	}

	// Idempotent second seed.
	stdout.Reset()
	if code := run([]string{"seed", "--db", dbPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("second seed exit %d", code)
	}
	if !strings.Contains(stdout.String(), "skipped") {
		t.Errorf("second seed output = %q", stdout.String())
	}

	// Import a local transcript graded against code-review.yaml.
	txPath := filepath.Join(t.TempDir(), "session.jsonl")
	tx := strings.Join([]string{
		`{"type":"USER_INPUT","created_at":"2026-12-28T10:00:00Z","content":"Review PR"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-28T10:00:02Z","model":"gemini-4-neon-high","input_tokens":500,"output_tokens":90,"content":"{\"findings\":[{\"title\":\"SQLi\",\"file_path\":\"h.go\",\"line\":3}]}"}`,
	}, "\n")
	if err := os.WriteFile(txPath, []byte(tx), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	code := run([]string{"import", txPath, "--suite", "../../benchmarks/code-review.yaml", "--case", "pr-go-sql-handler", "--db", dbPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("import exit %d (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	for _, want := range []string{"imported run #", "agy-transcript", "extracted 1 review findings"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("import output missing %q:\n%s", want, stdout.String())
		}
	}

	// Directory batch import with overrides and duplicate skipping (absolute + relative).
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(tx), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "s2.jsonl"), []byte(tx), 0o644)
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"import", dir, "--benchmark", "batch-demo", "--model", "custom-m", "--effort", "high", "--commit", "abc123", "--db", dbPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("dir import exit %d (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "2 imported · 0 skipped · 0 failed") || !strings.Contains(stdout.String(), "custom-m") {
		t.Errorf("dir import output = %q", stdout.String())
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs, err := st.ListRunsFiltered(t.Context(), store.RunFilter{Suite: "batch-demo", Limit: 5})
	if err != nil || len(runs) != 2 || runs[0].Model != "custom-m" || runs[0].Effort != "high" || runs[0].CommitSHA != "abc123" {
		t.Fatalf("saved batch runs = %+v, err=%v", runs, err)
	}
	t.Chdir(filepath.Dir(dir))
	stdout.Reset()
	if code := run([]string{"import", filepath.Base(dir), "--benchmark", "batch-demo", "--db", dbPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("repeat relative dir import exit %d", code)
	}
	if !strings.Contains(stdout.String(), "0 imported · 2 skipped · 0 failed") {
		t.Errorf("repeat relative dir import output = %q", stdout.String())
	}
}

func TestHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"run", "--help"}, {"runs", "--help"}, {"import", "--help"}, {"serve", "--help"}, {"seed", "--help"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Errorf("run(%q) exit code %d, want 0", args, code)
		}
		if !strings.Contains(stdout.String(), "usage:") {
			t.Errorf("run(%q) did not print usage: %q", args, stdout.String())
		}
	}
}
