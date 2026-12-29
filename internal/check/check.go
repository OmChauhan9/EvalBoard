// Package check grades a trace.Output against deterministic rules.
package check

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/OmChauhan9/evalboard/internal/trace"
	"go.yaml.in/yaml/v3"
)

// Check is one rule a case's output must satisfy.
type Check interface {
	// Kind is the YAML key that configures this check, such as "max_chars".
	Kind() string
	Grade(ctx context.Context, out trace.Output) Verdict
}

// Verdict is the result of grading one check. Detail explains a failure and
// is empty when the check passes.
type Verdict struct {
	Check  string
	Pass   bool
	Detail string
}

type parseFunc func(*yaml.Node) (Check, error)

var parsers = map[string]parseFunc{
	"max_chars":       parseMaxChars,
	"must_call_tool":  parseMustCallTool,
	"forbidden_tool":  parseForbiddenTool,
	"tool_order":      parseToolOrder,
	"forbidden_regex": parseForbiddenRegex,
	"regex":           parseRegex,
	"max_latency_ms":  parseMaxLatency,
	"tests_pass":      parseTestsPass,
}

// Parse builds the check named by kind from its YAML value. It returns an
// error for an unknown kind or a value of the wrong type or range.
func Parse(kind string, value *yaml.Node) (Check, error) {
	parse, ok := parsers[kind]
	if !ok {
		known := slices.Sorted(maps.Keys(parsers))
		return nil, fmt.Errorf("unknown check kind %q (known: %s)", kind, strings.Join(known, ", "))
	}
	c, err := parse(value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", kind, err)
	}
	return c, nil
}

func pass(kind string) Verdict {
	return Verdict{Check: kind, Pass: true}
}

func fail(kind, format string, args ...any) Verdict {
	return Verdict{Check: kind, Detail: fmt.Sprintf(format, args...)}
}

func nonNegativeInt(n *yaml.Node) (int, error) {
	var v int
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" || n.Decode(&v) != nil {
		return 0, fmt.Errorf("want a non-negative integer, got %s", describe(n))
	}
	if v < 0 {
		return 0, fmt.Errorf("want a non-negative integer, got %d", v)
	}
	return v, nil
}

func stringOrList(n *yaml.Node) ([]string, error) {
	items := []*yaml.Node{n}
	if n.Kind == yaml.SequenceNode {
		items = n.Content
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("want a string or a list of strings, got an empty list")
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" || item.Value == "" {
			return nil, fmt.Errorf("want a string or a list of strings, got %s", describe(item))
		}
		values = append(values, item.Value)
	}
	return values, nil
}

func describe(n *yaml.Node) string {
	switch n.Kind {
	case yaml.SequenceNode:
		return "a list"
	case yaml.MappingNode:
		return "a mapping"
	}
	return fmt.Sprintf("%q", n.Value)
}
