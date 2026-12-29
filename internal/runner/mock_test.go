package runner_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/runner"
)

func TestMockReplaysScriptedResponseAndFiles(t *testing.T) {
	dir := t.TempDir()
	c := bench.Case{ID: "a", Prompt: "p", Mock: &bench.MockResponse{
		Text:         "done",
		ToolCalls:    []string{"read_file", "search"},
		LatencyMs:    900,
		InputTokens:  300,
		OutputTokens: 75,
		CostUSD:      0.004,
		Files:        map[string]string{"sub/fix.py": "ok = True\n"},
	}}
	mock, err := runner.Lookup("mock")
	if err != nil {
		t.Fatal(err)
	}
	out, err := mock.Run(context.Background(), c, dir)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "done" || out.Duration.Milliseconds() != 900 {
		t.Errorf("output = %q in %v, want \"done\" in 900ms", out.Text, out.Duration)
	}
	if got := out.ToolCalls(); !slices.Equal(got, []string{"read_file", "search"}) {
		t.Errorf("tool calls = %v, want [read_file search]", got)
	}
	if out.Usage.InputTokens != 300 || out.Usage.OutputTokens != 75 || out.Usage.CostUSD != 0.004 {
		t.Errorf("usage = %+v", out.Usage)
	}
	gotFile, err := os.ReadFile(filepath.Join(dir, "sub", "fix.py"))
	if err != nil {
		t.Fatalf("expected mock file in sandbox: %v", err)
	}
	if string(gotFile) != "ok = True\n" {
		t.Errorf("sandbox file = %q", gotFile)
	}
}

func TestMockWithoutScriptCallsNoTools(t *testing.T) {
	mock, _ := runner.Lookup("mock")
	out, err := mock.Run(context.Background(), bench.Case{ID: "a", Prompt: "p"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.Text == "" || len(out.ToolCalls()) != 0 {
		t.Errorf("output = %+v, want some text and no tool calls", out)
	}
}

func TestLookupRegisteredRunners(t *testing.T) {
	for _, name := range []string{"mock", "claude", "agy"} {
		r, err := runner.New(name, runner.Config{Model: "m", Effort: "high"})
		if err != nil {
			t.Errorf("New(%q): %v", name, err)
		}
		if r.Name() != name {
			t.Errorf("Name() = %q, want %q", r.Name(), name)
		}
	}
	if _, err := runner.Lookup("gpt-9"); err == nil {
		t.Fatal("Lookup succeeded for an unknown runner")
	}
}
