package server_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/OmChauhan9/evalboard/internal/demo"
	"github.com/OmChauhan9/evalboard/internal/importer"
	"github.com/OmChauhan9/evalboard/internal/review"
	"github.com/OmChauhan9/evalboard/internal/server"
	"github.com/OmChauhan9/evalboard/internal/store"
)

func newTestServer(t *testing.T, roots []importer.DiscoveryRoot) (*httptest.Server, *store.Store, *server.Server) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{
		Store:          st,
		BenchDir:       "../../benchmarks",
		DiscoveryRoots: roots,
		Getenv:         func(string) string { return "" },
	})
	ts := httptest.NewServer(srv)
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
		_ = st.Close()
	})
	return ts, st, srv
}

func TestRunSSEStreamAndReadBack(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)

	// Start an async mock run of code-review.yaml.
	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(`{"suite":"code-review","runner":"mock","concurrency":2}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/runs status = %d, want 202", resp.StatusCode)
	}
	var started struct {
		JobID     string `json:"job_id"`
		StreamURL string `json:"stream_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&started); err != nil {
		t.Fatal(err)
	}
	if started.JobID == "" || started.StreamURL == "" {
		t.Fatalf("started = %+v", started)
	}

	// Stream SSE events until run_completed.
	sseResp, err := http.Get(ts.URL + started.StreamURL)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	if ct := sseResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	var (
		events       []server.StreamEvent
		completedRun int64
	)
	sc := bufio.NewScanner(sseResp.Body)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev server.StreamEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("bad SSE JSON %q: %v", line, err)
		}
		events = append(events, ev)
		if ev.Type == "run_completed" {
			completedRun = ev.RunID
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("SSE read: %v", err)
	}
	if completedRun == 0 {
		t.Fatalf("did not receive run_completed with run_id; got %+v", events)
	}

	// Verify persisted run is readable via GET /api/runs/{id} with review metrics.
	runResp, err := http.Get(ts.URL + "/api/runs/1")
	if err != nil {
		t.Fatal(err)
	}
	defer runResp.Body.Close()
	if runResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/runs/1 status = %d", runResp.StatusCode)
	}
	var detail store.RunDetail
	if err := json.NewDecoder(runResp.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.SuiteName != "code-review" || len(detail.Cases) != 4 || detail.ReviewMetrics == nil {
		t.Errorf("detail = suite:%q cases:%d metrics:%+v", detail.SuiteName, len(detail.Cases), detail.ReviewMetrics)
	}
}

