package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const schemaVersion = 1

type Store struct {
	path string
	db   *sql.DB
}

type WorkspaceRecord struct {
	ID            string
	CanonicalPath string
	DisplayPath   string
	LastUsedAt    time.Time
}

type TodoRecord struct {
	Data      string
	Status    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type WorkflowRecord struct {
	WorkspaceID string
	Mode        string
	Status      string
	PlanID      string
	Title       string
	Markdown    string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ApprovedAt  time.Time
	BuiltAt     time.Time
}

func Open(stateDir string) (*Store, error) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return nil, errors.New("state directory is required")
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, fmt.Errorf("resolve state directory: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("create state directory: %w", err)
	}
	path := filepath.Join(abs, "codeforge.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}
	db.SetMaxOpenConns(1)
	store := &Store{path: path, db: db}
	if err := store.init(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) Path() string { return s.path }

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) init(ctx context.Context) error {
	for _, stmt := range []string{
		"PRAGMA foreign_keys=ON",
		"PRAGMA busy_timeout=5000",
		"PRAGMA journal_mode=WAL",
		`CREATE TABLE IF NOT EXISTS meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS workspaces (
			id TEXT PRIMARY KEY,
			canonical_path TEXT NOT NULL UNIQUE,
			display_path TEXT NOT NULL,
			last_used_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			workspace_id TEXT NOT NULL,
			cwd TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY(workspace_id) REFERENCES workspaces(id)
		)`,
		`CREATE TABLE IF NOT EXISTS todos (
			workspace_id TEXT PRIMARY KEY,
			data TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'active',
			created_at INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY(workspace_id) REFERENCES workspaces(id)
		)`,
		`CREATE TABLE IF NOT EXISTS workflow (
			workspace_id TEXT PRIMARY KEY,
			mode TEXT NOT NULL DEFAULT 'build',
			status TEXT NOT NULL DEFAULT 'idle',
			plan_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			markdown TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0,
			approved_at INTEGER NOT NULL DEFAULT 0,
			built_at INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(workspace_id) REFERENCES workspaces(id)
		)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("initialize sqlite schema: %w", err)
		}
	}
	for _, stmt := range []string{
		"ALTER TABLE todos ADD COLUMN status TEXT NOT NULL DEFAULT 'active'",
		"ALTER TABLE todos ADD COLUMN created_at INTEGER NOT NULL DEFAULT 0",
	} {
		_, _ = s.db.ExecContext(ctx, stmt)
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE todos SET created_at = updated_at WHERE created_at = 0`)
	return s.SetMeta(ctx, "schema_version", fmt.Sprint(schemaVersion))
}

func (s *Store) SaveWorkflow(ctx context.Context, record WorkflowRecord) error {
	record.WorkspaceID = strings.TrimSpace(record.WorkspaceID)
	if record.WorkspaceID == "" {
		return errors.New("workspace id is required")
	}
	if strings.TrimSpace(record.Mode) == "" {
		record.Mode = "build"
	}
	if strings.TrimSpace(record.Status) == "" {
		record.Status = "idle"
	}
	now := time.Now().UTC().Unix()
	created := record.CreatedAt.Unix()
	if record.CreatedAt.IsZero() {
		created = now
	}
	approved := int64(0)
	if !record.ApprovedAt.IsZero() {
		approved = record.ApprovedAt.Unix()
	}
	built := int64(0)
	if !record.BuiltAt.IsZero() {
		built = record.BuiltAt.Unix()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO workflow (workspace_id, mode, status, plan_id, title, markdown, created_at, updated_at, approved_at, built_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(workspace_id) DO UPDATE SET mode = excluded.mode, status = excluded.status, plan_id = excluded.plan_id, title = excluded.title, markdown = excluded.markdown, updated_at = excluded.updated_at, approved_at = excluded.approved_at, built_at = excluded.built_at`,
		record.WorkspaceID, record.Mode, record.Status, record.PlanID, record.Title, record.Markdown, created, now, approved, built)
	return err
}

func (s *Store) Workflow(ctx context.Context, workspaceID string) (WorkflowRecord, bool, error) {
	var record WorkflowRecord
	var created, updated, approved, built int64
	err := s.db.QueryRowContext(ctx, `SELECT workspace_id, mode, status, plan_id, title, markdown, created_at, updated_at, approved_at, built_at FROM workflow WHERE workspace_id = ?`, workspaceID).
		Scan(&record.WorkspaceID, &record.Mode, &record.Status, &record.PlanID, &record.Title, &record.Markdown, &created, &updated, &approved, &built)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkflowRecord{}, false, nil
	}
	if err != nil {
		return WorkflowRecord{}, false, err
	}
	record.CreatedAt = unixTime(created)
	record.UpdatedAt = unixTime(updated)
	record.ApprovedAt = unixTime(approved)
	record.BuiltAt = unixTime(built)
	return record, true, nil
}

func unixTime(value int64) time.Time {
	if value == 0 {
		return time.Time{}
	}
	return time.Unix(value, 0).UTC()
}

func (s *Store) SaveTodoJSON(ctx context.Context, workspaceID, data, status string) error {
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return errors.New("workspace id is required")
	}
	status = strings.TrimSpace(status)
	if status == "" {
		status = "active"
	}
	if strings.TrimSpace(data) == "" {
		data = "[]"
	}
	now := time.Now().UTC().Unix()
	_, err := s.db.ExecContext(ctx, `INSERT INTO todos (workspace_id, data, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(workspace_id) DO UPDATE SET data = excluded.data, status = excluded.status, updated_at = excluded.updated_at`,
		workspaceID, data, status, now, now)
	return err
}

func (s *Store) TodoJSON(ctx context.Context, workspaceID string) (TodoRecord, bool, error) {
	var record TodoRecord
	var created, updated int64
	err := s.db.QueryRowContext(ctx, `SELECT data, status, created_at, updated_at FROM todos WHERE workspace_id = ?`, workspaceID).Scan(&record.Data, &record.Status, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return TodoRecord{}, false, nil
	}
	if err != nil {
		return TodoRecord{}, false, err
	}
	record.CreatedAt = time.Unix(created, 0).UTC()
	record.UpdatedAt = time.Unix(updated, 0).UTC()
	return record, true, nil
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("meta key is required")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (s *Store) GetMeta(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *Store) TouchWorkspace(ctx context.Context, displayPath string) (WorkspaceRecord, error) {
	if strings.TrimSpace(displayPath) == "" {
		return WorkspaceRecord{}, errors.New("workspace path is required")
	}
	abs, err := filepath.Abs(displayPath)
	if err != nil {
		return WorkspaceRecord{}, fmt.Errorf("resolve workspace path: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return WorkspaceRecord{}, fmt.Errorf("resolve workspace symlinks: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return WorkspaceRecord{}, err
	}
	if !info.IsDir() {
		return WorkspaceRecord{}, errors.New("workspace path is not a directory")
	}
	now := time.Now().UTC().Truncate(time.Second)
	record := WorkspaceRecord{ID: workspaceID(canonical), CanonicalPath: canonical, DisplayPath: abs, LastUsedAt: now}
	_, err = s.db.ExecContext(ctx, `INSERT INTO workspaces (id, canonical_path, display_path, last_used_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(canonical_path) DO UPDATE SET display_path = excluded.display_path, last_used_at = excluded.last_used_at`,
		record.ID, record.CanonicalPath, record.DisplayPath, record.LastUsedAt.Unix())
	if err != nil {
		return WorkspaceRecord{}, err
	}
	return record, nil
}

func (s *Store) Workspace(ctx context.Context, canonicalPath string) (WorkspaceRecord, bool, error) {
	var record WorkspaceRecord
	var unix int64
	err := s.db.QueryRowContext(ctx, `SELECT id, canonical_path, display_path, last_used_at FROM workspaces WHERE canonical_path = ?`, canonicalPath).
		Scan(&record.ID, &record.CanonicalPath, &record.DisplayPath, &unix)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceRecord{}, false, nil
	}
	if err != nil {
		return WorkspaceRecord{}, false, err
	}
	record.LastUsedAt = time.Unix(unix, 0).UTC()
	return record, true, nil
}

func workspaceID(canonicalPath string) string {
	sum := sha256.Sum256([]byte(canonicalPath))
	return hex.EncodeToString(sum[:8])
}
