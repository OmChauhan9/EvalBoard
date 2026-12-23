package check

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OmChauhan9/evalboard/internal/trace"
	"go.yaml.in/yaml/v3"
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

func (c maxChars) Grade(out trace.Output) Verdict {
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

func (c mustCallTool) Grade(out trace.Output) Verdict {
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

func (c forbiddenTool) Grade(out trace.Output) Verdict {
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

func (c regexMatch) Grade(out trace.Output) Verdict {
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

func (c forbiddenRegex) Grade(out trace.Output) Verdict {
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

func (c maxLatency) Grade(out trace.Output) Verdict {
	if out.Duration > c.limit {
		return fail(c.Kind(), "took %s > %dms", out.Duration, c.limit.Milliseconds())
	}
	return pass(c.Kind())
}
