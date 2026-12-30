// Package store persists benchmark runs, case outcomes, trace spans, check
// verdicts, review findings, and error-analysis tags in a local SQLite database.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/review"
	"github.com/OmChauhan9/evalboard/internal/trace"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a requested run, case, finding, or tag ID does
// not exist.
var ErrNotFound = errors.New("not found")

const schema = `
CREATE TABLE IF NOT EXISTS runs (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	suite_name    TEXT    NOT NULL,
	suite_path    TEXT    NOT NULL,
	runner        TEXT    NOT NULL,
	model         TEXT    NOT NULL DEFAULT '',
	effort        TEXT    NOT NULL DEFAULT '',
	concurrency   INTEGER NOT NULL DEFAULT 1,
	source        TEXT    NOT NULL DEFAULT 'cli',
	source_path   TEXT    NOT NULL DEFAULT '',
	repo          TEXT    NOT NULL DEFAULT '',
	commit_sha    TEXT    NOT NULL DEFAULT '',
	started_at    TEXT    NOT NULL,
	duration_ns   INTEGER NOT NULL,
	passed        INTEGER NOT NULL,
	failed        INTEGER NOT NULL,
	errored       INTEGER NOT NULL,
	total         INTEGER NOT NULL,
	input_tokens  INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cost_usd      REAL    NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS case_results (
	id                 INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id             INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
	case_index         INTEGER NOT NULL,
	case_id            TEXT    NOT NULL,
	status             TEXT    NOT NULL,
	output_text        TEXT    NOT NULL DEFAULT '',
	diff               TEXT    NOT NULL DEFAULT '',
	error_msg          TEXT    NOT NULL DEFAULT '',
	model              TEXT    NOT NULL DEFAULT '',
	duration_ns        INTEGER NOT NULL,
	input_tokens       INTEGER NOT NULL DEFAULT 0,
	output_tokens      INTEGER NOT NULL DEFAULT 0,
	cost_usd           REAL    NOT NULL DEFAULT 0,
	ground_truth_count INTEGER NOT NULL DEFAULT 0,
	failed_tool_calls  INTEGER NOT NULL DEFAULT 0,
	retry_loops        INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_case_results_run_id ON case_results(run_id, case_index);

CREATE TABLE IF NOT EXISTS spans (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	case_result_id INTEGER NOT NULL REFERENCES case_results(id) ON DELETE CASCADE,
	span_index     INTEGER NOT NULL,
	kind           TEXT    NOT NULL,
	name           TEXT    NOT NULL,
	start_ns       INTEGER NOT NULL,
	duration_ns    INTEGER NOT NULL,
	input          TEXT    NOT NULL DEFAULT '',
	output         TEXT    NOT NULL DEFAULT '',
	failed         INTEGER NOT NULL DEFAULT 0,
	input_tokens   INTEGER NOT NULL DEFAULT 0,
	output_tokens  INTEGER NOT NULL DEFAULT 0,
	cost_usd       REAL    NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_spans_case_result_id ON spans(case_result_id, span_index);

CREATE TABLE IF NOT EXISTS verdicts (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	case_result_id INTEGER NOT NULL REFERENCES case_results(id) ON DELETE CASCADE,
	verdict_index  INTEGER NOT NULL,
	check_kind     TEXT    NOT NULL,
	pass           INTEGER NOT NULL,
	detail         TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_verdicts_case_result_id ON verdicts(case_result_id, verdict_index);

CREATE TABLE IF NOT EXISTS review_findings (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	case_result_id  INTEGER NOT NULL REFERENCES case_results(id) ON DELETE CASCADE,
	finding_index   INTEGER NOT NULL,
	title           TEXT    NOT NULL,
	detail          TEXT    NOT NULL DEFAULT '',
	file_path       TEXT    NOT NULL DEFAULT '',
	line            INTEGER NOT NULL DEFAULT 0,
	label           TEXT    NOT NULL DEFAULT 'unreviewed',
	ground_truth_id TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_review_findings_case_result_id ON review_findings(case_result_id, finding_index);

CREATE TABLE IF NOT EXISTS failure_tags (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	case_result_id INTEGER NOT NULL REFERENCES case_results(id) ON DELETE CASCADE,
	span_id        INTEGER REFERENCES spans(id) ON DELETE CASCADE,
	tag            TEXT    NOT NULL,
	note           TEXT    NOT NULL DEFAULT '',
	created_at     TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_failure_tags_case_result_id ON failure_tags(case_result_id);
CREATE INDEX IF NOT EXISTS idx_failure_tags_tag ON failure_tags(tag);
`

// Store wraps a SQLite database connection for EvalBoard run history.
type Store struct {
	db *sql.DB
}

// TagInput attaches an initial failure-mode tag when saving a run (for seeding
// or automated diagnostics).
type TagInput struct {
	SpanIndex *int
	Tag       string
	Note      string
}

// RunInput holds everything needed to persist one completed benchmark run.
type RunInput struct {
	SuiteName   string
	SuitePath   string
	Runner      string
	Model       string
	Effort      string
	Concurrency int
	Source      string // "cli", "api", "import", "demo"
	SourcePath  string // canonical path of an imported local transcript
	Repo        string
	CommitSHA   string
	StartedAt   time.Time
	Duration    time.Duration
	Results     []eval.CaseResult
	CaseTags    map[int][]TagInput // optional case_index -> tags
}

