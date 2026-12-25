// Package store persists benchmark runs, case outcomes, trace spans, and
// check verdicts in a local SQLite database.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/OmChauhan9/evalboard/internal/check"
	"github.com/OmChauhan9/evalboard/internal/eval"
	"github.com/OmChauhan9/evalboard/internal/trace"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a requested run ID does not exist.
var ErrNotFound = errors.New("run not found")

const schema = `
CREATE TABLE IF NOT EXISTS runs (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	suite_name    TEXT    NOT NULL,
	suite_path    TEXT    NOT NULL,
	runner        TEXT    NOT NULL,
	model         TEXT    NOT NULL DEFAULT '',
	effort        TEXT    NOT NULL DEFAULT '',
	concurrency   INTEGER NOT NULL DEFAULT 1,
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
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id        INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
	case_index    INTEGER NOT NULL,
	case_id       TEXT    NOT NULL,
	status        TEXT    NOT NULL,
	output_text   TEXT    NOT NULL DEFAULT '',
	diff          TEXT    NOT NULL DEFAULT '',
	error_msg     TEXT    NOT NULL DEFAULT '',
	model         TEXT    NOT NULL DEFAULT '',
	duration_ns   INTEGER NOT NULL,
	input_tokens  INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cost_usd      REAL    NOT NULL DEFAULT 0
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
`

// Store wraps a SQLite database connection for EvalBoard run history.
type Store struct {
	db *sql.DB
}

// RunInput holds everything needed to persist one completed benchmark run.
type RunInput struct {
	SuiteName   string
	SuitePath   string
	Runner      string
	Model       string
	Effort      string
	Concurrency int
	StartedAt   time.Time
	Duration    time.Duration
	Results     []eval.CaseResult
}

// RunSummary is the top-level metadata for a stored run.
type RunSummary struct {
	ID          int64
	SuiteName   string
	SuitePath   string
	Runner      string
	Model       string
	Effort      string
	Concurrency int
	StartedAt   time.Time
	Duration    time.Duration
	Passed      int
	Failed      int
	Errored     int
	Total       int
	Usage       trace.Usage
}

// StoredCase is a case result loaded back from SQLite, including its trace
// spans and check verdicts.
type StoredCase struct {
	CaseID     string
	Status     string
	OutputText string
	Diff       string
	ErrorMsg   string
	Model      string
	Duration   time.Duration
	Usage      trace.Usage
	Spans      []trace.Span
	Verdicts   []check.Verdict
}

// RunDetail combines a RunSummary with all of its stored case results.
type RunDetail struct {
	RunSummary
	Cases []StoredCase
}

// Open opens (or creates) the SQLite database at path and applies the schema.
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
		"PRAGMA foreign_keys = ON;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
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
	return &Store{db: db}, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// SaveRun stores a run and all of its case results, spans, and verdicts in a
// single transaction, returning the assigned run ID.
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO runs (
			suite_name, suite_path, runner, model, effort, concurrency,
			started_at, duration_ns, passed, failed, errored, total,
			input_tokens, output_tokens, cost_usd
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.SuiteName, in.SuitePath, in.Runner, resolvedModel, in.Effort, concurrency,
		started.Format(time.RFC3339Nano), int64(in.Duration), passed, failed, errored, len(in.Results),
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
		caseRes, err := tx.ExecContext(ctx, `
			INSERT INTO case_results (
				run_id, case_index, case_id, status, output_text, diff, error_msg,
				model, duration_ns, input_tokens, output_tokens, cost_usd
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			runID, i, r.CaseID, r.Status().String(), r.Output.Text, r.Output.Diff, errMsg,
			r.Output.Model, int64(r.Output.Duration),
			r.Output.Usage.InputTokens, r.Output.Usage.OutputTokens, r.Output.Usage.CostUSD,
		)
		if err != nil {
			return 0, fmt.Errorf("insert case %q: %w", r.CaseID, err)
		}
		caseResultID, err := caseRes.LastInsertId()
		if err != nil {
			return 0, err
		}

		for si, sp := range r.Output.Spans {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO spans (
					case_result_id, span_index, kind, name, start_ns, duration_ns,
					input, output, input_tokens, output_tokens, cost_usd
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				caseResultID, si, string(sp.Kind), sp.Name, int64(sp.Start), int64(sp.Duration),
				sp.Input, sp.Output, sp.Usage.InputTokens, sp.Usage.OutputTokens, sp.Usage.CostUSD,
			)
			if err != nil {
				return 0, fmt.Errorf("insert span %d for case %q: %w", si, r.CaseID, err)
			}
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
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit run: %w", err)
	}
	return runID, nil
}

// ListRuns returns the most recent runs, newest first.
func (s *Store) ListRuns(ctx context.Context, limit int) ([]RunSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, suite_name, suite_path, runner, model, effort, concurrency,
		       started_at, duration_ns, passed, failed, errored, total,
		       input_tokens, output_tokens, cost_usd
		FROM runs
		ORDER BY id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var runs []RunSummary
	for rows.Next() {
		r, err := scanRunSummary(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// GetRun loads a single run with all of its case results, spans, and verdicts.
func (s *Store) GetRun(ctx context.Context, id int64) (RunDetail, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, suite_name, suite_path, runner, model, effort, concurrency,
		       started_at, duration_ns, passed, failed, errored, total,
		       input_tokens, output_tokens, cost_usd
		FROM runs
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
		       duration_ns, input_tokens, output_tokens, cost_usd
		FROM case_results
		WHERE run_id = ?
		ORDER BY case_index ASC`, id)
	if err != nil {
		return RunDetail{}, err
	}
	defer caseRows.Close()

	var caseIDs []int64
	for caseRows.Next() {
		var (
			rowID int64
			c     StoredCase
			durNs int64
		)
		if err := caseRows.Scan(
			&rowID, &c.CaseID, &c.Status, &c.OutputText, &c.Diff, &c.ErrorMsg, &c.Model,
			&durNs, &c.Usage.InputTokens, &c.Usage.OutputTokens, &c.Usage.CostUSD,
		); err != nil {
			return RunDetail{}, err
		}
		c.Duration = time.Duration(durNs)
		caseIDs = append(caseIDs, rowID)
		detail.Cases = append(detail.Cases, c)
	}
	if err := caseRows.Err(); err != nil {
		return RunDetail{}, err
	}

	for i, caseResultID := range caseIDs {
		spans, err := s.loadSpans(ctx, caseResultID)
		if err != nil {
			return RunDetail{}, err
		}
		verdicts, err := s.loadVerdicts(ctx, caseResultID)
		if err != nil {
			return RunDetail{}, err
		}
		detail.Cases[i].Spans = spans
		detail.Cases[i].Verdicts = verdicts
	}
	return detail, nil
}

func (s *Store) loadSpans(ctx context.Context, caseResultID int64) ([]trace.Span, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT kind, name, start_ns, duration_ns, input, output,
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
		)
		if err := rows.Scan(
			&kind, &sp.Name, &startNs, &durNs, &sp.Input, &sp.Output,
			&sp.Usage.InputTokens, &sp.Usage.OutputTokens, &sp.Usage.CostUSD,
		); err != nil {
			return nil, err
		}
		sp.Kind = trace.SpanKind(kind)
		sp.Start = time.Duration(startNs)
		sp.Duration = time.Duration(durNs)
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
		&started, &durNs, &r.Passed, &r.Failed, &r.Errored, &r.Total,
		&r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.CostUSD,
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
