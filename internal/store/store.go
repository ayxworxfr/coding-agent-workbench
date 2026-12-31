package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

type Session struct {
	ID              int64      `json:"id"`
	Platform        string     `json:"platform"`
	UserID          string     `json:"user_id"`
	ChatID          string     `json:"chat_id"`
	ThreadID        string     `json:"thread_id"`
	KernelSessionID string     `json:"kernel_session_id"`
	Backend         string     `json:"backend"`
	Workdir         string     `json:"workdir"`
	Title           string     `json:"title"`
	ArchivedAt      *time.Time `json:"archived_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type Run struct {
	ID        string     `json:"id"`
	SessionID int64      `json:"session_id"`
	Status    string     `json:"status"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

type Approval struct {
	ID           string     `json:"id"`
	RunID        string     `json:"run_id"`
	PermissionID string     `json:"permission_id"`
	Tool         string     `json:"tool"`
	ArgsDigest   string     `json:"args_digest"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
	ResolvedAt   *time.Time `json:"resolved_at,omitempty"`
}

type ScheduledTaskState struct {
	TaskID     string    `json:"task_id"`
	LastRunAt  time.Time `json:"last_run_at"`
	LastStatus string    `json:"last_status"`
}

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if path == "" {
		path = "./data/workbench.db"
	}
	dsn := path
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
		dsn = "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite serializes writers; one connection avoids SQLITE_BUSY storms and
	// keeps in-memory test databases consistent.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) GetOrCreateSession(ctx context.Context, platform, userID, chatID, threadID, workdir string) (Session, error) {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (platform, user_id, chat_id, thread_id, workdir, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (platform, user_id, chat_id, thread_id)
		DO UPDATE SET
			updated_at = excluded.updated_at,
			workdir = CASE WHEN sessions.workdir = '' THEN excluded.workdir ELSE sessions.workdir END`,
		platform, userID, chatID, threadID, workdir, now, now)
	if err != nil {
		return Session{}, fmt.Errorf("upsert session: %w", err)
	}
	return s.getSession(ctx, platform, userID, chatID, threadID)
}

func (s *Store) GetSessionByKernelID(ctx context.Context, kernelID string) (Session, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.platform, s.user_id, s.chat_id, s.thread_id, s.kernel_session_id, s.backend, s.workdir, COALESCE(m.title, ''), m.archived_at, s.created_at, s.updated_at
		FROM sessions s LEFT JOIN task_metadata m ON m.session_id = s.id WHERE s.kernel_session_id = ? LIMIT 1`, kernelID)
	return scanSession(row)
}

func (s *Store) GetSessionByID(ctx context.Context, id int64) (Session, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.platform, s.user_id, s.chat_id, s.thread_id, s.kernel_session_id, s.backend, s.workdir, COALESCE(m.title, ''), m.archived_at, s.created_at, s.updated_at
		FROM sessions s LEFT JOIN task_metadata m ON m.session_id = s.id WHERE s.id = ?`, id)
	return scanSession(row)
}

func (s *Store) getSession(ctx context.Context, platform, userID, chatID, threadID string) (Session, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.platform, s.user_id, s.chat_id, s.thread_id, s.kernel_session_id, s.backend, s.workdir, COALESCE(m.title, ''), m.archived_at, s.created_at, s.updated_at
		FROM sessions s LEFT JOIN task_metadata m ON m.session_id = s.id
		WHERE s.platform = ? AND s.user_id = ? AND s.chat_id = ? AND s.thread_id = ?`,
		platform, userID, chatID, threadID)
	return scanSession(row)
}

type scanner interface {
	Scan(dest ...any) error
}

func scanSession(row scanner) (Session, error) {
	var out Session
	var created, updated int64
	var archived sql.NullInt64
	err := row.Scan(&out.ID, &out.Platform, &out.UserID, &out.ChatID, &out.ThreadID,
		&out.KernelSessionID, &out.Backend, &out.Workdir, &out.Title, &archived, &created, &updated)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Session{}, err
		}
		return Session{}, fmt.Errorf("scan session: %w", err)
	}
	out.CreatedAt = time.Unix(created, 0)
	out.UpdatedAt = time.Unix(updated, 0)
	if archived.Valid {
		t := time.Unix(archived.Int64, 0)
		out.ArchivedAt = &t
	}
	return out, nil
}

func (s *Store) SetSessionTitle(ctx context.Context, id int64, title string) error {
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set session title: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_metadata (session_id, title) VALUES (?, ?)
		ON CONFLICT (session_id) DO UPDATE SET title = excluded.title`,
		id, title); err != nil {
		return fmt.Errorf("set session title: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, now, id); err != nil {
		return fmt.Errorf("touch session title: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit set session title: %w", err)
	}
	return nil
}

