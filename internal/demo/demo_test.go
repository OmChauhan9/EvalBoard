package demo_test

import (
	"context"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/demo"
	"github.com/OmChauhan9/evalboard/internal/store"
)

func TestSeedIsIdempotentAndPopulatesStandings(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	res1, err := demo.Seed(ctx, st)
	if err != nil {
		t.Fatalf("first Seed: %v", err)
	}
	if res1.Skipped || res1.RunsAdded < 6 {
		t.Fatalf("res1 = %+v, want >=6 runs added", res1)
	}

	res2, err := demo.Seed(ctx, st)
	if err != nil {
		t.Fatalf("second Seed: %v", err)
	}
	if !res2.Skipped || res2.RunsAdded != 0 {
		t.Errorf("second Seed should skip, got %+v", res2)
	}

	standings, err := st.Standings(ctx, store.RunFilter{})
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if len(standings) < 3 {
		t.Errorf("got %d variants in standings, want >= 3", len(standings))
	}

	ea, err := st.ErrorAnalysis(ctx, "")
	if err != nil {
		t.Fatalf("ErrorAnalysis: %v", err)
	}
	if len(ea.Tags) == 0 || ea.TotalRetryLoops == 0 {
		t.Errorf("expected seeded tags and retry loops, got %+v", ea)
	}
}