// RunFilter narrows ListRunsFiltered queries.
type RunFilter struct {
	Suite  string
	Runner string
	Model  string
	Effort string
	Source string
	Limit  int
}

// RunSummary is the top-level metadata for a stored run.
type RunSummary struct {
	Ungraded    bool          `json:"ungraded,omitempty"`
	ID          int64         `json:"id"`
	SuiteName   string        `json:"suite_name"`
	SuitePath   string        `json:"suite_path"`
	Runner      string        `json:"runner"`
	Model       string        `json:"model"`
	Effort      string        `json:"effort"`
	Concurrency int           `json:"concurrency"`
	Source      string        `json:"source"`
	Repo        string        `json:"repo,omitempty"`
	CommitSHA   string        `json:"commit_sha,omitempty"`
	StartedAt   time.Time     `json:"started_at"`
	Duration    time.Duration `json:"duration_ns"`
	Passed      int           `json:"passed"`
	Failed      int           `json:"failed"`
	Errored     int           `json:"errored"`
	Total       int           `json:"total"`
	Usage       trace.Usage   `json:"usage"`
}

// FailureTag labels a case or span with a failure-mode category for Error
// Analysis (e.g., missing_context, tool_loop, hallucinated_api, ignored_rule).
type FailureTag struct {
	ID           int64     `json:"id"`
	CaseResultID int64     `json:"case_result_id"`
	SpanID       *int64    `json:"span_id,omitempty"`
	Tag          string    `json:"tag"`
	Note         string    `json:"note,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// StoredCase is a case result loaded back from SQLite, including trace spans,
// verdicts, trace health, review findings, and failure-mode tags.
type StoredCase struct {
	ID               int64            `json:"id"`
	CaseID           string           `json:"case_id"`
	Status           string           `json:"status"`
	OutputText       string           `json:"output_text"`
	Diff             string           `json:"diff,omitempty"`
	ErrorMsg         string           `json:"error_msg,omitempty"`
	Model            string           `json:"model,omitempty"`
	Duration         time.Duration    `json:"duration_ns"`
	Usage            trace.Usage      `json:"usage"`
	GroundTruthCount int              `json:"ground_truth_count,omitempty"`
	Health           trace.Health     `json:"health"`
	Spans            []trace.Span     `json:"spans,omitempty"`
	Verdicts         []check.Verdict  `json:"verdicts,omitempty"`
	Findings         []review.Finding `json:"findings,omitempty"`
	ReviewMetrics    *review.Metrics  `json:"review_metrics,omitempty"`
	Tags             []FailureTag     `json:"tags,omitempty"`
}

// RunDetail combines a RunSummary with all of its stored case results.
type RunDetail struct {
	RunSummary
	Cases         []StoredCase    `json:"cases"`
	ReviewMetrics *review.Metrics `json:"review_metrics,omitempty"`
}

// BenchmarkScore summarizes one variant's performance on one benchmark suite.
type BenchmarkScore struct {
	SuiteName     string          `json:"suite_name"`
	ScorePct      float64         `json:"score_pct"`
	WrongPct      float64         `json:"wrong_pct"`
	AvgDurationMs int64           `json:"avg_duration_ms"`
	TotalTokens   int             `json:"total_tokens"`
	TotalCostUSD  float64         `json:"total_cost_usd"`
	Runs          int             `json:"runs"`
	Cases         int             `json:"cases"`
	Passed        int             `json:"passed"`
	Review        *review.Metrics `json:"review,omitempty"`
}

// StandingsRow represents one `(runner, model, effort)` variant on the Level 1
// Standings leaderboard.
type StandingsRow struct {
	LatestRunID   int64                     `json:"latest_run_id"`
	Runner        string                    `json:"runner"`
	Model         string                    `json:"model"`
	Effort        string                    `json:"effort"`
	ScorePct      float64                   `json:"score_pct"`
	WrongPct      float64                   `json:"wrong_pct"`
	AvgDurationMs int64                     `json:"avg_duration_ms"`
	TotalTokens   int                       `json:"total_tokens"`
	TotalCostUSD  float64                   `json:"total_cost_usd"`
	RunCount      int                       `json:"run_count"`
	CaseCount     int                       `json:"case_count"`
	Benchmarks    map[string]BenchmarkScore `json:"benchmarks"`
}

// BenchmarkVariantRow represents one variant inside the Level 2 per-benchmark
// breakdown table.
type BenchmarkVariantRow struct {
	LatestRunID   int64           `json:"latest_run_id"`
	Runner        string          `json:"runner"`
	Model         string          `json:"model"`
	Effort        string          `json:"effort"`
	ScorePct      float64         `json:"score_pct"`
	WrongPct      float64         `json:"wrong_pct"`
	AvgDurationMs int64           `json:"avg_duration_ms"`
	TotalTokens   int             `json:"total_tokens"`
	TotalCostUSD  float64         `json:"total_cost_usd"`
	Runs          int             `json:"runs"`
	Cases         int             `json:"cases"`
	Passed        int             `json:"passed"`
	Review        *review.Metrics `json:"review,omitempty"`
}

// BenchmarkDetail powers the Level 2 per-benchmark view.
type BenchmarkDetail struct {
	SuiteName string                `json:"suite_name"`
	Variants  []BenchmarkVariantRow `json:"variants"`
	Runs      []RunSummary          `json:"runs"`
}

// TagCount pairs a failure-mode tag name with how many times it occurred.
type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// ErrorAnalysisSummary aggregates failure-mode tags and trace-health metrics.
type ErrorAnalysisSummary struct {
	SuiteName            string     `json:"suite_name,omitempty"`
	TotalCases           int        `json:"total_cases"`
	FailedCases          int        `json:"failed_cases"`
	TotalFailedToolCalls int        `json:"total_failed_tool_calls"`
	TotalRetryLoops      int        `json:"total_retry_loops"`
	CasesWithRetryLoops  int        `json:"cases_with_retry_loops"`
	Tags                 []TagCount `json:"tags"`
}

// Open opens (or creates) the SQLite database at path and applies additive
// schema migrations so existing databases upgrade seamlessly.
func Open(path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db directory: %w", err)
			}
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// SQLite allows one writer at a time; a single connection avoids SQLITE_BUSY
	// contention within this process while keeping WAL mode active for readers.
	db.SetMaxOpenConns(1)

	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA journal_mode = WAL;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("configure sqlite (%s): %w", pragma, err)
		}
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite schema: %w", err)
	}
	if err := migrateAdditiveColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite columns: %w", err)
	}
	return &Store{db: db}, nil
}

func migrateAdditiveColumns(db *sql.DB) error {
	migrations := []struct {
		table string
		col   string
		decl  string
	}{
		{"runs", "source", "TEXT NOT NULL DEFAULT 'cli'"},
		{"runs", "source_path", "TEXT NOT NULL DEFAULT ''"},
		{"runs", "repo", "TEXT NOT NULL DEFAULT ''"},
		{"runs", "commit_sha", "TEXT NOT NULL DEFAULT ''"},
		{"case_results", "ground_truth_count", "INTEGER NOT NULL DEFAULT 0"},
		{"case_results", "failed_tool_calls", "INTEGER NOT NULL DEFAULT 0"},
		{"case_results", "retry_loops", "INTEGER NOT NULL DEFAULT 0"},
		{"spans", "failed", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, m := range migrations {
		exists, err := columnExists(db, m.table, m.col)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", m.table, m.col, m.decl)); err != nil {
				return fmt.Errorf("add %s.%s: %w", m.table, m.col, err)
			}
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_runs_source_path ON runs(source_path)`); err != nil {
		return fmt.Errorf("create idx_runs_source_path: %w", err)
	}
	return nil
}

