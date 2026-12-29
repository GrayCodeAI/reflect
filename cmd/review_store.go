package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	reviewcontracts "github.com/GrayCodeAI/reflect/internal/contracts/review"
	"github.com/GrayCodeAI/reflect/internal/storage"
	_ "modernc.org/sqlite"
)

// ReviewStatus represents the state of a review.
type ReviewStatus string

const (
	ReviewStatusPending ReviewStatus = "pending"
	ReviewStatusRunning ReviewStatus = "running"
	ReviewStatusOpen    ReviewStatus = "open"
	ReviewStatusPassed  ReviewStatus = "passed"
	ReviewStatusFixed   ReviewStatus = "fixed"
	ReviewStatusClosed  ReviewStatus = "closed"
	ReviewStatusFailed  ReviewStatus = "failed" // review process itself failed
)

// ReviewRecord represents a persisted review in the SQLite store.
type ReviewRecord struct {
	ID          int64
	SHA         string
	Status      ReviewStatus
	Findings    []reviewcontracts.Finding
	Report      string
	MaxSeverity string
	TokensUsed  int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (r *ReviewRecord) shortSHA() string {
	return r.SHA[:min(8, len(r.SHA))]
}

// A lack of findings by itself says nothing about whether the checks ran.
func (r *ReviewRecord) outcomeNote() string {
	switch r.Status {
	case ReviewStatusRunning, ReviewStatusPending:
		return "Review still in progress."
	case ReviewStatusFailed:
		if line, _, _ := strings.Cut(r.Report, "\n"); strings.HasPrefix(line, "Review incomplete.") {
			return line
		}
		return "Review failed. Run the review again to retry."
	case ReviewStatusPassed:
		return "No issues found."
	}
	if len(r.Findings) == 0 {
		return "No findings recorded."
	}
	return ""
}

const reviewSchema = `
CREATE TABLE IF NOT EXISTS reviews (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    sha TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    findings_json TEXT DEFAULT '[]',
    report TEXT DEFAULT '',
    max_severity TEXT DEFAULT 'info',
    tokens_used INTEGER DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_reviews_sha ON reviews(sha);
CREATE INDEX IF NOT EXISTS idx_reviews_status ON reviews(status);
CREATE INDEX IF NOT EXISTS idx_reviews_created ON reviews(created_at DESC);
`

// ReviewStore provides SQLite-backed review persistence.
type ReviewStore struct {
	db *sql.DB
	mu sync.RWMutex
}

func openCurrentReviewStore() (*ReviewStore, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("get project directory: %w", err)
	}
	return OpenReviewStore(dir)
}

