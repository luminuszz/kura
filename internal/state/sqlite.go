package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const maxActivityRows = 200

// FileRecord represents the synced state of a single file under a target.
type FileRecord struct {
	Target    string
	RelPath   string
	Size      int64
	MtimeNS   int64
	SHA256    string
	RemoteKey string
	Encrypted bool
	SyncedAt  time.Time
}

// RetryRecord represents a pending retry operation for a file.
type RetryRecord struct {
	ID          int64
	Target      string
	RelPath     string
	Op          string
	Attempts    int
	NextRetryAt time.Time
	LastError   string
	CreatedAt   time.Time
}

// ActivityRecord represents a completed or failed sync operation.
type ActivityRecord struct {
	ID        int64
	Target    string
	RelPath   string
	Op        string
	Status    string
	Size      int64
	Error     string
	CreatedAt time.Time
}

// TargetStats summarizes synced files for a target.
type TargetStats struct {
	Target     string
	FileCount  int64
	TotalBytes int64
	LastSyncAt *time.Time
}

// Store defines persistence operations for Kura's sync state, retry queue, and activity log.
type Store interface {
	Close() error
	GetFile(ctx context.Context, target, relPath string) (*FileRecord, error)
	UpsertFile(ctx context.Context, rec FileRecord) error
	DeleteFile(ctx context.Context, target, relPath string) error
	ListFilesByTarget(ctx context.Context, target string) ([]FileRecord, error)
	GetTargetStats(ctx context.Context, target string) (TargetStats, error)
	EnqueueRetry(ctx context.Context, target, relPath, op, lastErr string, backoff time.Duration) error
	DueRetries(ctx context.Context, now time.Time, limit int) ([]RetryRecord, error)
	DeleteRetry(ctx context.Context, target, relPath string) error
	ListRetries(ctx context.Context) ([]RetryRecord, error)
	FlushRetries(ctx context.Context) error
	RecordActivity(ctx context.Context, rec ActivityRecord) error
	RecentActivity(ctx context.Context, limit int) ([]ActivityRecord, error)
}

// SQLiteStore implements Store backed by SQLite via modernc.org/sqlite.
type SQLiteStore struct {
	db *sql.DB
}

// Open creates parent directories if needed, opens the SQLite database in WAL mode
// with busy_timeout=5000, and runs schema migrations.
func Open(dbPath string) (*SQLiteStore, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db parent dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if err := configureAndMigrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &SQLiteStore{db: db}, nil
}

func configureAndMigrate(db *sql.DB) error {
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			return fmt.Errorf("exec %q: %w", p, err)
		}
	}

	const schema = `
CREATE TABLE IF NOT EXISTS files (
	target     TEXT    NOT NULL,
	rel_path   TEXT    NOT NULL,
	size       INTEGER NOT NULL,
	mtime_ns   INTEGER NOT NULL,
	sha256     TEXT    NOT NULL,
	remote_key TEXT    NOT NULL,
	encrypted  INTEGER NOT NULL,
	synced_at  INTEGER NOT NULL,
	PRIMARY KEY (target, rel_path)
);

CREATE TABLE IF NOT EXISTS retries (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	target        TEXT    NOT NULL,
	rel_path      TEXT    NOT NULL,
	op            TEXT    NOT NULL,
	attempts      INTEGER NOT NULL,
	next_retry_at INTEGER NOT NULL,
	last_error    TEXT    NOT NULL,
	created_at    INTEGER NOT NULL,
	UNIQUE (target, rel_path)
);

CREATE INDEX IF NOT EXISTS idx_retries_next_retry_at ON retries (next_retry_at);

CREATE TABLE IF NOT EXISTS activities (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	target     TEXT    NOT NULL,
	rel_path   TEXT    NOT NULL,
	op         TEXT    NOT NULL,
	status     TEXT    NOT NULL,
	size       INTEGER NOT NULL,
	error      TEXT    NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_activities_created_at ON activities (created_at DESC, id DESC);
`
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	return nil
}

// Close closes the underlying database connection.
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

// GetFile returns the FileRecord for (target, relPath), or (nil, nil) if not found.
func (s *SQLiteStore) GetFile(ctx context.Context, target, relPath string) (*FileRecord, error) {
	const q = `
SELECT target, rel_path, size, mtime_ns, sha256, remote_key, encrypted, synced_at
FROM files
WHERE target = ? AND rel_path = ?`

	var rec FileRecord
	var encrypted int
	var syncedNS int64
	err := s.db.QueryRowContext(ctx, q, target, relPath).Scan(
		&rec.Target, &rec.RelPath, &rec.Size, &rec.MtimeNS,
		&rec.SHA256, &rec.RemoteKey, &encrypted, &syncedNS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get file: %w", err)
	}
	rec.Encrypted = encrypted != 0
	rec.SyncedAt = time.Unix(0, syncedNS).UTC()
	return &rec, nil
}

