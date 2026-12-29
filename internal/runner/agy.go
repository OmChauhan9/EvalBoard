package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/trace"
)

// Agy runs cases through the locally authenticated Antigravity CLI (`agy`) in
// headless stream-json mode with safe accept-edits and OS sandbox flags.
type Agy struct {
	Binary string
	Model  string
	Effort string
}

func (*Agy) Name() string { return "agy" }

func (a *Agy) Run(ctx context.Context, bc bench.Case, workDir string) (trace.Output, error) {
	if err := ctx.Err(); err != nil {
		return trace.Output{}, err
	}
	bin := a.Binary
	if bin == "" {
		bin = "agy"
	}
	args := []string{
		"--output-format", "stream-json",
		"--mode", "accept-edits",
		"--sandbox",
		"--disable-slash-commands",
		"--no-server",
	}
	if a.Model != "" {
		args = append(args, "--model", a.Model)
	}
	if a.Effort != "" {
		args = append(args, "--effort", a.Effort)
	}
	// agy's --print takes the prompt directly as its flag value.
	args = append(args, "--print="+bc.Prompt)

	res := runCLI(ctx, workDir, bin, args)
	if ctx.Err() != nil {
		return trace.Output{}, ctx.Err()
	}

	out, parseErr := ParseAgyStream(bytes.NewReader(res.stdout), res.duration)
	if parseErr != nil {
		var cliErr *structuredCLIError
		if errors.As(parseErr, &cliErr) {
			return trace.Output{}, cliErr
		}
		if res.err != nil {
			return trace.Output{}, formatCLIError(bin, res)
		}
		return trace.Output{}, fmt.Errorf("parse agy stream: %w", parseErr)
	}
	if res.err != nil {
		return trace.Output{}, formatCLIError(bin, res)
	}
	if out.Model == "" {
		out.Model = a.Model
	}
	return out, nil
}

type agyEvent struct {
	Event      string         `json:"event"`
	Init       *agyInit       `json:"init"`
	StepUpdate *agyStepUpdate `json:"step_update"`
	Result     *agyResult     `json:"result"`
}

type agyInit struct {
	Model string `json:"model"`
}

type agyStepUpdate struct {
	StepIndex       int          `json:"step_index"`
	State           string       `json:"state"`
	StepType        string       `json:"step_type"`
	ToolName        string       `json:"tool_name"`
	TextDelta       string       `json:"text_delta"`
	DurationSeconds float64      `json:"duration_seconds"`
	Usage           *agyUsage    `json:"usage"`
	ToolInfo        *agyToolInfo `json:"tool_info"`
}

type agyToolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Output     string          `json:"output"`
	Error      *agyToolError   `json:"error"`
}

type agyToolError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type agyResult struct {
	Status          string    `json:"status"`
	Response        string    `json:"response"`
	Error           string    `json:"error"`
	DurationSeconds float64   `json:"duration_seconds"`
	Usage           *agyUsage `json:"usage"`
}

type agyUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

func (u *agyUsage) toTrace() trace.Usage {
	if u == nil {
		return trace.Usage{}
	}
	return trace.Usage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
	}
}

// ParseAgyStream decodes NDJSON output from `agy --output-format stream-json`
// into a trace.Output with LLM/tool spans, duration, and token usage.
func ParseAgyStream(r io.Reader, wall time.Duration) (trace.Output, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)

	var (
		out        trace.Output
		cursor     time.Duration
		stepText   = map[int]*strings.Builder{}
		allText    strings.Builder
		eventsSeen int
		sawResult  bool
	)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev agyEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		eventsSeen++

		switch ev.Event {
		case "init":
			if ev.Init != nil && ev.Init.Model != "" {
				out.Model = ev.Init.Model
			}
		case "step_update":
			u := ev.StepUpdate
			if u == nil {
				continue
			}
			if u.TextDelta != "" {
				b := stepText[u.StepIndex]
				if b == nil {
					b = &strings.Builder{}
					stepText[u.StepIndex] = b
				}
				b.WriteString(u.TextDelta)
				allText.WriteString(u.TextDelta)
			}
			if u.State != "DONE" {
				continue
			}
			dur := secondsToDuration(u.DurationSeconds)
			switch u.StepType {
			case "agent_response":
				var txt string
				if b := stepText[u.StepIndex]; b != nil {
					txt = b.String()
				}
				out.Spans = append(out.Spans, trace.Span{
					Kind:     trace.SpanLLM,
					Name:     nonEmpty(out.Model, "agy"),
					Start:    cursor,
					Duration: dur,
					Output:   txt,
					Usage:    u.Usage.toTrace(),
				})
				cursor += dur
			case "tool":
				name := u.ToolName
				var input, output string
				var failed bool
				if u.ToolInfo != nil {
					if name == "" {
						name = u.ToolInfo.Name
					}
					input = compactJSON(u.ToolInfo.Parameters)
					output = u.ToolInfo.Output
					if u.ToolInfo.Error != nil && u.ToolInfo.Error.Message != "" {
						failed = true
						if output != "" {
							output += "\n"
						}
						output += u.ToolInfo.Error.Type + ": " + u.ToolInfo.Error.Message
					}
				}
				out.Spans = append(out.Spans, trace.Span{
					Kind:     trace.SpanTool,
					Name:     name,
					Start:    cursor,
					Duration: dur,
					Input:    input,
					Output:   output,
					Failed:   failed,
				})
				cursor += dur
			}
		case "result":
			if ev.Result == nil {
				continue
			}
			sawResult = true
			if ev.Result.Status != "" && ev.Result.Status != "SUCCESS" {
				msg := strings.TrimSpace(ev.Result.Error)
				if msg == "" {
					msg = ev.Result.Status
				}
				return trace.Output{}, &structuredCLIError{msg: fmt.Sprintf("agy %s: %s", ev.Result.Status, msg)}
			}
			out.Text = ev.Result.Response
			if ev.Result.DurationSeconds > 0 {
				out.Duration = secondsToDuration(ev.Result.DurationSeconds)
			}
			out.Usage = ev.Result.Usage.toTrace()
		}
	}
	if err := scanner.Err(); err != nil {
		return trace.Output{}, err
	}
	if eventsSeen == 0 || !sawResult {
		return trace.Output{}, fmt.Errorf("incomplete stream (saw %d events, result=%v)", eventsSeen, sawResult)
	}
	if out.Text == "" {
		out.Text = allText.String()
	}
	if out.Duration == 0 {
		out.Duration = wall
	}
	return out, nil
}

func secondsToDuration(sec float64) time.Duration {
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return 0
	}
	return time.Duration(math.Round(sec * float64(time.Second)))
}
