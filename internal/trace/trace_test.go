package trace_test

import (
	"testing"

	"github.com/OmChauhan9/evalboard/internal/trace"
)

func TestAnalyzeDetectsFailuresAndRetryLoops(t *testing.T) {
	out := trace.Output{
		Spans: []trace.Span{
			{Kind: trace.SpanLLM, Name: "model"},
			{Kind: trace.SpanTool, Name: "read_file", Input: `{"path":"a.go"}`, Output: "package a"},
			{Kind: trace.SpanTool, Name: "run_command", Input: `{"cmd":"go test"}`, Output: "exit status 1: fail", Failed: true},
			{Kind: trace.SpanTool, Name: "run_command", Input: `{"cmd":"go test"}`, Output: "exit status 1: fail", Failed: true},
			{Kind: trace.SpanTool, Name: "run_command", Input: `{"cmd":"go test"}`, Output: "exit status 1: fail", Failed: true},
			{Kind: trace.SpanTool, Name: "edit_file", Input: `{"path":"a.go"}`, Output: "Error: file not found"},
			{Kind: trace.SpanTool, Name: "edit_file", Input: `{"path":"b.go"}`, Output: "Error: file not found"},
			{Kind: trace.SpanTool, Name: "edit_file", Input: `{"path":"c.go"}`, Output: "Error: file not found"},
		},
	}

	h := trace.Analyze(out)
	if h.ToolCalls != 7 {
		t.Errorf("ToolCalls = %d, want 7", h.ToolCalls)
	}
	if h.FailedToolCalls != 6 {
		t.Errorf("FailedToolCalls = %d, want 6", h.FailedToolCalls)
	}
	if h.RetryLoops != 2 {
		t.Errorf("RetryLoops = %d, want 2 (identical run_command loop + 3x failing edit_file loop)", h.RetryLoops)
	}
}