// UpsertFile inserts or updates a file record keyed by (target, rel_path).
func (s *SQLiteStore) UpsertFile(ctx context.Context, rec FileRecord) error {
	syncedAt := rec.SyncedAt
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	}
	encrypted := 0
	if rec.Encrypted {
		encrypted = 1
	}

	const q = `
INSERT INTO files (target, rel_path, size, mtime_ns, sha256, remote_key, encrypted, synced_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (target, rel_path) DO UPDATE SET
	size       = excluded.size,
	mtime_ns   = excluded.mtime_ns,
	sha256     = excluded.sha256,
	remote_key = excluded.remote_key,
	encrypted  = excluded.encrypted,
	synced_at  = excluded.synced_at`

	if _, err := s.db.ExecContext(ctx, q,
		rec.Target, rec.RelPath, rec.Size, rec.MtimeNS,
		rec.SHA256, rec.RemoteKey, encrypted, syncedAt.UTC().UnixNano(),
	); err != nil {
		return fmt.Errorf("upsert file: %w", err)
	}
	return nil
}

// DeleteFile removes the file record for (target, relPath).
func (s *SQLiteStore) DeleteFile(ctx context.Context, target, relPath string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM files WHERE target = ? AND rel_path = ?`, target, relPath); err != nil {
		return fmt.Errorf("delete file: %w", err)
	}
	return nil
}

// ListFilesByTarget returns all file records for target ordered by rel_path ascending.
func (s *SQLiteStore) ListFilesByTarget(ctx context.Context, target string) ([]FileRecord, error) {
	const q = `
SELECT target, rel_path, size, mtime_ns, sha256, remote_key, encrypted, synced_at
FROM files
WHERE target = ?
ORDER BY rel_path ASC`

	rows, err := s.db.QueryContext(ctx, q, target)
	if err != nil {
		return nil, fmt.Errorf("list files by target: %w", err)
	}
	defer rows.Close()

	var out []FileRecord
	for rows.Next() {
		var rec FileRecord
		var encrypted int
		var syncedNS int64
		if err := rows.Scan(
			&rec.Target, &rec.RelPath, &rec.Size, &rec.MtimeNS,
			&rec.SHA256, &rec.RemoteKey, &encrypted, &syncedNS,
		); err != nil {
			return nil, fmt.Errorf("scan file: %w", err)
		}
		rec.Encrypted = encrypted != 0
		rec.SyncedAt = time.Unix(0, syncedNS).UTC()
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate files: %w", err)
	}
	return out, nil
}

// GetTargetStats returns aggregated file count, total bytes, and latest sync timestamp for target.
func (s *SQLiteStore) GetTargetStats(ctx context.Context, target string) (TargetStats, error) {
	const q = `
SELECT COUNT(*), COALESCE(SUM(size), 0), MAX(synced_at)
FROM files
WHERE target = ?`

	stats := TargetStats{Target: target}
	var maxSynced sql.NullInt64
	if err := s.db.QueryRowContext(ctx, q, target).Scan(&stats.FileCount, &stats.TotalBytes, &maxSynced); err != nil {
		return TargetStats{}, fmt.Errorf("get target stats: %w", err)
	}
	if maxSynced.Valid {
		t := time.Unix(0, maxSynced.Int64).UTC()
		stats.LastSyncAt = &t
	}
	return stats, nil
}

// EnqueueRetry inserts or updates a retry entry for (target, relPath), incrementing attempts
// and scheduling next_retry_at to now + backoff.
func (s *SQLiteStore) EnqueueRetry(ctx context.Context, target, relPath, op, lastErr string, backoff time.Duration) error {
	now := time.Now().UTC()
	nextRetry := now.Add(backoff)

	const q = `
INSERT INTO retries (target, rel_path, op, attempts, next_retry_at, last_error, created_at)
VALUES (?, ?, ?, 1, ?, ?, ?)
ON CONFLICT (target, rel_path) DO UPDATE SET
	op            = excluded.op,
	attempts      = retries.attempts + 1,
	next_retry_at = excluded.next_retry_at,
	last_error    = excluded.last_error`

	if _, err := s.db.ExecContext(ctx, q,
		target, relPath, op, nextRetry.UnixNano(), lastErr, now.UnixNano(),
	); err != nil {
		return fmt.Errorf("enqueue retry: %w", err)
	}
	return nil
}

// DueRetries returns retries whose next_retry_at <= now, ordered by next_retry_at ascending.
func (s *SQLiteStore) DueRetries(ctx context.Context, now time.Time, limit int) ([]RetryRecord, error) {
	const q = `
SELECT id, target, rel_path, op, attempts, next_retry_at, last_error, created_at
FROM retries
WHERE next_retry_at <= ?
ORDER BY next_retry_at ASC, id ASC
LIMIT ?`

	if limit <= 0 {
		limit = -1
	}
	return s.queryRetries(ctx, q, now.UTC().UnixNano(), limit)
}

// DeleteRetry removes the retry entry for (target, relPath).
func (s *SQLiteStore) DeleteRetry(ctx context.Context, target, relPath string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM retries WHERE target = ? AND rel_path = ?`, target, relPath); err != nil {
		return fmt.Errorf("delete retry: %w", err)
	}
	return nil
}