// OpenReviewStore opens or creates the review database.
func OpenReviewStore(projectDir string) (*ReviewStore, error) {
	dbDir := storage.ProjectStateDir(projectDir)
	// #nosec G301 -- project state dir holds private review data, owner/group only
	if err := os.MkdirAll(dbDir, 0o750); err != nil {
		return nil, fmt.Errorf("create review db directory: %w", err)
	}
	dbPath := filepath.Join(dbDir, "reviews.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open review db: %w", err)
	}
	// The pragmas below are connection-local. Concurrent CLI processes may
	// briefly contend for the write lock when claiming the same commit.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), "PRAGMA busy_timeout=5000"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA foreign_keys=ON"); err != nil {
		_ = db.Close()
		return nil, err
	}

	s := &ReviewStore{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *ReviewStore) migrate() error {
	_, err := s.db.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS review_schema_version (version INTEGER PRIMARY KEY)`)
	if err != nil {
		return err
	}
	var current int
	if err := s.db.QueryRowContext(context.Background(), "SELECT COALESCE(MAX(version), 0) FROM review_schema_version").Scan(&current); err != nil {
		return fmt.Errorf("read review schema version: %w", err)
	}

	migrations := []string{reviewSchema}
	for i := current; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return err
		}
		for _, stmt := range splitReviewStatements(migrations[i]) {
			stmt = strings.TrimSpace(stmt)
			if stmt == "" {
				continue
			}
			if _, err := tx.ExecContext(context.Background(), stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("migration %d: %w", i+1, err)
			}
		}
		if _, err := tx.ExecContext(context.Background(), "INSERT OR IGNORE INTO review_schema_version (version) VALUES (?)", i+1); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Start claims a commit in one statement. A zero ID means another attempt is
// already running or complete. Only a failed attempt can be retried.
func (s *ReviewStore) Start(sha string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(context.Background(), `
		INSERT INTO reviews (sha, status)
		SELECT ?, 'running'
		WHERE COALESCE((SELECT status FROM reviews WHERE sha=? ORDER BY id DESC LIMIT 1), 'failed') = 'failed'`,
		sha, sha)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	return res.LastInsertId()
}

// Create inserts a new review record and returns its ID.
func (s *ReviewStore) Create(sha string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(
		context.Background(),
		"INSERT INTO reviews (sha, status) VALUES (?, ?)",
		sha, ReviewStatusPending,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Update sets the review result after completion.
func (s *ReviewStore) Update(id int64, status ReviewStatus, result *reviewcontracts.Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// A report write can fail while the smaller status update still works.
	// Leave this attempt retryable and preserve the original error.
	failed := func(err error) error {
		return errors.Join(err, s.setStatusLocked(id, ReviewStatusFailed))
	}
	if result == nil {
		return failed(errors.New("missing review result"))
	}
	findingsJSON, err := json.Marshal(result.Findings)
	if err != nil {
		return failed(fmt.Errorf("encode review findings: %w", err))
	}
	maxSev := result.MaxSeverity().String()

	res, err := s.db.ExecContext(
		context.Background(),
		`UPDATE reviews SET status=?, findings_json=?, report=?, max_severity=?, tokens_used=?, updated_at=CURRENT_TIMESTAMP WHERE id=? AND status IN ('pending', 'running')`,
		status, string(findingsJSON), result.Report, maxSev, result.Stats.TokensUsed, id,
	)
	if err != nil {
		return failed(err)
	}
	return checkReviewWrite(id, res, nil)
}

// SetStatus updates only the status field.
func (s *ReviewStore) SetStatus(id int64, status ReviewStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setStatusLocked(id, status)
}

func (s *ReviewStore) setStatusLocked(id int64, status ReviewStatus) error {
	q := "UPDATE reviews SET status=?, updated_at=CURRENT_TIMESTAMP WHERE id=?"
	switch status {
	case ReviewStatusRunning:
		q += " AND status='pending'"
	case ReviewStatusPassed, ReviewStatusFailed, ReviewStatusOpen:
		q += " AND status IN ('pending','running')"
	case ReviewStatusFixed:
		q += " AND status='open'"
	case ReviewStatusClosed:
		// An explicit close can stop a review that is still running.
	default:
		return fmt.Errorf("invalid review transition to %q", status)
	}
	res, err := s.db.ExecContext(context.Background(), q, status, id)
	return checkReviewWrite(id, res, err)
}

func checkReviewWrite(id int64, res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("review #%d is missing or has changed status", id)
	}
	return nil
}

// Get retrieves a single review by ID.
func (s *ReviewStore) Get(id int64) (*ReviewRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.scanOne(s.db.QueryRowContext(
		context.Background(),
		"SELECT id, sha, status, findings_json, report, max_severity, tokens_used, created_at, updated_at FROM reviews WHERE id=?", id,
	))
}

// GetBySHA retrieves the latest review for a commit.
func (s *ReviewStore) GetBySHA(sha string) (*ReviewRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.scanOne(s.db.QueryRowContext(
		context.Background(),
		"SELECT id, sha, status, findings_json, report, max_severity, tokens_used, created_at, updated_at FROM reviews WHERE sha=? ORDER BY id DESC LIMIT 1", sha,
	))
}

// Look up at most two distinct commits. A retry of the same SHA does
// not make its prefix ambiguous. Callers supply a hex-only prefix.
func (s *ReviewStore) byPrefix(prefix string) (*ReviewRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	records, err := s.query(`SELECT id, sha, status, findings_json, report, max_severity, tokens_used, created_at, updated_at
		FROM reviews WHERE id IN (
			SELECT MAX(id) FROM reviews WHERE sha GLOB ? GROUP BY sha LIMIT 2
		)`, prefix+"*")
	if err != nil {
		return nil, err
	}
	switch len(records) {
	case 0:
		return nil, sql.ErrNoRows
	case 1:
		return records[0], nil
	default:
		return nil, fmt.Errorf("ambiguous commit prefix %q, use a longer SHA or review ID", prefix)
	}
}

// ListOpen returns all reviews with open/pending/running status.
func (s *ReviewStore) ListOpen() ([]*ReviewRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.query("SELECT id, sha, status, findings_json, report, max_severity, tokens_used, created_at, updated_at FROM reviews WHERE status IN ('pending','running','open') ORDER BY id DESC")
}

// ListAll returns all reviews ordered by creation time.
func (s *ReviewStore) ListAll(limit int) ([]*ReviewRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.query(fmt.Sprintf("SELECT id, sha, status, findings_json, report, max_severity, tokens_used, created_at, updated_at FROM reviews ORDER BY id DESC LIMIT %d", limit))
}

// Summary returns counts by status.
func (s *ReviewStore) Summary() (map[ReviewStatus]int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.QueryContext(context.Background(), "SELECT status, COUNT(*) FROM reviews GROUP BY status")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	m := make(map[ReviewStatus]int)
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		m[ReviewStatus(status)] = count
	}
	return m, rows.Err()
}

// Close checkpoints the WAL and closes the database.
// Running PRAGMA wal_checkpoint(TRUNCATE) before close ensures that
// .db-wal and .db-shm files are cleaned up after all data is safely
// flushed to the main database file.
func (s *ReviewStore) Close() error {
	// Checkpoint WAL to flush all data into the main db and truncate
	// the WAL file, so no .db-wal / .db-shm files linger on disk.
	if _, err := s.db.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = s.db.Close()
		return fmt.Errorf("checkpoint review WAL: %w", err)
	}
	return s.db.Close()
}

func (s *ReviewStore) scanOne(row *sql.Row) (*ReviewRecord, error) {
	r := &ReviewRecord{}
	var findingsJSON, status string
	err := row.Scan(&r.ID, &r.SHA, &status, &findingsJSON, &r.Report, &r.MaxSeverity, &r.TokensUsed, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	r.Status = ReviewStatus(status)
	if err := json.Unmarshal([]byte(findingsJSON), &r.Findings); err != nil {
		return nil, fmt.Errorf("decode findings for review %d: %w", r.ID, err)
	}
	return r, nil
}

func (s *ReviewStore) query(q string, args ...any) ([]*ReviewRecord, error) {
	rows, err := s.db.QueryContext(context.Background(), q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var results []*ReviewRecord
	for rows.Next() {
		r := &ReviewRecord{}
		var findingsJSON, status string
		if err := rows.Scan(&r.ID, &r.SHA, &status, &findingsJSON, &r.Report, &r.MaxSeverity, &r.TokensUsed, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Status = ReviewStatus(status)
		if err := json.Unmarshal([]byte(findingsJSON), &r.Findings); err != nil {
			return nil, fmt.Errorf("decode findings for review %d: %w", r.ID, err)
		}
		results = append(results, r)
	}
	return results, rows.Err()
}

func splitReviewStatements(s string) []string {
	return strings.Split(s, ";")
}
