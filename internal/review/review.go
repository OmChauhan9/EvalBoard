// Package review implements Theo-style code review scoring (Valid, Plausible,
// Wrong, Recall, Wrong%) and ground-truth rubric matching.
package review

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Label classifies a single code review finding during triage.
type Label string

const (
	LabelUnreviewed Label = "unreviewed"
	LabelValid      Label = "valid"
	LabelPlausible  Label = "plausible"
	LabelWrong      Label = "wrong"
)

// ParseLabel validates and normalizes a finding triage label.
func ParseLabel(s string) (Label, error) {
	switch Label(strings.ToLower(strings.TrimSpace(s))) {
	case "", LabelUnreviewed:
		return LabelUnreviewed, nil
	case LabelValid:
		return LabelValid, nil
	case LabelPlausible:
		return LabelPlausible, nil
	case LabelWrong:
		return LabelWrong, nil
	default:
		return "", fmt.Errorf("invalid finding label %q (allowed: unreviewed, valid, plausible, wrong)", s)
	}
}

// GroundTruthBug describes a curated known bug in a Code Review benchmark case.
type GroundTruthBug struct {
	ID          string `json:"id" yaml:"id"`
	Title       string `json:"title" yaml:"title"`
	Severity    string `json:"severity,omitempty" yaml:"severity"`
	Description string `json:"description,omitempty" yaml:"description"`
}

// Finding is one issue reported by a model during a review case.
type Finding struct {
	ID            int64  `json:"id,omitempty"`
	CaseResultID  int64  `json:"case_result_id,omitempty"`
	Title         string `json:"title" yaml:"title"`
	Detail        string `json:"detail,omitempty" yaml:"detail"`
	FilePath      string `json:"file_path,omitempty" yaml:"file_path"`
	Line          int    `json:"line,omitempty" yaml:"line"`
	Label         Label  `json:"label" yaml:"label"`
	GroundTruthID string `json:"ground_truth_id,omitempty" yaml:"ground_truth_id"`
}

// Metrics summarizes review quality across one or more cases.
type Metrics struct {
	Findings     int     `json:"findings"`
	Valid        int     `json:"valid"`
	Plausible    int     `json:"plausible"`
	Wrong        int     `json:"wrong"`
	Unreviewed   int     `json:"unreviewed"`
	GroundTruth  int     `json:"ground_truth"`
	MatchedTruth int     `json:"matched_truth"`
	RecallPct    float64 `json:"recall_pct"`
	WrongPct     float64 `json:"wrong_pct"`
}

// Score computes Valid/Plausible/Wrong counts, Wrong%, and Recall% against a
// curated ground-truth bug count. Multiple valid findings pointing to the same
// ground_truth_id count once toward recall.
func Score(findings []Finding, groundTruthCount int) Metrics {
	m := Metrics{
		Findings:    len(findings),
		GroundTruth: groundTruthCount,
	}
	matched := map[string]bool{}
	for _, f := range findings {
		switch f.Label {
		case LabelValid:
			m.Valid++
			if f.GroundTruthID != "" {
				matched[f.GroundTruthID] = true
			}
		case LabelPlausible:
			m.Plausible++
		case LabelWrong:
			m.Wrong++
		default:
			m.Unreviewed++
		}
	}
	m.MatchedTruth = len(matched)
	if groundTruthCount > 0 && m.MatchedTruth > groundTruthCount {
		m.MatchedTruth = groundTruthCount
	}
	if groundTruthCount > 0 {
		m.RecallPct = round1(float64(m.MatchedTruth) / float64(groundTruthCount) * 100)
	}
	if labeled := m.Valid + m.Plausible + m.Wrong; labeled > 0 {
		m.WrongPct = round1(float64(m.Wrong) / float64(labeled) * 100)
	}
	return m
}

// Aggregate merges per-case Metrics into a benchmark-level summary.
func Aggregate(items []Metrics) Metrics {
	var total Metrics
	for _, m := range items {
		total.Findings += m.Findings
		total.Valid += m.Valid
		total.Plausible += m.Plausible
		total.Wrong += m.Wrong
		total.Unreviewed += m.Unreviewed
		total.GroundTruth += m.GroundTruth
		total.MatchedTruth += m.MatchedTruth
	}
	if total.GroundTruth > 0 {
		total.RecallPct = round1(float64(total.MatchedTruth) / float64(total.GroundTruth) * 100)
	}
	if labeled := total.Valid + total.Plausible + total.Wrong; labeled > 0 {
		total.WrongPct = round1(float64(total.Wrong) / float64(labeled) * 100)
	}
	return total
}

// ExtractFindings parses review findings from JSON (`{"findings":[...]}`) or
// JSON arrays embedded in model output so live and imported reviews can be
// triaged immediately. Returns nil if the output has no structured findings.
func ExtractFindings(text string) []Finding {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	candidate := extractJSONBlock(trimmed)
	if candidate == "" {
		return nil
	}

	var envelope struct {
		Findings []Finding `json:"findings"`
	}
	if err := json.Unmarshal([]byte(candidate), &envelope); err == nil && len(envelope.Findings) > 0 {
		return normalizeFindings(envelope.Findings)
	}
	var list []Finding
	if err := json.Unmarshal([]byte(candidate), &list); err == nil && len(list) > 0 {
		return normalizeFindings(list)
	}
	return nil
}

func extractJSONBlock(s string) string {
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		return s
	}
	start := strings.Index(s, "```json")
	if start >= 0 {
		rest := s[start+len("```json"):]
		if end := strings.Index(rest, "```"); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	return ""
}

func normalizeFindings(in []Finding) []Finding {
	var out []Finding
	for _, f := range in {
		f.Title = strings.TrimSpace(f.Title)
		if f.Title == "" {
			continue
		}
		if lbl, err := ParseLabel(string(f.Label)); err == nil {
			f.Label = lbl
		} else {
			f.Label = LabelUnreviewed
		}
		out = append(out, f)
	}
	return out
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}
