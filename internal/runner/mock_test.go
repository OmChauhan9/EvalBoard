package runner_test

import (
	"context"
	"slices"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/runner"
)

func TestMockReplaysScriptedResponse(t *testing.T) {
	c := bench.Case{ID: "a", Prompt: "p", Mock: &bench.MockResponse{
		Text: "done", ToolCalls: []string{"read_file", "search"}, LatencyMs: 900,
	}}
	mock, err := runner.Lookup("mock")
	if err != nil {
		t.Fatal(err)
	}
	out, err := mock.Run(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "done" || out.Duration.Milliseconds() != 900 {
		t.Errorf("output = %q in %v, want \"done\" in 900ms", out.Text, out.Duration)
	}
	if got := out.ToolCalls(); !slices.Equal(got, []string{"read_file", "search"}) {
		t.Errorf("tool calls = %v, want [read_file search]", got)
	}
}

func TestMockWithoutScriptCallsNoTools(t *testing.T) {
	mock, _ := runner.Lookup("mock")
	out, err := mock.Run(context.Background(), bench.Case{ID: "a", Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Text == "" || len(out.ToolCalls()) != 0 {
		t.Errorf("output = %+v, want some text and no tool calls", out)
	}
}

func TestLookupUnknownRunner(t *testing.T) {
	if _, err := runner.Lookup("gpt-9"); err == nil {
		t.Fatal("Lookup succeeded for an unknown runner")
	}
}
