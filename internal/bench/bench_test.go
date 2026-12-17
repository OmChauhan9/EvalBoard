package bench_test

import (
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
	if c.Checks[0].Grade(long).Pass {
		t.Error("max_chars: 10 passed a 28-char output")
	}

	if got := suite.Cases[1]; len(got.Checks) != 0 || got.Mock != nil {
		t.Errorf("no-checks case = %+v, want no checks and no mock", got)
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

func TestLoadMissingFile(t *testing.T) {
	if _, err := bench.Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("Load succeeded on a missing file")
	}
}
