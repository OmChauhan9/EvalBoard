package check

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/OmChauhan9/evalboard/internal/trace"
	"go.yaml.in/yaml/v3"
)

const (
	defaultTestsTimeout = 60 * time.Second
	maxTestOutputBytes  = 64 << 10
	maxDetailLen        = 240
)

type maxChars struct{ limit int }

func parseMaxChars(n *yaml.Node) (Check, error) {
	limit, err := nonNegativeInt(n)
	if err != nil {
		return nil, err
	}
	return maxChars{limit}, nil
}

func (maxChars) Kind() string { return "max_chars" }

func (c maxChars) Grade(_ context.Context, out trace.Output) Verdict {
	n := utf8.RuneCountInString(out.Text)
	if n > c.limit {
		return fail(c.Kind(), "%d chars > %d", n, c.limit)
	}
	return pass(c.Kind())
}

type mustCallTool struct{ tools []string }

func parseMustCallTool(n *yaml.Node) (Check, error) {
	tools, err := stringOrList(n)
	if err != nil {
		return nil, err
	}
	return mustCallTool{tools}, nil
}

func (mustCallTool) Kind() string { return "must_call_tool" }

func (c mustCallTool) Grade(_ context.Context, out trace.Output) Verdict {
	called := out.ToolCalls()
	var missing []string
	for _, t := range c.tools {
		if !slices.Contains(called, t) {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		return fail(c.Kind(), "never called %s", strings.Join(missing, ", "))
	}
	return pass(c.Kind())
}

type forbiddenTool struct{ tools []string }

func parseForbiddenTool(n *yaml.Node) (Check, error) {
	tools, err := stringOrList(n)
	if err != nil {
		return nil, err
	}
	return forbiddenTool{tools}, nil
}

func (forbiddenTool) Kind() string { return "forbidden_tool" }

func (c forbiddenTool) Grade(_ context.Context, out trace.Output) Verdict {
	called := out.ToolCalls()
	var hit []string
	for _, t := range c.tools {
		if slices.Contains(called, t) {
			hit = append(hit, t)
		}
	}
	if len(hit) > 0 {
		return fail(c.Kind(), "called %s", strings.Join(hit, ", "))
	}
	return pass(c.Kind())
}

type toolOrder struct{ tools []string }

func parseToolOrder(n *yaml.Node) (Check, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("want a list of at least two tool names, got %s", describe(n))
	}
	tools, err := stringOrList(n)
	if err != nil {
		return nil, err
	}
	if len(tools) < 2 {
		return nil, fmt.Errorf("want at least two tool names, got %d", len(tools))
	}
	seen := map[string]bool{}
	for _, t := range tools {
		if seen[t] {
			return nil, fmt.Errorf("duplicate tool %q", t)
		}
		seen[t] = true
	}
	return toolOrder{tools}, nil
}

func (toolOrder) Kind() string { return "tool_order" }

func (c toolOrder) Grade(_ context.Context, out trace.Output) Verdict {
	called := out.ToolCalls()
	indices := make([]int, len(c.tools))
	for i, t := range c.tools {
		idx := slices.Index(called, t)
		if idx < 0 {
			return fail(c.Kind(), "never called %s", t)
		}
		indices[i] = idx
	}
	for i := 0; i+1 < len(indices); i++ {
		if indices[i] > indices[i+1] {
			return fail(c.Kind(), "%s called before %s", c.tools[i+1], c.tools[i])
		}
	}
	return pass(c.Kind())
}

type regexMatch struct{ patterns []*regexp.Regexp }

func parseRegex(n *yaml.Node) (Check, error) {
	sources, err := stringOrList(n)
	if err != nil {
		return nil, err
	}
	patterns := make([]*regexp.Regexp, 0, len(sources))
	for _, s := range sources {
		re, err := regexp.Compile(s)
		if err != nil {
			return nil, fmt.Errorf("invalid regex %q: %w", s, err)
		}
		patterns = append(patterns, re)
	}
	return regexMatch{patterns}, nil
}

func (regexMatch) Kind() string { return "regex" }

func (c regexMatch) Grade(_ context.Context, out trace.Output) Verdict {
	for _, re := range c.patterns {
		if !re.MatchString(out.Text) {
			return fail(c.Kind(), "output does not match %s", re)
		}
	}
	return pass(c.Kind())
}

type forbiddenRegex struct{ patterns []*regexp.Regexp }

