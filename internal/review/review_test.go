package review_test

import (
	"testing"

	"github.com/OmChauhan9/evalboard/internal/review"
)

func TestScoreComputesRecallAndWrongPct(t *testing.T) {
	findings := []review.Finding{
		{Title: "SQL injection", Label: review.LabelValid, GroundTruthID: "bug-1"},
		{Title: "Duplicate report of SQL injection", Label: review.LabelValid, GroundTruthID: "bug-1"},
		{Title: "Missing close", Label: review.LabelPlausible},
		{Title: "False alarm", Label: review.LabelWrong},
		{Title: "Needs review", Label: review.LabelUnreviewed},
	}

	m := review.Score(findings, 2)
	if m.Findings != 5 || m.Valid != 2 || m.Plausible != 1 || m.Wrong != 1 || m.Unreviewed != 1 {
		t.Fatalf("counts = %+v", m)
	}
	if m.MatchedTruth != 1 {
		t.Errorf("MatchedTruth = %d, want 1 (deduplicated ground_truth_id)", m.MatchedTruth)
	}
	if m.RecallPct != 50.0 {
		t.Errorf("RecallPct = %.1f, want 50.0", m.RecallPct)
	}
	if m.WrongPct != 25.0 {
		t.Errorf("WrongPct = %.1f, want 25.0 (1 wrong / 4 labeled)", m.WrongPct)
	}
}

func TestExtractFindingsFromFencedJSON(t *testing.T) {
	text := "Here are my findings:\n```json\n{\"findings\":[{\"title\":\"Race on map\",\"file_path\":\"cache.go\",\"line\":42,\"detail\":\"Unprotected write\"}]}\n```"
	got := review.ExtractFindings(text)
	if len(got) != 1 {
		t.Fatalf("got %d findings, want 1", len(got))
	}
	if got[0].Title != "Race on map" || got[0].FilePath != "cache.go" || got[0].Line != 42 || got[0].Label != review.LabelUnreviewed {
		t.Errorf("finding = %+v", got[0])
	}
}

func TestParseLabelRejectsUnknown(t *testing.T) {
	if _, err := review.ParseLabel("maybe"); err == nil {
		t.Fatal("ParseLabel accepted unknown value")
	}
}
