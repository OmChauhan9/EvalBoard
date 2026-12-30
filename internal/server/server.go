// Package server exposes EvalBoard's local HTTP JSON API and SSE live progress
// stream using Go's standard net/http router.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OmChauhan9/evalboard/internal/bench"
	"github.com/OmChauhan9/evalboard/internal/demo"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/importer"
	"github.com/OmChauhan9/evalboard/internal/review"
	"github.com/OmChauhan9/evalboard/internal/runner"
	"github.com/OmChauhan9/evalboard/internal/store"
	"github.com/OmChauhan9/evalboard/web"
)

const (
	maxJSONBodyBytes   = 1 << 20  // 1 MiB
	maxImportBodyBytes = 25 << 20 // 25 MiB for inline JSONL upload
)

// Config configures the local EvalBoard HTTP API server.
type Config struct {
	Store          *store.Store
	BenchDir       string
	DiscoveryRoots []importer.DiscoveryRoot
	Getenv         func(string) string
}

// Server handles REST + SSE requests for the EvalBoard UI and CLI clients.
type Server struct {
	store    *store.Store
	benchDir string
	roots    []importer.DiscoveryRoot
	getenv   func(string) string
	origins  *http.CrossOriginProtection

	mux     *http.ServeMux
	hub     *jobHub
	baseCtx context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// New builds a Server wired to cfg.Store and cfg.BenchDir.
func New(cfg Config) *Server {
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	s := &Server{
		store:    cfg.Store,
		benchDir: cfg.BenchDir,
		roots:    cfg.DiscoveryRoots,
		getenv:   getenv,
		origins:  http.NewCrossOriginProtection(),
		mux:      http.NewServeMux(),
		hub:      newJobHub(),
		baseCtx:  baseCtx,
		cancel:   cancel,
	}
	s.registerRoutes()
	return s
}

// Cancel signals in-flight runs and active SSE streams to stop immediately.
func (s *Server) Cancel() {
	s.cancel()
}

// Close cancels in-flight async run jobs and waits for them to finish before
// the caller closes the SQLite store.
func (s *Server) Close() {
	s.cancel()
	s.wg.Wait()
}

// ServeHTTP keeps local session data same-origin and rejects cross-site writes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := s.origins.Check(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	ui := web.Handler()
	s.mux.Handle("GET /{$}", ui)
	s.mux.Handle("GET /assets/", ui)
	s.mux.Handle("GET /mark.svg", ui)
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/standings", s.handleStandings)
	s.mux.HandleFunc("GET /api/benchmarks", s.handleListBenchmarks)
	s.mux.HandleFunc("GET /api/benchmarks/{name}", s.handleGetBenchmark)
	s.mux.HandleFunc("GET /api/runs", s.handleListRuns)
	s.mux.HandleFunc("POST /api/runs", s.handleStartRun)
	s.mux.HandleFunc("GET /api/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("GET /api/jobs/{id}/events", s.handleJobEvents)
	s.mux.HandleFunc("GET /api/sessions", s.handleDiscoverSessions)
	s.mux.HandleFunc("GET /api/projects", s.handleListProjects)
	s.mux.HandleFunc("POST /api/projects/preview", s.handlePreviewProjects)
	s.mux.HandleFunc("POST /api/import", s.handleImportSession)
	s.mux.HandleFunc("POST /api/import/batch", s.handleImportBatch)
	s.mux.HandleFunc("PATCH /api/findings/{id}", s.handleUpdateFinding)
	s.mux.HandleFunc("POST /api/cases/{id}/findings", s.handleAddFinding)
	s.mux.HandleFunc("POST /api/cases/{id}/tags", s.handleAddTag)
	s.mux.HandleFunc("DELETE /api/tags/{id}", s.handleDeleteTag)
	s.mux.HandleFunc("GET /api/error-analysis", s.handleErrorAnalysis)
	s.mux.HandleFunc("POST /api/demo/seed", s.handleDemoSeed)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleStandings(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := store.RunFilter{
		Suite:  q.Get("suite"),
		Runner: q.Get("runner"),
		Model:  q.Get("model"),
		Effort: q.Get("effort"),
		Source: q.Get("source"),
	}
	rows, err := s.store.Standings(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	benchSet := map[string]bool{}
	for _, row := range rows {
		for name := range row.Benchmarks {
			benchSet[name] = true
		}
	}
	names := make([]string, 0, len(benchSet))
	for name := range benchSet {
		names = append(names, name)
	}
	slices.Sort(names)

	writeJSON(w, http.StatusOK, map[string]any{
		"benchmarks": names,
		"rows":       rows,
	})
}

type benchmarkCase struct {
	ID     string   `json:"id"`
	Checks []string `json:"checks"`
}

type benchmarkListItem struct {
	Cases            []benchmarkCase `json:"cases,omitempty"`
	Name             string          `json:"name"`
	Description      string          `json:"description,omitempty"`
	File             string          `json:"file,omitempty"`
	CaseCount        int             `json:"case_count,omitempty"`
	GroundTruthCount int             `json:"ground_truth_count,omitempty"`
	RunCount         int             `json:"run_count"`
}

func (s *Server) handleListBenchmarks(w http.ResponseWriter, r *http.Request) {
	byName := map[string]*benchmarkListItem{}
	for _, info := range s.loadSuitesFromDisk() {
		gtTotal := 0
		cases := make([]benchmarkCase, 0, len(info.suite.Cases))
		for _, c := range info.suite.Cases {
			gtTotal += len(c.GroundTruth)
			item := benchmarkCase{ID: c.ID, Checks: []string{}}
			for _, check := range c.Checks {
				item.Checks = append(item.Checks, check.Kind())
			}
			cases = append(cases, item)
		}
		name := info.suite.Name
		if name == "" {
			name = strings.TrimSuffix(info.file, filepath.Ext(info.file))
		}
		byName[name] = &benchmarkListItem{
			Name:             name,
			Description:      strings.TrimSpace(info.suite.Description),
			File:             info.file,
			CaseCount:        len(info.suite.Cases),
			GroundTruthCount: gtTotal,
			Cases:            cases,
		}
	}

	runs, err := s.store.ListRunsFiltered(r.Context(), store.RunFilter{Limit: 1000})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, run := range runs {
		item := byName[run.SuiteName]
		if item == nil {
			item = &benchmarkListItem{Name: run.SuiteName}
			byName[run.SuiteName] = item
		}
		item.RunCount++
	}

	items := make([]benchmarkListItem, 0, len(byName))
	for _, item := range byName {
		items = append(items, *item)
	}
	slices.SortFunc(items, func(a, b benchmarkListItem) int {
		return strings.Compare(a.Name, b.Name)
	})
	writeJSON(w, http.StatusOK, map[string]any{"benchmarks": items})
}

func (s *Server) handleGetBenchmark(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing benchmark name")
		return
	}
	detail, err := s.store.BenchmarkView(r.Context(), name, parseLimit(r.URL.Query().Get("limit"), 50, 200))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var (
		description string
		suiteFile   string
		gtByCase    = map[string][]review.GroundTruthBug{}
		foundOnDisk bool
	)
	for _, info := range s.loadSuitesFromDisk() {
		sName := info.suite.Name
		if sName == "" {
			sName = strings.TrimSuffix(info.file, filepath.Ext(info.file))
		}
		if sName == name {
			foundOnDisk = true
			description = strings.TrimSpace(info.suite.Description)
			suiteFile = info.file
			for _, c := range info.suite.Cases {
				if len(c.GroundTruth) > 0 {
					gtByCase[c.ID] = c.GroundTruth
				}
			}
			break
		}
	}
	if !foundOnDisk && len(detail.Runs) == 0 {
		writeError(w, http.StatusNotFound, fmt.Sprintf("benchmark %q not found", name))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"suite_name":           detail.SuiteName,
		"description":          description,
		"file":                 suiteFile,
		"ground_truth_by_case": gtByCase,
		"variants":             detail.Variants,
		"runs":                 detail.Runs,
	})
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	runs, err := s.store.ListRunsFiltered(r.Context(), store.RunFilter{
		Suite:  q.Get("suite"),
		Runner: q.Get("runner"),
		Model:  q.Get("model"),
		Effort: q.Get("effort"),
		Source: q.Get("source"),
		Limit:  parseLimit(q.Get("limit"), 25, 200),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	id, err := parsePositiveID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	detail, err := s.store.GetRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("run #%d not found", id))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

type startRunRequest struct {
	Suite          string `json:"suite"`
	Runner         string `json:"runner"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	Concurrency    int    `json:"concurrency"`
	TimeoutMs      int    `json:"timeout_ms"`
	AllowCLIRunner bool   `json:"allow_cli_runner"`
}

func (s *Server) handleStartRun(w http.ResponseWriter, r *http.Request) {
	var req startRunRequest
	if err := decodeJSON(w, r, maxJSONBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Suite) == "" {
		writeError(w, http.StatusBadRequest, "suite is required")
		return
	}
	if req.Runner == "" {
		req.Runner = "mock"
	}
	if req.Concurrency == 0 {
		req.Concurrency = 1
	}
	if req.Concurrency < 1 {
		writeError(w, http.StatusBadRequest, "concurrency must be at least 1")
		return
	}
	if req.TimeoutMs < 0 {
		writeError(w, http.StatusBadRequest, "timeout_ms must not be negative")
		return
	}

	suitePath, err := s.resolveSuitePath(req.Suite)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	suite, err := bench.Load(suitePath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	rn, err := runner.New(req.Runner, runner.Config{Model: req.Model, Effort: req.Effort})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := runner.CheckGuardrail(rn.Name(), req.Concurrency, req.AllowCLIRunner, s.getenv); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	job := s.hub.create()
	suiteName := suite.Name
	if suiteName == "" {
		suiteName = strings.TrimSuffix(filepath.Base(suitePath), filepath.Ext(suitePath))
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		started := time.Now().UTC()
		results := eval.Run(s.baseCtx, suite, rn, eval.Options{
			Concurrency: req.Concurrency,
			CaseTimeout: time.Duration(req.TimeoutMs) * time.Millisecond,
			OnEvent: func(ev eval.Event) {
				// Hold run_completed until the run is persisted so we can include run_id.
				if ev.Type == eval.EventRunCompleted {
					return
				}
				job.publish(fromEvalEvent(job.id, ev), false)
			},
		})
		elapsed := time.Since(started)

		var passed, failed, errored int
		for _, res := range results {
			switch res.Status() {
			case eval.Pass:
				passed++
			case eval.Fail:
				failed++
			case eval.Error:
				errored++
			}
		}

		runID, err := s.store.SaveRun(context.Background(), store.RunInput{
			SuiteName:   suiteName,
			SuitePath:   suitePath,
			Runner:      rn.Name(),
			Model:       req.Model,
			Effort:      req.Effort,
			Concurrency: req.Concurrency,
			Source:      "api",
			StartedAt:   started,
			Duration:    elapsed,
			Results:     results,
		})
		if err != nil {
			job.publish(StreamEvent{
				Type:  "run_error",
				JobID: job.id,
				Suite: suiteName,
				Error: err.Error(),
			}, true)
			return
		}
		job.publish(StreamEvent{
			Type:       string(eval.EventRunCompleted),
			JobID:      job.id,
			RunID:      runID,
			Suite:      suiteName,
			Total:      len(results),
			Completed:  len(results),
			DurationMs: elapsed.Milliseconds(),
			Passed:     passed,
			Failed:     failed,
			Errored:    errored,
		}, true)
	}()

	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id":     job.id,
		"suite":      suiteName,
		"runner":     rn.Name(),
		"stream_url": "/api/jobs/" + job.id + "/events",
	})
}

func (s *Server) handleJobEvents(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, ok := s.hub.get(jobID)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	notify, cancel := job.watch()
	defer cancel()

	cursor := 0
	for {
		batch, done := job.snapshot(cursor)
		for _, ev := range batch {
			if err := writeSSE(w, rc, ev); err != nil {
				return
			}
			cursor++
		}
		if done || notify == nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.baseCtx.Done():
			return
		case _, ok := <-notify:
			if !ok {
				finalBatch, _ := job.snapshot(cursor)
				for _, ev := range finalBatch {
					_ = writeSSE(w, rc, ev)
				}
				return
			}
		}
	}
}

func writeSSE(w io.Writer, rc *http.ResponseController, ev StreamEvent) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload); err != nil {
		return err
	}
	_ = rc.Flush()
	return nil
}

func (s *Server) handleDiscoverSessions(w http.ResponseWriter, r *http.Request) {
	limit := parseLimit(r.URL.Query().Get("limit"), 25, 100)
	sessions, err := importer.Discover(s.roots, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if sessions == nil {
		sessions = []importer.SessionInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	includeNested := r.URL.Query().Get("include_nested") == "true" || r.URL.Query().Get("include_nested") == "1"
	imported, err := s.store.ImportedSourcePaths(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	projects, err := importer.DiscoverProjects(s.roots, includeNested, imported)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if projects == nil {
		projects = []importer.ProjectInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

func (s *Server) handlePreviewProjects(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dirs          []string `json:"dirs"`
		IncludeNested bool     `json:"include_nested"`
	}
	if err := decodeJSON(w, r, maxJSONBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Dirs) == 0 {
		writeError(w, http.StatusBadRequest, "select at least one project directory")
		return
	}
	imported, err := s.store.ImportedSourcePaths(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sessions, err := importer.ListProjectSessions(req.Dirs, s.roots, req.IncludeNested, imported)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	alreadyImported := 0
	for _, sess := range sessions {
		if sess.AlreadyImported {
			alreadyImported++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":            len(sessions),
		"new_count":        len(sessions) - alreadyImported,
		"already_imported": alreadyImported,
		"sessions":         sessions,
	})
}

type batchItemResult struct {
	Path      string `json:"path"`
	Project   string `json:"project,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Status    string `json:"status"` // "imported", "skipped", "failed"
	RunID     int64  `json:"run_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (s *Server) handleImportBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dirs           []string `json:"dirs"`
		Paths          []string `json:"paths"`
		IncludeNested  bool     `json:"include_nested"`
		Benchmark      string   `json:"benchmark"`
		SkipDuplicates *bool    `json:"skip_duplicates"`
	}
	if err := decodeJSON(w, r, maxJSONBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Dirs) == 0 && len(req.Paths) == 0 {
		writeError(w, http.StatusBadRequest, "either dirs or paths is required")
		return
	}
	skipDuplicates := true
	if req.SkipDuplicates != nil {
		skipDuplicates = *req.SkipDuplicates
	}

	imported, err := s.store.ImportedSourcePaths(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var items []importer.ProjectSession
	if len(req.Paths) > 0 {
		seen := map[string]bool{}
		for _, p := range req.Paths {
			if err := importer.ValidateImportPath(p, s.roots); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			cp := importer.CanonicalPath(p)
			if seen[cp] {
				continue
			}
			seen[cp] = true
			items = append(items, importer.ProjectSession{
				SessionInfo:     importer.SessionInfo{Path: cp},
				AlreadyImported: imported[cp],
			})
		}
	} else {
		var err error
		items, err = importer.ListProjectSessions(req.Dirs, s.roots, req.IncludeNested, imported)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	customBench := strings.TrimSpace(req.Benchmark)
	results := make([]batchItemResult, 0, len(items))
	var importedCount, skippedCount, failedCount int

	for _, item := range items {
		canon := importer.CanonicalPath(item.Path)
		if skipDuplicates && imported[canon] {
			skippedCount++
			results = append(results, batchItemResult{
				Path:      canon,
				Project:   item.Project,
				SessionID: item.SessionID,
				Status:    "skipped",
				Reason:    "already imported",
			})
			continue
		}

		parsed, err := importer.ParseFile(canon)
		if err != nil {
			failedCount++
			results = append(results, batchItemResult{
				Path:      canon,
				Project:   item.Project,
				SessionID: item.SessionID,
				Status:    "failed",
				Error:     err.Error(),
			})
			continue
		}

		repo := ""
		if parsed.CWD != "" {
			repo = filepath.Base(parsed.CWD)
		} else if item.Project != "" {
			repo = item.Project
		}
		suiteName := customBench
		if suiteName == "" {
			if item.Project != "" {
				suiteName = item.Project
			} else if repo != "" {
				suiteName = repo
			} else {
				suiteName = "imported-sessions"
			}
		}
		caseID := parsed.SessionID
		if caseID == "" {
			caseID = item.SessionID
		}
		if caseID == "" {
			caseID = strings.TrimSuffix(filepath.Base(canon), filepath.Ext(canon))
		}

		runID, err := s.store.SaveRun(r.Context(), store.RunInput{
			SuiteName:   suiteName,
			SuitePath:   "imported",
			Runner:      parsed.Source,
			Model:       parsed.Model,
			Effort:      parsed.Effort,
			Concurrency: 1,
			Source:      "import",
			SourcePath:  canon,
			Repo:        repo,
			StartedAt:   parsed.StartedAt,
			Duration:    parsed.Output.Duration,
			Results: []eval.CaseResult{{
				CaseID:   caseID,
				Output:   parsed.Output,
				Findings: review.ExtractFindings(parsed.Output.Text),
			}},
		})
		if err != nil {
			failedCount++
			results = append(results, batchItemResult{
				Path:      canon,
				Project:   suiteName,
				SessionID: caseID,
				Status:    "failed",
				Error:     err.Error(),
			})
			continue
		}

		imported[canon] = true
		importedCount++
		results = append(results, batchItemResult{
			Path:      canon,
			Project:   suiteName,
			SessionID: caseID,
			Status:    "imported",
			RunID:     runID,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total":    len(items),
		"imported": importedCount,
		"skipped":  skippedCount,
		"failed":   failedCount,
		"results":  results,
	})
}

type importSessionRequest struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Benchmark string `json:"benchmark"`
	CaseID    string `json:"case_id"`
	Suite     string `json:"suite"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	Repo      string `json:"repo"`
	CommitSHA string `json:"commit_sha"`
	Diff      string `json:"diff"`
}

func (s *Server) handleImportSession(w http.ResponseWriter, r *http.Request) {
	var req importSessionRequest
	if err := decodeJSON(w, r, maxImportBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Path) == "" && strings.TrimSpace(req.Content) == "" {
		writeError(w, http.StatusBadRequest, "either path or content is required")
		return
	}

	var (
		parsed   importer.ParsedSession
		parseErr error
	)
	if strings.TrimSpace(req.Content) != "" {
		parsed, parseErr = importer.ParseReader(strings.NewReader(req.Content))
	} else {
		if err := importer.ValidateImportPath(req.Path, s.roots); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		parsed, parseErr = importer.ParseFile(req.Path)
	}
	if parseErr != nil {
		writeError(w, http.StatusBadRequest, parseErr.Error())
		return
	}

	if req.Diff != "" {
		parsed.Output.Diff = req.Diff
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = parsed.Model
	}
	effort := strings.TrimSpace(req.Effort)
	if effort == "" {
		effort = parsed.Effort
	}

	caseRes := eval.CaseResult{
		CaseID: strings.TrimSpace(req.CaseID),
		Output: parsed.Output,
	}
	suiteName := strings.TrimSpace(req.Benchmark)
	suitePath := "imported"

	if strings.TrimSpace(req.Suite) != "" {
		resolved, err := s.resolveSuitePath(req.Suite)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		suite, err := bench.Load(resolved)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		suitePath = resolved
		if suiteName == "" {
			suiteName = suite.Name
		}
		matched, err := matchSuiteCase(suite, caseRes.CaseID)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if matched != nil {
			if caseRes.CaseID == "" {
				caseRes.CaseID = matched.ID
			}
			caseRes.Verdicts = importer.GradeChecks(r.Context(), parsed.Output, matched.Checks)
			caseRes.GroundTruthCount = len(matched.GroundTruth)
		}
	}

	if suiteName == "" {
		suiteName = "imported-sessions"
	}
	if caseRes.CaseID == "" {
		if parsed.SessionID != "" {
			caseRes.CaseID = parsed.SessionID
		} else {
			caseRes.CaseID = "imported-case"
		}
	}
	if len(caseRes.Findings) == 0 {
		caseRes.Findings = review.ExtractFindings(parsed.Output.Text)
	}

	repo := strings.TrimSpace(req.Repo)
	if repo == "" && parsed.CWD != "" {
		repo = filepath.Base(parsed.CWD)
	}
	sourcePath := ""
	if strings.TrimSpace(req.Content) == "" && strings.TrimSpace(req.Path) != "" {
		sourcePath = importer.CanonicalPath(req.Path)
	}
	runID, err := s.store.SaveRun(r.Context(), store.RunInput{
		SuiteName:   suiteName,
		SuitePath:   suitePath,
		Runner:      parsed.Source,
		Model:       model,
		Effort:      effort,
		Concurrency: 1,
		Source:      "import",
		SourcePath:  sourcePath,
		Repo:        repo,
		CommitSHA:   strings.TrimSpace(req.CommitSHA),
		StartedAt:   parsed.StartedAt,
		Duration:    parsed.Output.Duration,
		Results:     []eval.CaseResult{caseRes},
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	detail, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleUpdateFinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePositiveID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Label         *string `json:"label"`
		GroundTruthID *string `json:"ground_truth_id"`
	}
	if err := decodeJSON(w, r, maxJSONBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var labelPtr *review.Label
	if req.Label != nil {
		lbl, err := review.ParseLabel(*req.Label)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		labelPtr = &lbl
	}
	finding, metrics, err := s.store.UpdateFinding(r.Context(), id, labelPtr, req.GroundTruthID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("finding #%d not found", id))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"finding": finding,
		"metrics": metrics,
	})
}

func (s *Server) handleAddFinding(w http.ResponseWriter, r *http.Request) {
	caseID, err := parsePositiveID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req review.Finding
	if err := decodeJSON(w, r, maxJSONBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	finding, metrics, err := s.store.AddFinding(r.Context(), caseID, req)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("case #%d not found", caseID))
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"finding": finding,
		"metrics": metrics,
	})
}

func (s *Server) handleAddTag(w http.ResponseWriter, r *http.Request) {
	caseID, err := parsePositiveID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		SpanID *int64 `json:"span_id"`
		Tag    string `json:"tag"`
		Note   string `json:"note"`
	}
	if err := decodeJSON(w, r, maxJSONBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	tag, err := s.store.AddTag(r.Context(), caseID, req.SpanID, req.Tag, req.Note)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("case #%d not found", caseID))
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tag": tag})
}