func (s *Store) ArchiveSession(ctx context.Context, id int64, at time.Time) error {
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin archive session: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_metadata (session_id, archived_at) VALUES (?, ?)
		ON CONFLICT (session_id) DO UPDATE SET archived_at = excluded.archived_at`,
		id, at.Unix()); err != nil {
		return fmt.Errorf("archive session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, now, id); err != nil {
		return fmt.Errorf("touch archived session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit archive session: %w", err)
	}
	return nil
}

func (s *Store) SetKernelSession(ctx context.Context, id int64, kernelID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET kernel_session_id = ?, updated_at = ? WHERE id = ?`,
		kernelID, time.Now().Unix(), id)
	return err
}

func (s *Store) SetSessionBackend(ctx context.Context, id int64, backend string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET backend = ?, updated_at = ? WHERE id = ?`,
		backend, time.Now().Unix(), id)
	return err
}

func (s *Store) SetWorkdir(ctx context.Context, id int64, workdir string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET workdir = ?, kernel_session_id = '', updated_at = ? WHERE id = ?`,
		workdir, time.Now().Unix(), id)
	return err
}

func (s *Store) CreateRun(ctx context.Context, run Run) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO runs (id, session_id, status, started_at) VALUES (?, ?, ?, ?)`,
		run.ID, run.SessionID, run.Status, run.StartedAt.Unix())
	if err != nil {
		return fmt.Errorf("create run: %w", err)
	}
	return nil
}

func (s *Store) FinishRun(ctx context.Context, id, status string) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx,
		`UPDATE runs SET status = ?, ended_at = ? WHERE id = ?`, status, now, id)
	if err != nil {
		return fmt.Errorf("finish run: %w", err)
	}
	return nil
}

// ResetRunningRuns marks runs left over from a previous process as aborted.
// It also returns the kernel sessions those runs belonged to so the service
// can interrupt them: an in-flight form or permission lives only in the dead
// process, and leaving the kernel blocked would make the next prompt look
// stuck at "processing". Only sessions belonging to backend are returned; a
// backend switch leaves the other kernel's sessions alone.
func (s *Store) ResetRunningRuns(ctx context.Context, backend string) (int64, []string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT sessions.kernel_session_id
		FROM runs JOIN sessions ON sessions.id = runs.session_id
		WHERE runs.status IN ('pending', 'running') AND sessions.kernel_session_id <> '' AND sessions.backend = ?`, backend)
	if err != nil {
		return 0, nil, fmt.Errorf("list stale kernel sessions: %w", err)
	}
	var kernelIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, nil, fmt.Errorf("scan stale kernel session: %w", err)
		}
		kernelIDs = append(kernelIDs, id)
	}
	if err := rows.Close(); err != nil {
		return 0, nil, fmt.Errorf("close stale kernel rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("iterate stale kernel sessions: %w", err)
	}

	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("begin reset running runs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE runs SET status = 'aborted', ended_at = ? WHERE status IN ('pending', 'running')`, now)
	if err != nil {
		return 0, nil, fmt.Errorf("reset running runs: %w", err)
	}
	n, _ := res.RowsAffected()
	// Approvals live only in the dead process's memory; a pending row left
	// from before restart can never be resolved by the user or kernel.
	if _, err := tx.ExecContext(ctx,
		`UPDATE approvals SET status = 'expired', resolved_at = ? WHERE status = 'pending'`, now); err != nil {
		return 0, nil, fmt.Errorf("expire pending approvals: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, fmt.Errorf("commit reset running runs: %w", err)
	}
	return n, kernelIDs, nil
}

func (s *Store) CreateApproval(ctx context.Context, a Approval) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO approvals (id, run_id, permission_id, tool, args_digest, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.RunID, a.PermissionID, a.Tool, a.ArgsDigest, a.Status, a.CreatedAt.Unix())
	if err != nil {
		return fmt.Errorf("create approval: %w", err)
	}
	return nil
}

func (s *Store) ResolveApproval(ctx context.Context, id, status string) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx,
		`UPDATE approvals SET status = ?, resolved_at = ? WHERE id = ?`, status, now, id)
	if err != nil {
		return fmt.Errorf("resolve approval: %w", err)
	}
	return nil
}