func parseForbiddenRegex(n *yaml.Node) (Check, error) {
	sources, err := stringOrList(n)
	if err != nil {
		return nil, err
	}
	patterns := make([]*regexp.Regexp, 0, len(sources))
	for _, s := range sources {
		re, err := regexp.Compile(s)
		if err != nil {
			return nil, fmt.Errorf("invalid regex %q: %w", s, err)
		}
		patterns = append(patterns, re)
	}
	return forbiddenRegex{patterns}, nil
}

func (forbiddenRegex) Kind() string { return "forbidden_regex" }

func (c forbiddenRegex) Grade(_ context.Context, out trace.Output) Verdict {
	for _, re := range c.patterns {
		if re.MatchString(out.Text) {
			return fail(c.Kind(), "output matches %s", re)
		}
	}
	return pass(c.Kind())
}

type maxLatency struct{ limit time.Duration }

func parseMaxLatency(n *yaml.Node) (Check, error) {
	ms, err := nonNegativeInt(n)
	if err != nil {
		return nil, err
	}
	return maxLatency{time.Duration(ms) * time.Millisecond}, nil
}

func (maxLatency) Kind() string { return "max_latency_ms" }

func (c maxLatency) Grade(_ context.Context, out trace.Output) Verdict {
	if out.Duration > c.limit {
		return fail(c.Kind(), "took %s > %dms", out.Duration, c.limit.Milliseconds())
	}
	return pass(c.Kind())
}

type testsPass struct {
	cmd     string
	timeout time.Duration
}

func parseTestsPass(n *yaml.Node) (Check, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.ShortTag() != "!!str" || strings.TrimSpace(n.Value) == "" {
			return nil, fmt.Errorf("want a command string or mapping {cmd, timeout_ms}, got %s", describe(n))
		}
		return testsPass{cmd: n.Value, timeout: defaultTestsTimeout}, nil
	case yaml.MappingNode:
		var cmdStr string
		timeout := defaultTestsTimeout
		for i := 0; i < len(n.Content); i += 2 {
			key, val := n.Content[i], n.Content[i+1]
			switch key.Value {
			case "cmd":
				if val.Kind != yaml.ScalarNode || val.ShortTag() != "!!str" || strings.TrimSpace(val.Value) == "" {
					return nil, fmt.Errorf("cmd must be a non-empty string, got %s", describe(val))
				}
				cmdStr = val.Value
			case "timeout_ms":
				ms, err := nonNegativeInt(val)
				if err != nil || ms == 0 {
					return nil, fmt.Errorf("timeout_ms must be a positive integer")
				}
				timeout = time.Duration(ms) * time.Millisecond
			default:
				return nil, fmt.Errorf("unknown field %q (allowed: cmd, timeout_ms)", key.Value)
			}
		}
		if cmdStr == "" {
			return nil, fmt.Errorf("missing cmd")
		}
		return testsPass{cmd: cmdStr, timeout: timeout}, nil
	default:
		return nil, fmt.Errorf("want a command string or mapping {cmd, timeout_ms}, got %s", describe(n))
	}
}

func (testsPass) Kind() string { return "tests_pass" }

func (c testsPass) Grade(ctx context.Context, out trace.Output) Verdict {
	if out.SandboxDir == "" {
		return fail(c.Kind(), "no sandbox directory")
	}
	runCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "sh", "-c", c.cmd)
	cmd.Dir = out.SandboxDir
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	buf := &limitedBuffer{max: maxTestOutputBytes}
	cmd.Stdout = buf
	cmd.Stderr = buf

	err := cmd.Run()
	if err == nil {
		return pass(c.Kind())
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fail(c.Kind(), "case timed out")
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return fail(c.Kind(), "timed out after %s", c.timeout)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return fail(c.Kind(), "canceled")
	}
	summary := summarizeOutput(buf.String())
	if summary == "" {
		return fail(c.Kind(), "%v", err)
	}
	return fail(c.Kind(), "%v: %s", err, summary)
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			l.buf.Write(p[:rem])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string { return l.buf.String() }

func summarizeOutput(raw string) string {
	var all, nonFrames []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		all = append(all, line)
		if !strings.HasPrefix(line, "at ") {
			nonFrames = append(nonFrames, line)
		}
	}
	lines := nonFrames
	if len(lines) == 0 {
		lines = all
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > 2 {
		lines = lines[len(lines)-2:]
	}
	joined := strings.Join(lines, " | ")
	if len(joined) > maxDetailLen {
		return joined[:maxDetailLen-3] + "..."
	}
	return joined
}
