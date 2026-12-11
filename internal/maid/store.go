package maid

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// JobRecord is the durable SQLite representation of one Mio task ledger entry.
type JobRecord struct {
	UID          string
	Channel      string
	Seq          int
	Goal         string
	WorkDir      string
	Status       string // queued | running | waiting_input | done | failed | cancelled | interrupted
	Progress     string
	PendingAsk   string
	Summary      string
	ReportPath   string
	Deliverables []string
	Steps        int
	PromptTokens int
	CachedTokens int
	CreatedAt    time.Time
	UpdatedAt    time.Time
	FinishedAt   time.Time
}

// JobStore persists Mio jobs inside Snowball's shared state.db (maid_jobs table).
type JobStore struct {
	db *sql.DB
}

// NewJobStore initializes the maid_jobs schema on db.
func NewJobStore(db *sql.DB) (*JobStore, error) {
	if db == nil {
		return nil, fmt.Errorf("maid job store requires non-nil db")
	}
	const schema = `
CREATE TABLE IF NOT EXISTS maid_jobs (
	uid           TEXT PRIMARY KEY,
	channel       TEXT NOT NULL,
	seq           INTEGER NOT NULL,
	goal          TEXT NOT NULL,
	workdir       TEXT NOT NULL DEFAULT '',
	status        TEXT NOT NULL,
	progress      TEXT NOT NULL DEFAULT '',
	pending_ask   TEXT NOT NULL DEFAULT '',
	summary       TEXT NOT NULL DEFAULT '',
	report_path   TEXT NOT NULL DEFAULT '',
	deliverables  TEXT NOT NULL DEFAULT '[]',
	steps         INTEGER NOT NULL DEFAULT 0,
	prompt_tokens INTEGER NOT NULL DEFAULT 0,
	cached_tokens INTEGER NOT NULL DEFAULT 0,
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL,
	finished_at   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_maid_jobs_channel_seq ON maid_jobs(channel, seq DESC);
`
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("init maid_jobs schema: %w", err)
	}
	return &JobStore{db: db}, nil
}

// RecoverStale marks jobs left active from a previous crashed/restarted process as interrupted.
func (s *JobStore) RecoverStale() (int64, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(
		`UPDATE maid_jobs
		 SET status = 'interrupted', pending_ask = '', updated_at = ?, finished_at = ?
		 WHERE status IN ('queued', 'running', 'waiting_input')`,
		now, now,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// NextSeq returns the next monotonic per-channel task sequence number (#1, #2, ...).
func (s *JobStore) NextSeq(channel string) (int, error) {
	var maxSeq int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM maid_jobs WHERE channel = ?`, channel).Scan(&maxSeq); err != nil {
		return 0, err
	}
	return maxSeq + 1, nil
}

// Upsert persists or updates a JobRecord.
func (s *JobStore) Upsert(rec JobRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	rec.UpdatedAt = time.Now().UTC()
	delivJSON, _ := json.Marshal(rec.Deliverables)
	if len(rec.Deliverables) == 0 {
		delivJSON = []byte("[]")
	}
	finStr := ""
	if !rec.FinishedAt.IsZero() {
		finStr = rec.FinishedAt.UTC().Format(time.RFC3339)
	}
	_, err := s.db.Exec(
		`INSERT INTO maid_jobs
		 (uid, channel, seq, goal, workdir, status, progress, pending_ask, summary, report_path, deliverables,
		  steps, prompt_tokens, cached_tokens, created_at, updated_at, finished_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(uid) DO UPDATE SET
		  workdir=excluded.workdir,
		  status=excluded.status,
		  progress=excluded.progress,
		  pending_ask=excluded.pending_ask,
		  summary=excluded.summary,
		  report_path=excluded.report_path,
		  deliverables=excluded.deliverables,
		  steps=excluded.steps,
		  prompt_tokens=excluded.prompt_tokens,
		  cached_tokens=excluded.cached_tokens,
		  updated_at=excluded.updated_at,
		  finished_at=excluded.finished_at`,
		rec.UID, rec.Channel, rec.Seq, rec.Goal, rec.WorkDir, rec.Status,
		rec.Progress, rec.PendingAsk, rec.Summary, rec.ReportPath, string(delivJSON),
		rec.Steps, rec.PromptTokens, rec.CachedTokens,
		rec.CreatedAt.UTC().Format(time.RFC3339), rec.UpdatedAt.UTC().Format(time.RFC3339), finStr,
	)
	return err
}

// FindLatest looks up a job in channel by seq (>0), keyword, or most recent when both are empty.
func (s *JobStore) FindLatest(channel string, seq int, keyword string) (*JobRecord, error) {
	var row *sql.Row
	kw := strings.TrimSpace(keyword)
	switch {
	case seq > 0:
		row = s.db.QueryRow(
			`SELECT uid, channel, seq, goal, workdir, status, progress, pending_ask, summary, report_path, deliverables,
			        steps, prompt_tokens, cached_tokens, created_at, updated_at, finished_at
			 FROM maid_jobs WHERE channel = ? AND seq = ? LIMIT 1`, channel, seq,
		)
	case kw != "":
		row = s.db.QueryRow(
			`SELECT uid, channel, seq, goal, workdir, status, progress, pending_ask, summary, report_path, deliverables,
			        steps, prompt_tokens, cached_tokens, created_at, updated_at, finished_at
			 FROM maid_jobs WHERE channel = ? AND LOWER(goal) LIKE ? ORDER BY seq DESC LIMIT 1`,
			channel, "%"+strings.ToLower(kw)+"%",
		)
	default:
		row = s.db.QueryRow(
			`SELECT uid, channel, seq, goal, workdir, status, progress, pending_ask, summary, report_path, deliverables,
			        steps, prompt_tokens, cached_tokens, created_at, updated_at, finished_at
			 FROM maid_jobs WHERE channel = ? ORDER BY seq DESC LIMIT 1`, channel,
		)
	}
	var rec JobRecord
	var delivJSON, createdStr, updatedStr, finStr string
	err := row.Scan(
		&rec.UID, &rec.Channel, &rec.Seq, &rec.Goal, &rec.WorkDir, &rec.Status,
		&rec.Progress, &rec.PendingAsk, &rec.Summary, &rec.ReportPath, &delivJSON,
		&rec.Steps, &rec.PromptTokens, &rec.CachedTokens, &createdStr, &updatedStr, &finStr,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if delivJSON != "" && delivJSON != "[]" {
		_ = json.Unmarshal([]byte(delivJSON), &rec.Deliverables)
	}
	rec.CreatedAt, _ = time.Parse(time.RFC3339, createdStr)
	rec.UpdatedAt, _ = time.Parse(time.RFC3339, updatedStr)
	if finStr != "" {
		rec.FinishedAt, _ = time.Parse(time.RFC3339, finStr)
	}
	return &rec, nil
}