func columnExists(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid     int
			name    string
			colType string
			notNull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// SaveRun stores a run and all of its case results, spans, verdicts, review
// findings, and initial tags in a single transaction, returning the run ID.
func (s *Store) SaveRun(ctx context.Context, in RunInput) (int64, error) {
	var passed, failed, errored int
	var totalUsage trace.Usage
	resolvedModel := in.Model
	for _, r := range in.Results {
		switch r.Status() {
		case eval.Pass:
			passed++
		case eval.Fail:
			failed++
		case eval.Error:
			errored++
		}
		totalUsage = totalUsage.Add(r.Output.Usage)
		if resolvedModel == "" && r.Output.Model != "" {
			resolvedModel = r.Output.Model
		}
	}
	started := in.StartedAt.UTC()
	if started.IsZero() {
		started = time.Now().UTC()
	}
	concurrency := in.Concurrency
	if concurrency < 1 {
		concurrency = 1
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "cli"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO runs (
			suite_name, suite_path, runner, model, effort, concurrency,
			source, source_path, repo, commit_sha, started_at, duration_ns,
			passed, failed, errored, total,
			input_tokens, output_tokens, cost_usd
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.SuiteName, in.SuitePath, in.Runner, resolvedModel, in.Effort, concurrency,
		source, strings.TrimSpace(in.SourcePath), in.Repo, in.CommitSHA, started.Format(time.RFC3339Nano), int64(in.Duration),
		passed, failed, errored, len(in.Results),
		totalUsage.InputTokens, totalUsage.OutputTokens, totalUsage.CostUSD,
	)
	if err != nil {
		return 0, fmt.Errorf("insert run: %w", err)
	}
	runID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	for i, r := range in.Results {
		errMsg := ""
		if r.Err != nil {
			errMsg = r.Err.Error()
		}
		health := trace.Analyze(r.Output)
		caseRes, err := tx.ExecContext(ctx, `
			INSERT INTO case_results (
				run_id, case_index, case_id, status, output_text, diff, error_msg,
				model, duration_ns, input_tokens, output_tokens, cost_usd,
				ground_truth_count, failed_tool_calls, retry_loops
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			runID, i, r.CaseID, r.Status().String(), r.Output.Text, r.Output.Diff, errMsg,
			r.Output.Model, int64(r.Output.Duration),
			r.Output.Usage.InputTokens, r.Output.Usage.OutputTokens, r.Output.Usage.CostUSD,
			r.GroundTruthCount, health.FailedToolCalls, health.RetryLoops,
		)
		if err != nil {
			return 0, fmt.Errorf("insert case %q: %w", r.CaseID, err)
		}
		caseResultID, err := caseRes.LastInsertId()
		if err != nil {
			return 0, err
		}

		spanIDs := make([]int64, len(r.Output.Spans))
		for si, sp := range r.Output.Spans {
			failedInt := 0
			if sp.Failed {
				failedInt = 1
			}
			spRes, err := tx.ExecContext(ctx, `
				INSERT INTO spans (
					case_result_id, span_index, kind, name, start_ns, duration_ns,
					input, output, failed, input_tokens, output_tokens, cost_usd
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				caseResultID, si, string(sp.Kind), sp.Name, int64(sp.Start), int64(sp.Duration),
				sp.Input, sp.Output, failedInt, sp.Usage.InputTokens, sp.Usage.OutputTokens, sp.Usage.CostUSD,
			)
			if err != nil {
				return 0, fmt.Errorf("insert span %d for case %q: %w", si, r.CaseID, err)
			}
			spanIDs[si], _ = spRes.LastInsertId()
		}

		for vi, v := range r.Verdicts {
			passInt := 0
			if v.Pass {
				passInt = 1
			}
			_, err := tx.ExecContext(ctx, `
				INSERT INTO verdicts (case_result_id, verdict_index, check_kind, pass, detail)
				VALUES (?, ?, ?, ?, ?)`,
				caseResultID, vi, v.Check, passInt, v.Detail,
			)
			if err != nil {
				return 0, fmt.Errorf("insert verdict %d for case %q: %w", vi, r.CaseID, err)
			}
		}

		for fi, f := range r.Findings {
			lbl, err := review.ParseLabel(string(f.Label))
			if err != nil {
				lbl = review.LabelUnreviewed
			}
			_, err = tx.ExecContext(ctx, `
				INSERT INTO review_findings (
					case_result_id, finding_index, title, detail, file_path, line, label, ground_truth_id
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				caseResultID, fi, f.Title, f.Detail, f.FilePath, f.Line, string(lbl), f.GroundTruthID,
			)
			if err != nil {
				return 0, fmt.Errorf("insert finding %d for case %q: %w", fi, r.CaseID, err)
			}
		}

		for _, tag := range in.CaseTags[i] {
			var spanID any
			if tag.SpanIndex != nil && *tag.SpanIndex >= 0 && *tag.SpanIndex < len(spanIDs) {
				spanID = spanIDs[*tag.SpanIndex]
			}
			_, err := tx.ExecContext(ctx, `
				INSERT INTO failure_tags (case_result_id, span_id, tag, note, created_at)
				VALUES (?, ?, ?, ?, ?)`,
				caseResultID, spanID, strings.TrimSpace(tag.Tag), tag.Note, started.Format(time.RFC3339Nano),
			)
			if err != nil {
				return 0, fmt.Errorf("insert tag %q for case %q: %w", tag.Tag, r.CaseID, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit run: %w", err)
	}
	return runID, nil
}

// CountRunsBySource returns how many stored runs match source (e.g. "demo").
func (s *Store) CountRunsBySource(ctx context.Context, source string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE source = ?`, source).Scan(&n)
	return n, err
}

// ImportedSourcePaths returns the set of non-empty source_path values already
// stored in runs, used to skip duplicates during batch project imports.
func (s *Store) ImportedSourcePaths(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT source_path FROM runs WHERE source_path != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paths := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths[p] = true
	}
	return paths, rows.Err()
}

// A transcript can have no applicable checks (for instance, tests_pass needs
// a sandbox). Keep it available in history without awarding a perfect score.
const runColumns = `id, suite_name, suite_path, runner, model, effort, concurrency,
	source, repo, commit_sha, started_at, duration_ns, passed, failed, errored, total,
	input_tokens, output_tokens, cost_usd,
	source = 'import' AND NOT EXISTS (
		SELECT 1 FROM case_results c WHERE c.run_id = runs.id AND
		(c.ground_truth_count > 0 OR EXISTS (SELECT 1 FROM verdicts v WHERE v.case_result_id = c.id))
	)`

// ListRuns returns the most recent runs, newest first.
func (s *Store) ListRuns(ctx context.Context, limit int) ([]RunSummary, error) {
	return s.ListRunsFiltered(ctx, RunFilter{Limit: limit})
}

// ListRunsFiltered returns recent runs matching optional filter fields.
func (s *Store) ListRunsFiltered(ctx context.Context, f RunFilter) ([]RunSummary, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	var (
		clauses []string
		args    []any
	)
	if f.Suite != "" {
		clauses = append(clauses, "suite_name = ?")
		args = append(args, f.Suite)
	}
	if f.Runner != "" {
		clauses = append(clauses, "runner = ?")
		args = append(args, f.Runner)
	}
	if f.Model != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, f.Model)
	}
	if f.Effort != "" {
		clauses = append(clauses, "effort = ?")
		args = append(args, f.Effort)
	}
	if f.Source != "" {
		clauses = append(clauses, "source = ?")
		args = append(args, f.Source)
	}

	query := `
		SELECT ` + runColumns + ` FROM runs`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	runs := []RunSummary{}
	for rows.Next() {
		r, err := scanRunSummary(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// GetRun loads a single run with all of its cases, spans, verdicts, findings,
// failure tags, and aggregated review metrics.
func (s *Store) GetRun(ctx context.Context, id int64) (RunDetail, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+runColumns+` FROM runs
		WHERE id = ?`, id)
	summary, err := scanRunSummary(row)
	if errors.Is(err, sql.ErrNoRows) {
		return RunDetail{}, ErrNotFound
	}
	if err != nil {
		return RunDetail{}, err
	}

	detail := RunDetail{RunSummary: summary}
	caseRows, err := s.db.QueryContext(ctx, `
		SELECT id, case_id, status, output_text, diff, error_msg, model,
		       duration_ns, input_tokens, output_tokens, cost_usd,
		       ground_truth_count, failed_tool_calls, retry_loops
		FROM case_results
		WHERE run_id = ?
		ORDER BY case_index ASC`, id)
	if err != nil {
		return RunDetail{}, err
	}
	defer caseRows.Close()

	for caseRows.Next() {
		var (
			c     StoredCase
			durNs int64
		)
		if err := caseRows.Scan(
			&c.ID, &c.CaseID, &c.Status, &c.OutputText, &c.Diff, &c.ErrorMsg, &c.Model,
			&durNs, &c.Usage.InputTokens, &c.Usage.OutputTokens, &c.Usage.CostUSD,
			&c.GroundTruthCount, &c.Health.FailedToolCalls, &c.Health.RetryLoops,
		); err != nil {
			return RunDetail{}, err
		}
		c.Duration = time.Duration(durNs)
		detail.Cases = append(detail.Cases, c)
	}
	if err := caseRows.Err(); err != nil {
		return RunDetail{}, err
	}

	var caseMetrics []review.Metrics
	for i := range detail.Cases {
		cid := detail.Cases[i].ID
		spans, err := s.loadSpans(ctx, cid)
		if err != nil {
			return RunDetail{}, err
		}
		verdicts, err := s.loadVerdicts(ctx, cid)
		if err != nil {
			return RunDetail{}, err
		}
		findings, err := s.loadFindings(ctx, cid)
		if err != nil {
			return RunDetail{}, err
		}
		tags, err := s.loadTags(ctx, cid)
		if err != nil {
			return RunDetail{}, err
		}
		toolCount := 0
		for _, sp := range spans {
			if sp.Kind == trace.SpanTool {
				toolCount++
			}
		}
		detail.Cases[i].Health.ToolCalls = toolCount
		detail.Cases[i].Spans = spans
		detail.Cases[i].Verdicts = verdicts
		detail.Cases[i].Findings = findings
		detail.Cases[i].Tags = tags
		if detail.Cases[i].GroundTruthCount > 0 || len(findings) > 0 {
			m := review.Score(findings, detail.Cases[i].GroundTruthCount)
			detail.Cases[i].ReviewMetrics = &m
			caseMetrics = append(caseMetrics, m)
		}
	}
	if len(caseMetrics) > 0 {
		agg := review.Aggregate(caseMetrics)
		detail.ReviewMetrics = &agg
	}
	return detail, nil
}

// UpdateFinding updates a review finding's label and/or ground-truth bug match.
// Nil pointer arguments preserve the existing stored value; non-nil empty
// strings explicitly clear/reset the field.
func (s *Store) UpdateFinding(ctx context.Context, findingID int64, label *review.Label, groundTruthID *string) (review.Finding, review.Metrics, error) {
	var (
		f   review.Finding
		lbl string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, case_result_id, title, detail, file_path, line, label, ground_truth_id
		FROM review_findings WHERE id = ?`, findingID).
		Scan(&f.ID, &f.CaseResultID, &f.Title, &f.Detail, &f.FilePath, &f.Line, &lbl, &f.GroundTruthID)
	if errors.Is(err, sql.ErrNoRows) {
		return review.Finding{}, review.Metrics{}, ErrNotFound
	}
	if err != nil {
		return review.Finding{}, review.Metrics{}, err
	}
	f.Label = review.Label(lbl)

	if label != nil {
		parsed, err := review.ParseLabel(string(*label))
		if err != nil {
			return review.Finding{}, review.Metrics{}, err
		}
		f.Label = parsed
	}
	if groundTruthID != nil {
		f.GroundTruthID = strings.TrimSpace(*groundTruthID)
	}

	if _, err := s.db.ExecContext(ctx, `
		UPDATE review_findings
		SET label = ?, ground_truth_id = ?
		WHERE id = ?`, string(f.Label), f.GroundTruthID, findingID); err != nil {
		return review.Finding{}, review.Metrics{}, err
	}

	metrics, err := s.caseReviewMetrics(ctx, f.CaseResultID)
	if err != nil {
		return review.Finding{}, review.Metrics{}, err
	}
	return f, metrics, nil
}

// AddFinding inserts a new finding on caseResultID and returns it with updated
// case review metrics.
func (s *Store) AddFinding(ctx context.Context, caseResultID int64, f review.Finding) (review.Finding, review.Metrics, error) {
	f.Title = strings.TrimSpace(f.Title)
	if f.Title == "" {
		return review.Finding{}, review.Metrics{}, fmt.Errorf("finding title must not be empty")
	}
	lbl, err := review.ParseLabel(string(f.Label))
	if err != nil {
		return review.Finding{}, review.Metrics{}, err
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM case_results WHERE id = ?`, caseResultID).Scan(&exists); err != nil {
		return review.Finding{}, review.Metrics{}, err
	}
	if exists == 0 {
		return review.Finding{}, review.Metrics{}, ErrNotFound
	}

	var nextIdx int
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(finding_index), -1) + 1 FROM review_findings WHERE case_result_id = ?`, caseResultID).Scan(&nextIdx)

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO review_findings (case_result_id, finding_index, title, detail, file_path, line, label, ground_truth_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		caseResultID, nextIdx, f.Title, f.Detail, f.FilePath, f.Line, string(lbl), strings.TrimSpace(f.GroundTruthID),
	)
	if err != nil {
		return review.Finding{}, review.Metrics{}, err
	}
	f.ID, _ = res.LastInsertId()
	f.CaseResultID = caseResultID
	f.Label = lbl

	metrics, err := s.caseReviewMetrics(ctx, caseResultID)
	if err != nil {
		return review.Finding{}, review.Metrics{}, err
	}
	return f, metrics, nil
}

// AddTag attaches a failure-mode tag to a case (and optionally a specific span
// belonging to that case).
func (s *Store) AddTag(ctx context.Context, caseResultID int64, spanID *int64, tag, note string) (FailureTag, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return FailureTag{}, fmt.Errorf("tag must not be empty")
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM case_results WHERE id = ?`, caseResultID).Scan(&exists); err != nil {
		return FailureTag{}, err
	}
	if exists == 0 {
		return FailureTag{}, ErrNotFound
	}
	var spanArg any
	if spanID != nil {
		var spanOK int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM spans WHERE id = ? AND case_result_id = ?`, *spanID, caseResultID).Scan(&spanOK); err != nil {
			return FailureTag{}, err
		}
		if spanOK == 0 {
			return FailureTag{}, fmt.Errorf("span %d does not belong to case %d", *spanID, caseResultID)
		}
		spanArg = *spanID
	}

	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO failure_tags (case_result_id, span_id, tag, note, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		caseResultID, spanArg, tag, strings.TrimSpace(note), now.Format(time.RFC3339Nano),
	)
	if err != nil {
		return FailureTag{}, err
	}
	id, _ := res.LastInsertId()
	return FailureTag{
		ID:           id,
		CaseResultID: caseResultID,
		SpanID:       spanID,
		Tag:          tag,
		Note:         strings.TrimSpace(note),
		CreatedAt:    now,
	}, nil
}

// DeleteTag deletes a failure-mode tag by ID.
func (s *Store) DeleteTag(ctx context.Context, tagID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM failure_tags WHERE id = ?`, tagID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type variantKey struct {
	runner string
	model  string
	effort string
}

type benchAccum struct {
	latestRunID int64
	runs        int
	cases       int
	passed      int
	failed      int
	errored     int
	totalDurNs  int64
	totalTokens int
	totalCost   float64
	caseMetrics []review.Metrics
}

func (a *benchAccum) toScore(suiteName string) BenchmarkScore {
	score := BenchmarkScore{
		SuiteName:    suiteName,
		TotalTokens:  a.totalTokens,
		TotalCostUSD: round4(a.totalCost),
		Runs:         a.runs,
		Cases:        a.cases,
		Passed:       a.passed,
	}
	if a.cases > 0 {
		score.AvgDurationMs = (a.totalDurNs / int64(a.cases)) / int64(time.Millisecond)
		score.ScorePct = round1(float64(a.passed) / float64(a.cases) * 100)
		score.WrongPct = round1(float64(a.failed+a.errored) / float64(a.cases) * 100)
	}
	if len(a.caseMetrics) > 0 {
		agg := review.Aggregate(a.caseMetrics)
		score.Review = &agg
		if agg.GroundTruth > 0 {
			score.ScorePct = agg.RecallPct
		}
		if agg.GroundTruth > 0 || agg.Valid+agg.Plausible+agg.Wrong > 0 {
			score.WrongPct = agg.WrongPct
		}
	}
	return score
}

// Standings computes the Level 1 multi-benchmark leaderboard across variants.
func (s *Store) Standings(ctx context.Context, f RunFilter) ([]StandingsRow, error) {
	f.Limit = 1000
	runs, err := s.ListRunsFiltered(ctx, f)
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return []StandingsRow{}, nil
	}

	// Map variant -> suite -> accumulator.
	byVariant := map[variantKey]map[string]*benchAccum{}
	for _, r := range runs {
		if r.Ungraded {
			continue
		}
		k := variantKey{runner: r.Runner, model: r.Model, effort: r.Effort}
		if byVariant[k] == nil {
			byVariant[k] = map[string]*benchAccum{}
		}
		acc := byVariant[k][r.SuiteName]
		if acc == nil {
			acc = &benchAccum{}
			byVariant[k][r.SuiteName] = acc
		}
		acc.latestRunID = max(acc.latestRunID, r.ID)
		acc.runs++
		acc.cases += r.Total
		acc.passed += r.Passed
		acc.failed += r.Failed
		acc.errored += r.Errored
		acc.totalTokens += r.Usage.TotalTokens()
		acc.totalCost += r.Usage.CostUSD

		// Pull case durations and review findings for this run.
		detail, err := s.loadCaseStatsForRun(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		acc.totalDurNs += detail.totalDurNs
		acc.caseMetrics = append(acc.caseMetrics, detail.reviewMetrics...)
	}

	rows := make([]StandingsRow, 0, len(byVariant))
	for k, suites := range byVariant {
		row := StandingsRow{
			Runner:     k.runner,
			Model:      k.model,
			Effort:     k.effort,
			Benchmarks: make(map[string]BenchmarkScore, len(suites)),
		}
		var (
			scoreSum   float64
			wrongSum   float64
			totalDurMs int64
			benchCount int
		)
		for suiteName, acc := range suites {
			bs := acc.toScore(suiteName)
			row.Benchmarks[suiteName] = bs
			row.LatestRunID = max(row.LatestRunID, acc.latestRunID)
			row.RunCount += acc.runs
			row.CaseCount += acc.cases
			row.TotalTokens += acc.totalTokens
			row.TotalCostUSD += acc.totalCost
			totalDurMs += acc.totalDurNs / int64(time.Millisecond)
			scoreSum += bs.ScorePct
			wrongSum += bs.WrongPct
			benchCount++
		}
		if benchCount > 0 {
			row.ScorePct = round1(scoreSum / float64(benchCount))
			row.WrongPct = round1(wrongSum / float64(benchCount))
		}
		if row.CaseCount > 0 {
			row.AvgDurationMs = totalDurMs / int64(row.CaseCount)
		}
		row.TotalCostUSD = round4(row.TotalCostUSD)
		rows = append(rows, row)
	}

	slices.SortFunc(rows, func(a, b StandingsRow) int {
		if c := cmp.Compare(b.ScorePct, a.ScorePct); c != 0 {
			return c
		}
		if c := cmp.Compare(a.WrongPct, b.WrongPct); c != 0 {
			return c
		}
		if c := cmp.Compare(a.AvgDurationMs, b.AvgDurationMs); c != 0 {
			return c
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return rows, nil
}

// BenchmarkView returns the Level 2 per-benchmark variant breakdown and recent
// runs for suiteName.
func (s *Store) BenchmarkView(ctx context.Context, suiteName string, limit int) (BenchmarkDetail, error) {
	if limit <= 0 {
		limit = 50
	}
	runs, err := s.ListRunsFiltered(ctx, RunFilter{Suite: suiteName, Limit: limit})
	if err != nil {
		return BenchmarkDetail{}, err
	}
	standings, err := s.Standings(ctx, RunFilter{Suite: suiteName})
	if err != nil {
		return BenchmarkDetail{}, err
	}
	variants := make([]BenchmarkVariantRow, 0, len(standings))
	for _, st := range standings {
		bs, ok := st.Benchmarks[suiteName]
		if !ok {
			continue
		}
		variants = append(variants, BenchmarkVariantRow{
			LatestRunID:   st.LatestRunID,
			Runner:        st.Runner,
			Model:         st.Model,
			Effort:        st.Effort,
			ScorePct:      bs.ScorePct,
			WrongPct:      bs.WrongPct,
			AvgDurationMs: bs.AvgDurationMs,
			TotalTokens:   bs.TotalTokens,
			TotalCostUSD:  bs.TotalCostUSD,
			Runs:          bs.Runs,
			Cases:         bs.Cases,
			Passed:        bs.Passed,
			Review:        bs.Review,
		})
	}
	return BenchmarkDetail{
		SuiteName: suiteName,
		Variants:  variants,
		Runs:      runs,
	}, nil
}

// ErrorAnalysis returns aggregated failure-mode tag counts and trace-health
// stats across all runs (or filtered to one suiteName).
func (s *Store) ErrorAnalysis(ctx context.Context, suiteName string) (ErrorAnalysisSummary, error) {
	summary := ErrorAnalysisSummary{SuiteName: suiteName, Tags: []TagCount{}}

	var (
		where string
		args  []any
	)
	if suiteName != "" {
		where = " WHERE r.suite_name = ?"
		args = append(args, suiteName)
	}

	err := s.db.QueryRowContext(ctx, `
		SELECT
			COUNT(c.id),
			COALESCE(SUM(CASE WHEN c.status != 'PASS' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(c.failed_tool_calls), 0),
			COALESCE(SUM(c.retry_loops), 0),
			COALESCE(SUM(CASE WHEN c.retry_loops > 0 THEN 1 ELSE 0 END), 0)
		FROM case_results c
		JOIN runs r ON r.id = c.run_id`+where, args...).
		Scan(&summary.TotalCases, &summary.FailedCases, &summary.TotalFailedToolCalls, &summary.TotalRetryLoops, &summary.CasesWithRetryLoops)
	if err != nil {
		return ErrorAnalysisSummary{}, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT ft.tag, COUNT(*) AS cnt
		FROM failure_tags ft
		JOIN case_results c ON c.id = ft.case_result_id
		JOIN runs r ON r.id = c.run_id`+where+`
		GROUP BY ft.tag
		ORDER BY cnt DESC, ft.tag ASC`, args...)
	if err != nil {
		return ErrorAnalysisSummary{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var tc TagCount
		if err := rows.Scan(&tc.Tag, &tc.Count); err != nil {
			return ErrorAnalysisSummary{}, err
		}
		summary.Tags = append(summary.Tags, tc)
	}
	return summary, rows.Err()
}

type runCaseStats struct {
	totalDurNs    int64
	reviewMetrics []review.Metrics
}

func (s *Store) loadCaseStatsForRun(ctx context.Context, runID int64) (runCaseStats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, duration_ns, ground_truth_count
		FROM case_results
		WHERE run_id = ?`, runID)
	if err != nil {
		return runCaseStats{}, err
	}
	defer rows.Close()

	type caseRow struct {
		id      int64
		gtCount int
	}
	var (
		stats runCaseStats
		cases []caseRow
	)
	for rows.Next() {
		var (
			id, durNs int64
			gtCount   int
		)
		if err := rows.Scan(&id, &durNs, &gtCount); err != nil {
			return runCaseStats{}, err
		}
		stats.totalDurNs += durNs
		cases = append(cases, caseRow{id: id, gtCount: gtCount})
	}
	if err := rows.Err(); err != nil {
		return runCaseStats{}, err
	}

	for _, c := range cases {
		findings, err := s.loadFindings(ctx, c.id)
		if err != nil {
			return runCaseStats{}, err
		}
		if c.gtCount > 0 || len(findings) > 0 {
			stats.reviewMetrics = append(stats.reviewMetrics, review.Score(findings, c.gtCount))
		}
	}
	return stats, nil
}

func (s *Store) caseReviewMetrics(ctx context.Context, caseResultID int64) (review.Metrics, error) {
	var gtCount int
	if err := s.db.QueryRowContext(ctx, `SELECT ground_truth_count FROM case_results WHERE id = ?`, caseResultID).Scan(&gtCount); err != nil {
		return review.Metrics{}, err
	}
	findings, err := s.loadFindings(ctx, caseResultID)
	if err != nil {
		return review.Metrics{}, err
	}
	return review.Score(findings, gtCount), nil
}

func (s *Store) loadSpans(ctx context.Context, caseResultID int64) ([]trace.Span, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, kind, name, start_ns, duration_ns, input, output, failed,
		       input_tokens, output_tokens, cost_usd
		FROM spans
		WHERE case_result_id = ?
		ORDER BY span_index ASC`, caseResultID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var spans []trace.Span
	for rows.Next() {
		var (
			sp             trace.Span
			kind           string
			startNs, durNs int64
			failedInt      int
		)
		if err := rows.Scan(
			&sp.ID, &kind, &sp.Name, &startNs, &durNs, &sp.Input, &sp.Output, &failedInt,
			&sp.Usage.InputTokens, &sp.Usage.OutputTokens, &sp.Usage.CostUSD,
		); err != nil {
			return nil, err
		}
		sp.Kind = trace.SpanKind(kind)
		sp.Start = time.Duration(startNs)
		sp.Duration = time.Duration(durNs)
		sp.Failed = failedInt != 0
		spans = append(spans, sp)
	}
	return spans, rows.Err()
}

func (s *Store) loadVerdicts(ctx context.Context, caseResultID int64) ([]check.Verdict, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT check_kind, pass, detail
		FROM verdicts
		WHERE case_result_id = ?
		ORDER BY verdict_index ASC`, caseResultID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var verdicts []check.Verdict
	for rows.Next() {
		var (
			v       check.Verdict
			passInt int
		)
		if err := rows.Scan(&v.Check, &passInt, &v.Detail); err != nil {
			return nil, err
		}
		v.Pass = passInt != 0
		verdicts = append(verdicts, v)
	}
	return verdicts, rows.Err()
}

func (s *Store) loadFindings(ctx context.Context, caseResultID int64) ([]review.Finding, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, case_result_id, title, detail, file_path, line, label, ground_truth_id
		FROM review_findings
		WHERE case_result_id = ?
		ORDER BY finding_index ASC, id ASC`, caseResultID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var findings []review.Finding
	for rows.Next() {
		var (
			f   review.Finding
			lbl string
		)
		if err := rows.Scan(&f.ID, &f.CaseResultID, &f.Title, &f.Detail, &f.FilePath, &f.Line, &lbl, &f.GroundTruthID); err != nil {
			return nil, err
		}
		f.Label = review.Label(lbl)
		findings = append(findings, f)
	}
	return findings, rows.Err()
}

func (s *Store) loadTags(ctx context.Context, caseResultID int64) ([]FailureTag, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, case_result_id, span_id, tag, note, created_at
		FROM failure_tags
		WHERE case_result_id = ?
		ORDER BY id ASC`, caseResultID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tags []FailureTag
	for rows.Next() {
		var (
			t       FailureTag
			spanID  sql.NullInt64
			created string
		)
		if err := rows.Scan(&t.ID, &t.CaseResultID, &spanID, &t.Tag, &t.Note, &created); err != nil {
			return nil, err
		}
		if spanID.Valid {
			v := spanID.Int64
			t.SpanID = &v
		}
		if parsed, err := time.Parse(time.RFC3339Nano, created); err == nil {
			t.CreatedAt = parsed
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRunSummary(sc rowScanner) (RunSummary, error) {
	var (
		r       RunSummary
		started string
		durNs   int64
	)
	if err := sc.Scan(
		&r.ID, &r.SuiteName, &r.SuitePath, &r.Runner, &r.Model, &r.Effort, &r.Concurrency,
		&r.Source, &r.Repo, &r.CommitSHA, &started, &durNs,
		&r.Passed, &r.Failed, &r.Errored, &r.Total,
		&r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.CostUSD, &r.Ungraded,
	); err != nil {
		return RunSummary{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, started)
	if err != nil {
		return RunSummary{}, fmt.Errorf("parse started_at %q: %w", started, err)
	}
	r.StartedAt = t
	r.Duration = time.Duration(durNs)
	return r, nil
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
