// Package bench loads benchmark suites from YAML files.
package bench

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/review"
	"go.yaml.in/yaml/v3"
)

// Suite is a named list of cases loaded from one file.
type Suite struct {
	Name        string
	Description string
	Cases       []Case
}

// Case is one prompt and the checks its output must pass. Checks keep the
// order they appear in the file.
type Case struct {
	ID          string
	Prompt      string
	SandboxDir  string
	GroundTruth []review.GroundTruthBug
	Checks      []check.Check
	Mock        *MockResponse
}

// MockResponse scripts what the mock runner returns for a case. Real runners
// ignore it.
type MockResponse struct {
	Text         string            `yaml:"text"`
	ToolCalls    []string          `yaml:"tool_calls"`
	LatencyMs    int               `yaml:"latency_ms"`
	Files        map[string]string `yaml:"files"`
	InputTokens  int               `yaml:"input_tokens"`
	OutputTokens int               `yaml:"output_tokens"`
	CostUSD      float64           `yaml:"cost_usd"`
	Findings     []review.Finding  `yaml:"findings"`
}

type suiteFile struct {
	Name        string      `yaml:"name"`
	Description string      `yaml:"description"`
	Cases       []yaml.Node `yaml:"cases"`
}

type caseFile struct {
	ID          string    `yaml:"id"`
	Prompt      string    `yaml:"prompt"`
	Sandbox     string    `yaml:"sandbox"`
	GroundTruth yaml.Node `yaml:"ground_truth"`
	Checks      yaml.Node `yaml:"checks"`
	Mock        yaml.Node `yaml:"mock"`
}

var (
	suiteKeys       = []string{"name", "description", "cases"}
	caseKeys        = []string{"id", "prompt", "sandbox", "ground_truth", "checks", "mock"}
	mockKeys        = []string{"text", "tool_calls", "latency_ms", "files", "input_tokens", "output_tokens", "cost_usd", "findings"}
	groundTruthKeys = []string{"id", "title", "severity", "description"}
	findingKeys     = []string{"title", "detail", "file_path", "line", "label", "ground_truth_id"}
)

// Load reads and validates the suite at path. Every error names the file and
// YAML line, and the case when there is one, so the suite can be fixed
// without guessing.
func Load(path string) (Suite, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Suite{}, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Suite{}, fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Content) == 0 {
		return Suite{}, fmt.Errorf("%s: file is empty", path)
	}
	root := doc.Content[0]
	if err := strictKeys(path, root, "", suiteKeys); err != nil {
		return Suite{}, err
	}
	var f suiteFile
	if err := root.Decode(&f); err != nil {
		return Suite{}, errorAt(path, root, "", "%w", err)
	}
	if len(f.Cases) == 0 {
		return Suite{}, errorAt(path, root, "", "suite has no cases")
	}

	suiteDir := filepath.Dir(path)
	suite := Suite{Name: f.Name, Description: f.Description}
	firstSeen := map[string]int{}
	for i := range f.Cases {
		c, err := parseCase(path, suiteDir, &f.Cases[i], i)
		if err != nil {
			return Suite{}, err
		}
		if line, dup := firstSeen[c.ID]; dup {
			return Suite{}, errorAt(path, &f.Cases[i], caseLabel(c.ID, i), "duplicate id, first used on line %d", line)
		}
		firstSeen[c.ID] = f.Cases[i].Line
		suite.Cases = append(suite.Cases, c)
	}
	return suite, nil
}

func parseCase(path, suiteDir string, n *yaml.Node, index int) (Case, error) {
	var f caseFile
	if err := n.Decode(&f); err != nil {
		return Case{}, errorAt(path, n, caseLabel(f.ID, index), "%w", err)
	}
	label := caseLabel(f.ID, index)
	if err := strictKeys(path, n, label, caseKeys); err != nil {
		return Case{}, err
	}
	if f.ID == "" {
		return Case{}, errorAt(path, n, label, "missing id")
	}
	if f.Prompt == "" {
		return Case{}, errorAt(path, n, label, "missing prompt")
	}

	c := Case{ID: f.ID, Prompt: f.Prompt}
	if f.Sandbox != "" {
		resolved, err := resolveSandbox(suiteDir, f.Sandbox)
		if err != nil {
			return Case{}, errorAt(path, n, label, "sandbox: %w", err)
		}
		c.SandboxDir = resolved
	}
	if !isAbsent(&f.GroundTruth) {
		gt, err := parseGroundTruth(path, &f.GroundTruth, label)
		if err != nil {
			return Case{}, err
		}
		c.GroundTruth = gt
	}
	if !isAbsent(&f.Checks) {
		checks, err := parseChecks(path, &f.Checks, label)
		if err != nil {
			return Case{}, err
		}
		c.Checks = checks
	}
	if !isAbsent(&f.Mock) {
		mock, err := parseMock(path, &f.Mock, label)
		if err != nil {
			return Case{}, err
		}
		c.Mock = mock
	}
	return c, nil
}