func (s *Server) handleDeleteTag(w http.ResponseWriter, r *http.Request) {
	tagID, err := parsePositiveID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.DeleteTag(r.Context(), tagID); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("tag #%d not found", tagID))
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleErrorAnalysis(w http.ResponseWriter, r *http.Request) {
	summary, err := s.store.ErrorAnalysis(r.Context(), r.URL.Query().Get("suite"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleDemoSeed(w http.ResponseWriter, r *http.Request) {
	res, err := demo.Seed(r.Context(), s.store)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type loadedSuite struct {
	file  string
	path  string
	suite bench.Suite
}

func (s *Server) loadSuitesFromDisk() []loadedSuite {
	if s.benchDir == "" {
		return nil
	}
	entries, err := os.ReadDir(s.benchDir)
	if err != nil {
		return nil
	}
	var out []loadedSuite
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		full := filepath.Join(s.benchDir, name)
		suite, err := bench.Load(full)
		if err != nil {
			continue
		}
		out = append(out, loadedSuite{file: name, path: full, suite: suite})
	}
	return out
}

func (s *Server) resolveSuitePath(raw string) (string, error) {
	if s.benchDir == "" {
		return "", fmt.Errorf("benchmarks directory is not configured")
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("suite is required")
	}
	// Allow referencing either suite name ("rule-follow") or filename ("rule-follow.yaml").
	if !strings.HasSuffix(raw, ".yaml") && !strings.HasSuffix(raw, ".yml") {
		for _, info := range s.loadSuitesFromDisk() {
			if info.suite.Name == raw || strings.TrimSuffix(info.file, filepath.Ext(info.file)) == raw {
				return info.path, nil
			}
		}
		raw += ".yaml"
	}
	if !filepath.IsLocal(raw) || strings.Contains(raw, string(filepath.Separator)) {
		return "", fmt.Errorf("suite %q must name a YAML file inside %s", raw, s.benchDir)
	}
	full := filepath.Join(s.benchDir, raw)
	if _, err := os.Stat(full); err != nil {
		return "", fmt.Errorf("suite %q not found", raw)
	}
	return full, nil
}

func matchSuiteCase(suite bench.Suite, caseID string) (*bench.Case, error) {
	if caseID != "" {
		for i := range suite.Cases {
			if suite.Cases[i].ID == caseID {
				return &suite.Cases[i], nil
			}
		}
		return nil, fmt.Errorf("case %q not found in suite %q", caseID, suite.Name)
	}
	if len(suite.Cases) == 1 {
		return &suite.Cases[0], nil
	}
	return nil, fmt.Errorf("case_id is required when importing against multi-case suite %q (%d cases)", suite.Name, len(suite.Cases))
}

func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func parsePositiveID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		return 0, fmt.Errorf("invalid id %q", raw)
	}
	return id, nil
}

func parseLimit(raw string, def, max int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return def
	}
	if n > max {
		return max
	}
	return n
}
