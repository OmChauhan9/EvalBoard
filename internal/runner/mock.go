package runner

import (
	"context"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

// Mock replays each case's scripted mock block instead of calling a model.
// It never sleeps: span timings are synthesized from latency_ms, so the same
// case always yields the same trace.
type Mock struct{}

func (Mock) Name() string { return "mock" }

func (Mock) Run(ctx context.Context, c bench.Case) (trace.Output, error) {
	if err := ctx.Err(); err != nil {
		return trace.Output{}, err
	}
	reply := bench.MockResponse{Text: "Mock response for " + c.ID + "."}
	if c.Mock != nil {
		reply = *c.Mock
	}

	total := time.Duration(reply.LatencyMs) * time.Millisecond
	step := total / time.Duration(1+len(reply.ToolCalls))
	spans := []trace.Span{{
		Kind:     trace.SpanLLM,
		Name:     "mock-model",
		Duration: step,
		Input:    c.Prompt,
		Output:   reply.Text,
	}}
	for i, tool := range reply.ToolCalls {
		spans = append(spans, trace.Span{
			Kind:     trace.SpanTool,
			Name:     tool,
			Start:    time.Duration(i+1) * step,
			Duration: step,
		})
	}
	return trace.Output{Text: reply.Text, Spans: spans, Duration: total}, nil
}