// ListRetries returns all queued retry entries ordered by next_retry_at ascending.
func (s *SQLiteStore) ListRetries(ctx context.Context) ([]RetryRecord, error) {
	const q = `
SELECT id, target, rel_path, op, attempts, next_retry_at, last_error, created_at
FROM retries
ORDER BY next_retry_at ASC, id ASC`

	return s.queryRetries(ctx, q)
}

func (s *SQLiteStore) queryRetries(ctx context.Context, query string, args ...any) ([]RetryRecord, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query retries: %w", err)
	}
	defer rows.Close()

	var out []RetryRecord
	for rows.Next() {
		var r RetryRecord
		var nextNS, createdNS int64
		if err := rows.Scan(
			&r.ID, &r.Target, &r.RelPath, &r.Op,
			&r.Attempts, &nextNS, &r.LastError, &createdNS,
		); err != nil {
			return nil, fmt.Errorf("scan retry: %w", err)
		}
		r.NextRetryAt = time.Unix(0, nextNS).UTC()
		r.CreatedAt = time.Unix(0, createdNS).UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate retries: %w", err)
	}
	return out, nil
}

// FlushRetries sets next_retry_at to now for all queued retries so they run immediately.
func (s *SQLiteStore) FlushRetries(ctx context.Context) error {
	nowNS := time.Now().UTC().UnixNano()
	if _, err := s.db.ExecContext(ctx, `UPDATE retries SET next_retry_at = ?`, nowNS); err != nil {
		return fmt.Errorf("flush retries: %w", err)
	}
	return nil
}

// RecordActivity inserts an activity record and prunes older rows to retain at most 200 entries.
func (s *SQLiteStore) RecordActivity(ctx context.Context, rec ActivityRecord) error {
	createdAt := rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin activity tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const insertQ = `
INSERT INTO activities (target, rel_path, op, status, size, error, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, insertQ,
		rec.Target, rec.RelPath, rec.Op, rec.Status, rec.Size, rec.Error, createdAt.UTC().UnixNano(),
	); err != nil {
		return fmt.Errorf("insert activity: %w", err)
	}

	const pruneQ = `
DELETE FROM activities
WHERE id NOT IN (
	SELECT id FROM activities ORDER BY created_at DESC, id DESC LIMIT ?
)`
	if _, err := tx.ExecContext(ctx, pruneQ, maxActivityRows); err != nil {
		return fmt.Errorf("prune activities: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit activity tx: %w", err)
	}
	return nil
}

// RecentActivity returns up to limit most recent activity records, newest first.
func (s *SQLiteStore) RecentActivity(ctx context.Context, limit int) ([]ActivityRecord, error) {
	if limit <= 0 {
		limit = -1
	}
	const q = `
SELECT id, target, rel_path, op, status, size, error, created_at
FROM activities
ORDER BY created_at DESC, id DESC
LIMIT ?`

	rows, err := s.db.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, fmt.Errorf("query activities: %w", err)
	}
	defer rows.Close()

	var out []ActivityRecord
	for rows.Next() {
		var a ActivityRecord
		var createdNS int64
		if err := rows.Scan(
			&a.ID, &a.Target, &a.RelPath, &a.Op,
			&a.Status, &a.Size, &a.Error, &createdNS,
		); err != nil {
			return nil, fmt.Errorf("scan activity: %w", err)
		}
		a.CreatedAt = time.Unix(0, createdNS).UTC()
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate activities: %w", err)
	}
	return out, nil
}