func parseGroundTruth(path string, n *yaml.Node, label string) ([]review.GroundTruthBug, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, errorAt(path, n, label, "ground_truth must be a list of bugs")
	}
	seen := map[string]bool{}
	bugs := make([]review.GroundTruthBug, 0, len(n.Content))
	for _, item := range n.Content {
		if err := strictKeys(path, item, label, groundTruthKeys); err != nil {
			return nil, err
		}
		var bug review.GroundTruthBug
		if err := item.Decode(&bug); err != nil {
			return nil, errorAt(path, item, label, "ground_truth: %w", err)
		}
		if strings.TrimSpace(bug.ID) == "" {
			return nil, errorAt(path, item, label, "ground_truth bug missing id")
		}
		if strings.TrimSpace(bug.Title) == "" {
			return nil, errorAt(path, item, label, "ground_truth bug %q missing title", bug.ID)
		}
		if seen[bug.ID] {
			return nil, errorAt(path, item, label, "duplicate ground_truth bug id %q", bug.ID)
		}
		seen[bug.ID] = true
		bugs = append(bugs, bug)
	}
	return bugs, nil
}

func resolveSandbox(suiteDir, raw string) (string, error) {
	if !filepath.IsLocal(raw) {
		return "", fmt.Errorf("path %q must be a local relative path under the suite directory", raw)
	}
	resolved := filepath.Join(suiteDir, raw)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", raw)
	}
	return resolved, nil
}

func parseChecks(path string, n *yaml.Node, label string) ([]check.Check, error) {
	if n.Kind != yaml.MappingNode {
		return nil, errorAt(path, n, label, "checks must be a mapping of check kind to config")
	}
	var checks []check.Check
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if seen[key.Value] {
			return nil, errorAt(path, key, label, "check %s listed twice", key.Value)
		}
		seen[key.Value] = true
		c, err := check.Parse(key.Value, value)
		if err != nil {
			return nil, errorAt(path, key, label, "%w", err)
		}
		checks = append(checks, c)
	}
	return checks, nil
}

func parseMock(path string, n *yaml.Node, label string) (*MockResponse, error) {
	if err := strictKeys(path, n, label, mockKeys); err != nil {
		return nil, err
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == "findings" {
			seq := n.Content[i+1]
			if seq.Kind != yaml.SequenceNode {
				return nil, errorAt(path, seq, label, "mock findings must be a list")
			}
			for _, item := range seq.Content {
				if err := strictKeys(path, item, label, findingKeys); err != nil {
					return nil, err
				}
			}
		}
	}
	var m MockResponse
	if err := n.Decode(&m); err != nil {
		return nil, errorAt(path, n, label, "mock: %w", err)
	}
	if m.LatencyMs < 0 {
		return nil, errorAt(path, n, label, "mock latency_ms must not be negative")
	}
	if m.InputTokens < 0 || m.OutputTokens < 0 {
		return nil, errorAt(path, n, label, "mock tokens must not be negative")
	}
	if m.CostUSD < 0 {
		return nil, errorAt(path, n, label, "mock cost_usd must not be negative")
	}
	for rel := range m.Files {
		if rel == "" || !filepath.IsLocal(rel) {
			return nil, errorAt(path, n, label, "mock file path %q must be a local relative path", rel)
		}
	}
	for i := range m.Findings {
		if strings.TrimSpace(m.Findings[i].Title) == "" {
			return nil, errorAt(path, n, label, "mock finding #%d missing title", i+1)
		}
		lbl, err := review.ParseLabel(string(m.Findings[i].Label))
		if err != nil {
			return nil, errorAt(path, n, label, "mock finding #%d: %w", i+1, err)
		}
		m.Findings[i].Label = lbl
	}
	return &m, nil
}

func strictKeys(path string, n *yaml.Node, label string, allowed []string) error {
	if n.Kind != yaml.MappingNode {
		return errorAt(path, n, label, "want a mapping with keys %s", strings.Join(allowed, ", "))
	}
	for i := 0; i < len(n.Content); i += 2 {
		key := n.Content[i]
		if !slices.Contains(allowed, key.Value) {
			return errorAt(path, key, label, "unknown field %q (allowed: %s)", key.Value, strings.Join(allowed, ", "))
		}
	}
	return nil
}

func isAbsent(n *yaml.Node) bool {
	return n.Kind == 0 || n.ShortTag() == "!!null"
}

func caseLabel(id string, index int) string {
	if id == "" {
		return fmt.Sprintf("case #%d", index+1)
	}
	return fmt.Sprintf("case %q", id)
}

func errorAt(path string, n *yaml.Node, label, format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	if label == "" {
		return fmt.Errorf("%s:%d: %w", path, n.Line, err)
	}
	return fmt.Errorf("%s:%d: %s: %w", path, n.Line, label, err)
}
