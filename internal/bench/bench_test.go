package bench_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

func writeSuite(t *testing.T, yaml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "suite.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadValidSuite(t *testing.T) {
	path := writeSuite(t, `
name: demo
description: two cases
cases:
  - id: short-note
    prompt: Write a short note.
    checks:
      max_chars: 10
      must_call_tool: read_file
      forbidden_tool: [send_message, send_email]
    mock:
      text: hi
      tool_calls: [read_file]
      latency_ms: 250
  - id: no-checks
    prompt: Say anything.
`)
	suite, err := bench.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if suite.Name != "demo" || suite.Description != "two cases" {
		t.Errorf("suite = %q/%q, want demo/two cases", suite.Name, suite.Description)
	}
	if len(suite.Cases) != 2 {
		t.Fatalf("got %d cases, want 2", len(suite.Cases))
	}

	c := suite.Cases[0]
	if c.ID != "short-note" || c.Prompt != "Write a short note." {
		t.Errorf("case = %q/%q", c.ID, c.Prompt)
	}
	var kinds []string
	for _, ch := range c.Checks {
		kinds = append(kinds, ch.Kind())
	}
	if got, want := strings.Join(kinds, ","), "max_chars,must_call_tool,forbidden_tool"; got != want {
		t.Errorf("check order = %s, want %s", got, want)
	}
	if c.Mock == nil || c.Mock.Text != "hi" || c.Mock.LatencyMs != 250 || len(c.Mock.ToolCalls) != 1 {
		t.Errorf("mock = %+v", c.Mock)
	}

	long := trace.Output{Text: "far more than ten characters"}
	if c.Checks[0].Grade(context.Background(), long).Pass {
		t.Error("max_chars: 10 passed a 28-char output")
	}

	if got := suite.Cases[1]; len(got.Checks) != 0 || got.Mock != nil {
		t.Errorf("no-checks case = %+v, want no checks and no mock", got)
	}
}

func TestLoadSandboxAndMockFiles(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixtures", "demo")
	if err := os.MkdirAll(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "suite.yaml")
	err := os.WriteFile(path, []byte(`
name: code-fix
cases:
  - id: fix-it
    prompt: Fix the bug.
    sandbox: fixtures/demo
    checks:
      tests_pass: "true"
    mock:
      text: fixed
      latency_ms: 50
      input_tokens: 120
      output_tokens: 45
      cost_usd: 0.002
      files:
        app.py: "print('ok')\n"
`), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	suite, err := bench.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	c := suite.Cases[0]
	if c.SandboxDir != fixture {
		t.Errorf("SandboxDir = %q, want %q", c.SandboxDir, fixture)
	}
	if c.Mock.Files["app.py"] != "print('ok')\n" || c.Mock.InputTokens != 120 || c.Mock.OutputTokens != 45 {
		t.Errorf("mock = %+v", c.Mock)
	}
}

func TestLoadErrorsNameTheCase(t *testing.T) {
	tests := []struct {
		name string
		yaml string
	}{
		{"unknown check kind", `
cases:
  - id: the-case
    prompt: p
    checks:
      max_words: 5
`},
		{"unknown case field", `
cases:
  - id: the-case
    promt: typo
    prompt: p
`},
		{"unknown mock field", `
cases:
  - id: the-case
    prompt: p
    mock:
      txt: hi
`},
		{"bad regex", `
cases:
  - id: the-case
    prompt: p
    checks:
      regex: '(unclosed'
`},
		{"duplicate ids", `
cases:
  - id: the-case
    prompt: p
  - id: the-case
    prompt: q
`},
		{"missing prompt", `
cases:
  - id: the-case
`},
		{"duplicate check kind", `
cases:
  - id: the-case
    prompt: p
    checks:
      max_chars: 5
      max_chars: 6
`},
		{"checks not a mapping", `
cases:
  - id: the-case
    prompt: p
    checks: [max_chars]
`},
		{"negative mock latency", `
cases:
  - id: the-case
    prompt: p
    mock:
      latency_ms: -1
`},
		{"missing sandbox dir", `
cases:
  - id: the-case
    prompt: p
    sandbox: does-not-exist
`},
		{"absolute sandbox path", `
cases:
  - id: the-case
    prompt: p
    sandbox: /tmp
`},
		{"escaping mock file path", `
cases:
  - id: the-case
    prompt: p
    mock:
      files:
        ../escape.txt: bad
`},
		{"negative mock tokens", `
cases:
  - id: the-case
    prompt: p
    mock:
      input_tokens: -1
`},
		{"type error preserves case id", `
cases:
  - id: the-case
    prompt: [not, a, string]
`},
		{"duplicate ground_truth id", `
cases:
  - id: the-case
    prompt: p
    ground_truth:
      - id: b1
        title: bug one
      - id: b1
        title: bug two
`},
		{"invalid mock finding label", `
cases:
  - id: the-case
    prompt: p
    mock:
      text: ok
      findings:
        - title: issue
          label: bogus
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := bench.Load(writeSuite(t, tt.yaml))
			if err == nil {
				t.Fatal("Load succeeded, want error")
			}
			if !strings.Contains(err.Error(), "the-case") {
				t.Errorf("error %q does not name case the-case", err)
			}
		})
	}
}

func TestLoadRejectsSuiteLevelProblems(t *testing.T) {
	tests := []struct {
		name string
		yaml string
	}{
		{"empty file", ""},
		{"no cases", "name: empty\ncases: []\n"},
		{"unknown suite field", "name: x\ncase:\n  - id: a\n    prompt: p\n"},
		{"missing id", "cases:\n  - prompt: p\n"},
		{"not yaml", "cases: [unclosed\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSuite(t, tt.yaml)
			_, err := bench.Load(path)
			if err == nil {
				t.Fatal("Load succeeded, want error")
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the file", err)
			}
		})
	}
}

func TestLoadCodeReviewSuite(t *testing.T) {
	suite, err := bench.Load("../../benchmarks/code-review.yaml")
	if err != nil {
		t.Fatalf("Load code-review.yaml: %v", err)
	}
	if suite.Name != "code-review" || len(suite.Cases) != 4 {
		t.Fatalf("suite = %q (%d cases), want code-review with 4 cases", suite.Name, len(suite.Cases))
	}
	if len(suite.Cases[0].GroundTruth) != 3 || len(suite.Cases[0].Mock.Findings) != 3 {
		t.Errorf("case 0 ground_truth=%d findings=%d, want 3/3", len(suite.Cases[0].GroundTruth), len(suite.Cases[0].Mock.Findings))
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := bench.Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("Load succeeded on a missing file")
	}
}