func TestStartRunEnforcesToSGuardrailAndRejectsTraversal(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)

	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(`{"suite":"rule-follow","runner":"claude"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("claude without API key status = %d, want 400", resp.StatusCode)
	}

	resp2, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(`{"suite":"../go.mod","runner":"mock"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadRequest {
		t.Errorf("path traversal status = %d, want 400", resp2.StatusCode)
	}
}

func TestDiscoverImportTriageAndTagFlow(t *testing.T) {
	root := t.TempDir()
	sessionPath := filepath.Join(root, "sess-1.jsonl")
	transcript := strings.Join([]string{
		`{"type":"user","sessionId":"sess-1","cwd":"/tmp/demo-repo","timestamp":"2026-12-28T10:00:00Z","message":{"role":"user","content":"Review PR"}}`,
		`{"type":"assistant","sessionId":"sess-1","timestamp":"2026-12-28T10:00:02Z","message":{"id":"m1","model":"claude-sonnet-4-6","usage":{"input_tokens":500,"output_tokens":120},"content":[{"type":"tool_use","id":"t1","name":"read_file","input":{"path":"a.go"}}]}}`,
		`{"type":"user","sessionId":"sess-1","timestamp":"2026-12-28T10:00:02.100Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"package a"}]}}`,
		`{"type":"assistant","sessionId":"sess-1","timestamp":"2026-12-28T10:00:03Z","message":{"id":"m2","model":"claude-sonnet-4-6","usage":{"input_tokens":600,"output_tokens":90},"content":[{"type":"text","text":"{\"findings\":[{\"title\":\"SQL injection\",\"file_path\":\"handler.go\",\"line\":3}]}"}]}}`,
	}, "\n")
	if err := os.WriteFile(sessionPath, []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}

	ts, _, _ := newTestServer(t, []importer.DiscoveryRoot{{Source: "claude", Dir: root}})

	// 1. Discover local sessions.
	discResp, err := http.Get(ts.URL + "/api/sessions")
	if err != nil {
		t.Fatal(err)
	}
	defer discResp.Body.Close()
	var disc struct {
		Sessions []importer.SessionInfo `json:"sessions"`
	}
	if err := json.NewDecoder(discResp.Body).Decode(&disc); err != nil {
		t.Fatal(err)
	}
	if len(disc.Sessions) != 1 || disc.Sessions[0].Path != sessionPath {
		t.Fatalf("discovered = %+v", disc.Sessions)
	}

	// 2. Import session graded against code-review suite case.
	importBody, _ := json.Marshal(map[string]string{
		"path":    sessionPath,
		"suite":   "code-review",
		"case_id": "pr-go-sql-handler",
		"effort":  "high",
	})
	impResp, err := http.Post(ts.URL+"/api/import", "application/json", bytes.NewReader(importBody))
	if err != nil {
		t.Fatal(err)
	}
	defer impResp.Body.Close()
	if impResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/import status = %d, want 201", impResp.StatusCode)
	}
	var imported store.RunDetail
	if err := json.NewDecoder(impResp.Body).Decode(&imported); err != nil {
		t.Fatal(err)
	}
	if imported.Source != "import" || len(imported.Cases) != 1 || len(imported.Cases[0].Findings) != 1 {
		t.Fatalf("imported = %+v", imported)
	}

	// 3. Triage finding via PATCH /api/findings/{id}.
	findingID := imported.Cases[0].Findings[0].ID
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/findings/"+strconv.FormatInt(findingID, 10), strings.NewReader(`{"label":"valid","ground_truth_id":"sql-injection"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	defer patchResp.Body.Close()
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH finding status = %d", patchResp.StatusCode)
	}
	var patched struct {
		Finding review.Finding `json:"finding"`
		Metrics review.Metrics `json:"metrics"`
	}
	if err := json.NewDecoder(patchResp.Body).Decode(&patched); err != nil {
		t.Fatal(err)
	}
	if patched.Finding.Label != review.LabelValid || patched.Metrics.MatchedTruth != 1 {
		t.Errorf("patched = %+v", patched)
	}

	// Partial PATCH omitting ground_truth_id must preserve it (S1 regression check).
	partialReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/findings/"+strconv.FormatInt(findingID, 10), strings.NewReader(`{"label":"plausible"}`))
	partialReq.Header.Set("Content-Type", "application/json")
	partialResp, err := http.DefaultClient.Do(partialReq)
	if err != nil {
		t.Fatal(err)
	}
	defer partialResp.Body.Close()
	var partial struct {
		Finding review.Finding `json:"finding"`
	}
	_ = json.NewDecoder(partialResp.Body).Decode(&partial)
	if partial.Finding.Label != review.LabelPlausible || partial.Finding.GroundTruthID != "sql-injection" {
		t.Errorf("partial patch wiped field: %+v", partial.Finding)
	}

	// Multi-case suite import without case_id must fail with 400 (S2 regression check).
	missingCaseBody, _ := json.Marshal(map[string]string{"path": sessionPath, "suite": "code-review"})
	badImp, err := http.Post(ts.URL+"/api/import", "application/json", bytes.NewReader(missingCaseBody))
	if err != nil {
		t.Fatal(err)
	}
	badImp.Body.Close()
	if badImp.StatusCode != http.StatusBadRequest {
		t.Errorf("import multi-case suite without case_id status = %d, want 400", badImp.StatusCode)
	}

	// 4. Add & delete failure tag, then check /api/error-analysis.
	caseID := imported.Cases[0].ID
	tagResp, err := http.Post(ts.URL+"/api/cases/"+strconv.FormatInt(caseID, 10)+"/tags", "application/json", strings.NewReader(`{"tag":"missing_context","note":"missed rows.Close"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer tagResp.Body.Close()
	if tagResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST tag status = %d", tagResp.StatusCode)
	}
	var createdTag struct {
		Tag store.FailureTag `json:"tag"`
	}
	_ = json.NewDecoder(tagResp.Body).Decode(&createdTag)

	eaResp, err := http.Get(ts.URL + "/api/error-analysis?suite=code-review")
	if err != nil {
		t.Fatal(err)
	}
	defer eaResp.Body.Close()
	var ea store.ErrorAnalysisSummary
	_ = json.NewDecoder(eaResp.Body).Decode(&ea)
	if len(ea.Tags) != 1 || ea.Tags[0].Tag != "missing_context" {
		t.Errorf("error-analysis = %+v", ea)
	}

	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/tags/"+strconv.FormatInt(createdTag.Tag.ID, 10), nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Errorf("DELETE tag status = %d, want 204", delResp.StatusCode)
	}
}

func TestDemoSeedStandingsAndBenchmarkDetail(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)

	resp, err := http.Post(ts.URL+"/api/demo/seed", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var seedRes demo.Result
	_ = json.NewDecoder(resp.Body).Decode(&seedRes)
	if seedRes.Skipped || seedRes.RunsAdded == 0 {
		t.Fatalf("seed = %+v", seedRes)
	}

	stResp, err := http.Get(ts.URL + "/api/standings")
	if err != nil {
		t.Fatal(err)
	}
	defer stResp.Body.Close()
	var standings struct {
		Benchmarks []string             `json:"benchmarks"`
		Rows       []store.StandingsRow `json:"rows"`
	}
	_ = json.NewDecoder(stResp.Body).Decode(&standings)
	if len(standings.Rows) < 3 || len(standings.Benchmarks) < 3 {
		t.Errorf("standings = %d rows, %d benchmarks", len(standings.Rows), len(standings.Benchmarks))
	}

	bResp, err := http.Get(ts.URL + "/api/benchmarks/code-review")
	if err != nil {
		t.Fatal(err)
	}
	defer bResp.Body.Close()
	if bResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/benchmarks/code-review status = %d", bResp.StatusCode)
	}
	var bDetail struct {
		SuiteName         string                             `json:"suite_name"`
		GroundTruthByCase map[string][]review.GroundTruthBug `json:"ground_truth_by_case"`
		Variants          []store.BenchmarkVariantRow        `json:"variants"`
	}
	_ = json.NewDecoder(bResp.Body).Decode(&bDetail)
	if bDetail.SuiteName != "code-review" || len(bDetail.Variants) != 3 || len(bDetail.GroundTruthByCase) != 4 {
		t.Errorf("benchmark detail = %+v", bDetail)
	}
}

func TestProjectDiscoveryPreviewAndBatchImportDeduplicatesAndReportsFailures(t *testing.T) {
	root := t.TempDir()
	projA := filepath.Join(root, "-Users-dev-Alpha")
	projB := filepath.Join(root, "-Users-dev-Beta")
	for _, d := range []string{projA, projB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	goodA := filepath.Join(projA, "ok-a.jsonl")
	badA := filepath.Join(projA, "bad-a.jsonl")
	goodB := filepath.Join(projB, "ok-b.jsonl")
	_ = os.WriteFile(goodA, []byte(`{"type":"user","sessionId":"a1","cwd":"/Users/dev/Alpha","message":{"content":"fix bug"}}`+"\n"+`{"type":"assistant","sessionId":"a1","message":{"id":"m1","model":"claude-sonnet-4-6","content":[{"type":"text","text":"fixed"}]}}`+"\n"), 0o644)
	_ = os.WriteFile(badA, []byte(`{"unknown":"garbage"}`+"\n"), 0o644)
	_ = os.WriteFile(goodB, []byte(`{"type":"user","sessionId":"b1","cwd":"/Users/dev/Beta","message":{"content":"check logs"}}`+"\n"+`{"type":"assistant","sessionId":"b1","message":{"id":"m2","model":"claude-opus","content":[{"type":"text","text":"checked"}]}}`+"\n"), 0o644)

	ts, _, _ := newTestServer(t, []importer.DiscoveryRoot{{Source: "claude", Dir: root}})

	// 1. List projects.
	projResp, err := http.Get(ts.URL + "/api/projects")
	if err != nil {
		t.Fatal(err)
	}
	defer projResp.Body.Close()
	var listed struct {
		Projects []importer.ProjectInfo `json:"projects"`
	}
	if err := json.NewDecoder(projResp.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Projects) != 2 {
		t.Fatalf("got %d projects, want 2", len(listed.Projects))
	}

	// 2. Preview both projects.
	prevBody, _ := json.Marshal(map[string]any{"dirs": []string{projA, projB}})
	prevResp, err := http.Post(ts.URL+"/api/projects/preview", "application/json", bytes.NewReader(prevBody))
	if err != nil {
		t.Fatal(err)
	}
	defer prevResp.Body.Close()
	var prev struct {
		Total           int                       `json:"total"`
		NewCount        int                       `json:"new_count"`
		AlreadyImported int                       `json:"already_imported"`
		Sessions        []importer.ProjectSession `json:"sessions"`
	}
	_ = json.NewDecoder(prevResp.Body).Decode(&prev)
	if prev.Total != 3 || prev.NewCount != 3 || prev.AlreadyImported != 0 {
		t.Fatalf("preview = %+v, want total=3 new=3", prev)
	}

	// 3. Batch import both projects: 2 imported, 0 skipped, 1 failed (bad-a.jsonl).
	batchResp, err := http.Post(ts.URL+"/api/import/batch", "application/json", bytes.NewReader(prevBody))
	if err != nil {
		t.Fatal(err)
	}
	defer batchResp.Body.Close()
	if batchResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/import/batch status = %d", batchResp.StatusCode)
	}
	var batch struct {
		Total    int `json:"total"`
		Imported int `json:"imported"`
		Skipped  int `json:"skipped"`
		Failed   int `json:"failed"`
	}
	_ = json.NewDecoder(batchResp.Body).Decode(&batch)
	if batch.Imported != 2 || batch.Skipped != 0 || batch.Failed != 1 {
		t.Fatalf("first batch = %+v, want 2 imported, 0 skipped, 1 failed", batch)
	}

	// 4. Repeat batch import: the 2 valid files must be skipped as duplicates.
	batchResp2, err := http.Post(ts.URL+"/api/import/batch", "application/json", bytes.NewReader(prevBody))
	if err != nil {
		t.Fatal(err)
	}
	defer batchResp2.Body.Close()
	var batch2 struct {
		Imported int `json:"imported"`
		Skipped  int `json:"skipped"`
		Failed   int `json:"failed"`
	}
	_ = json.NewDecoder(batchResp2.Body).Decode(&batch2)
	if batch2.Imported != 0 || batch2.Skipped != 2 || batch2.Failed != 1 {
		t.Fatalf("second batch = %+v, want 0 imported, 2 skipped, 1 failed", batch2)
	}

	// 5. Importing >200 sessions in a nested-path folder groups all under CWD basename.
	projLarge := filepath.Join(root, "-Users-dev-work-Alpha")
	if err := os.MkdirAll(projLarge, 0o755); err != nil {
		t.Fatal(err)
	}
	tx := []byte(`{"type":"user","sessionId":"lg","cwd":"/Users/dev/work/Alpha","message":{"content":"hi"}}` + "\n" + `{"type":"assistant","sessionId":"lg","message":{"id":"m","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}]}}` + "\n")
	for i := range 201 {
		_ = os.WriteFile(filepath.Join(projLarge, fmt.Sprintf("s-%03d.jsonl", i)), tx, 0o644)
	}
	largeBody, _ := json.Marshal(map[string]any{"dirs": []string{projLarge}})
	largeResp, err := http.Post(ts.URL+"/api/import/batch", "application/json", bytes.NewReader(largeBody))
	if err != nil {
		t.Fatal(err)
	}
	defer largeResp.Body.Close()
	var large struct {
		Imported int `json:"imported"`
		Results  []struct {
			Project string `json:"project"`
		} `json:"results"`
	}
	_ = json.NewDecoder(largeResp.Body).Decode(&large)
	if large.Imported != 201 {
		t.Fatalf("large batch imported = %d, want 201", large.Imported)
	}
	for i, r := range large.Results {
		if r.Project != "Alpha" {
			t.Fatalf("result[%d].project = %q, want Alpha", i, r.Project)
		}
	}
}

func TestDashboardAndLocalAPI(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	for _, path := range []string{"/", "/api/sessions"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("unexpected response on %s: %v", path, resp)
		}
	}
	req, _ := http.NewRequest("POST", ts.URL+"/api/demo/seed", nil)
	req.Header.Set("Origin", "https://other.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("cross-site write status = %d", resp.StatusCode)
	}
}

func TestImportCaseChoicesAndUngradedHistory(t *testing.T) {
	ts, st, _ := newTestServer(t, nil)
	resp, err := http.Get(ts.URL + "/api/benchmarks")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var data struct {
		Benchmarks []struct {
			Name  string
			Cases []struct {
				ID     string
				Checks []string
			}
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range data.Benchmarks {
		if b.Name == "code-fix" && len(b.Cases) > 0 && b.Cases[0].ID == "python-rate-limiter" && strings.Join(b.Cases[0].Checks, ",") == "tests_pass" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing case/check metadata")
	}
	body, _ := json.Marshal(map[string]string{"suite": "code-fix", "case_id": "python-rate-limiter", "content": `{"type":"PLANNER_RESPONSE","content":"Done"}`})
	imp, err := http.Post(ts.URL+"/api/import", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer imp.Body.Close()
	var run store.RunDetail
	if err := json.NewDecoder(imp.Body).Decode(&run); err != nil || !run.Ungraded {
		t.Fatalf("import response %d: %+v, %v", imp.StatusCode, run, err)
	}
	rows, err := st.Standings(t.Context(), store.RunFilter{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("unexpected scores: %+v, %v", rows, err)
	}
}