func (s *Store) GetApproval(ctx context.Context, id string) (Approval, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, run_id, permission_id, tool, args_digest, status, created_at, resolved_at
		FROM approvals WHERE id = ?`, id)
	var out Approval
	var created int64
	var resolved sql.NullInt64
	if err := row.Scan(&out.ID, &out.RunID, &out.PermissionID, &out.Tool, &out.ArgsDigest, &out.Status, &created, &resolved); err != nil {
		return Approval{}, err
	}
	out.CreatedAt = time.Unix(created, 0)
	if resolved.Valid {
		t := time.Unix(resolved.Int64, 0)
		out.ResolvedAt = &t
	}
	return out, nil
}

// MarkEventProcessed returns true when the event is new. Channel retries are
// common (Feishu long-connection redelivery, Telegram polling), so dedupe is
// durable rather than in-memory.
func (s *Store) MarkEventProcessed(ctx context.Context, platform, eventID string) (bool, error) {
	if eventID == "" {
		return true, nil
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO processed_events (platform, event_id, created_at) VALUES (?, ?, ?)`,
		platform, eventID, time.Now().Unix())
	if err != nil {
		return false, fmt.Errorf("mark event processed: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ListSessions(ctx context.Context, limit int) ([]Session, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.platform, s.user_id, s.chat_id, s.thread_id, s.kernel_session_id, s.backend, s.workdir, COALESCE(m.title, ''), m.archived_at, s.created_at, s.updated_at
		FROM sessions s LEFT JOIN task_metadata m ON m.session_id = s.id ORDER BY s.updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ListTaskSessions returns sessions ordered by recent activity. A zero since
// disables the updated_at cutoff; archived sessions are excluded unless
// includeArchived is true. The limit is bounded to keep list responses small.
func (s *Store) ListTaskSessions(ctx context.Context, since time.Time, includeArchived bool, limit int) ([]Session, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT s.id, s.platform, s.user_id, s.chat_id, s.thread_id, s.kernel_session_id, s.backend, s.workdir, COALESCE(m.title, ''), m.archived_at, s.created_at, s.updated_at
		FROM sessions s LEFT JOIN task_metadata m ON m.session_id = s.id WHERE 1=1`
	args := []any{}
	if !since.IsZero() {
		query += ` AND s.updated_at >= ?`
		args = append(args, since.Unix())
	}
	if !includeArchived {
		query += ` AND m.archived_at IS NULL`
	}
	query += ` ORDER BY s.updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list task sessions: %w", err)
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		row, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *Store) LatestRun(ctx context.Context, sessionID int64) (Run, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, status, started_at, ended_at
		FROM runs WHERE session_id = ? ORDER BY started_at DESC, rowid DESC LIMIT 1`, sessionID)
	var out Run
	var started int64
	var ended sql.NullInt64
	err := row.Scan(&out.ID, &out.SessionID, &out.Status, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("latest run: %w", err)
	}
	out.StartedAt = time.Unix(started, 0)
	if ended.Valid {
		t := time.Unix(ended.Int64, 0)
		out.EndedAt = &t
	}
	return out, true, nil
}

func (s *Store) GetScheduledTaskState(ctx context.Context, taskID string) (ScheduledTaskState, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT task_id, last_run_at, last_status
		FROM scheduled_task_state WHERE task_id = ?`, taskID)
	var out ScheduledTaskState
	var lastRun int64
	err := row.Scan(&out.TaskID, &lastRun, &out.LastStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduledTaskState{}, false, nil
	}
	if err != nil {
		return ScheduledTaskState{}, false, fmt.Errorf("get scheduled task state: %w", err)
	}
	if lastRun > 0 {
		out.LastRunAt = time.Unix(lastRun, 0)
	}
	return out, true, nil
}

func (s *Store) SaveScheduledTaskState(ctx context.Context, state ScheduledTaskState) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO scheduled_task_state (task_id, last_run_at, last_status, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (task_id) DO UPDATE SET
			last_run_at = excluded.last_run_at,
			last_status = excluded.last_status,
			updated_at = excluded.updated_at`,
		state.TaskID, state.LastRunAt.Unix(), state.LastStatus, now)
	if err != nil {
		return fmt.Errorf("save scheduled task state: %w", err)
	}
	return nil
}

// Prune deletes old run history, approvals, and processed-event dedupe rows.
// Approvals have no foreign key to runs, so they are removed by their own
// timestamp or by belonging to an old run. The WAL is checkpointed afterwards
// so the database file can actually shrink instead of keeping every page ever
// written.
func (s *Store) Prune(ctx context.Context, before time.Time) error {
	cutoff := before.Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin prune: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM approvals WHERE created_at < ? OR run_id IN (SELECT id FROM runs WHERE started_at < ?)`,
		cutoff, cutoff); err != nil {
		return fmt.Errorf("prune approvals: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM runs WHERE started_at < ?`, cutoff); err != nil {
		return fmt.Errorf("prune runs: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM processed_events WHERE created_at < ?`, cutoff); err != nil {
		return fmt.Errorf("prune processed events: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit prune: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return fmt.Errorf("checkpoint after prune: %w", err)
	}
	return nil
}
