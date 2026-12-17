package storage

import (
	"context"
	"encoding/json"
	"github.com/divyam234/codeforge/internal/process"
)

type Activity struct {
	ID           int64  `json:"id"`
	Session      string `json:"session"`
	Client       string `json:"client"`
	Tool         string `json:"tool"`
	CWD          string `json:"cwd"`
	Action       string `json:"action,omitempty"`
	ArgumentKeys string `json:"argument_keys"`
	Status       string `json:"status"`
	StartedAt    int64  `json:"started_at"`
	DurationMS   int64  `json:"duration_ms"`
	InputBytes   int    `json:"input_bytes"`
	OutputBytes  int    `json:"output_bytes"`
	JobID        string `json:"job_id,omitempty"`
}

func (s *Store) InitActivity(ctx context.Context) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS dashboard_activity (
		id INTEGER PRIMARY KEY AUTOINCREMENT, session TEXT NOT NULL, client TEXT NOT NULL,
		tool TEXT NOT NULL, cwd TEXT NOT NULL, action TEXT NOT NULL, argument_keys TEXT NOT NULL,
		status TEXT NOT NULL, started_at INTEGER NOT NULL, duration_ms INTEGER NOT NULL,
		input_bytes INTEGER NOT NULL, output_bytes INTEGER NOT NULL, job_id TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS dashboard_activity_session ON dashboard_activity(session,id)`,
		payloadSchema,
		`CREATE TABLE IF NOT EXISTS dashboard_jobs (id TEXT PRIMARY KEY, name TEXT NOT NULL, cwd TEXT NOT NULL, status TEXT NOT NULL, duration_ms INTEGER NOT NULL, finished_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS dashboard_jobs_lookup ON dashboard_jobs(cwd,name,status)`,
		`UPDATE dashboard_activity SET status='interrupted' WHERE status='running'`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) BeginActivity(ctx context.Context, a Activity) (int64, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO dashboard_activity(session,client,tool,cwd,action,argument_keys,status,started_at,duration_ms,input_bytes,output_bytes,job_id) VALUES(?,?,?,?,?,?,'running',?,0,?,0,'')`, a.Session, a.Client, a.Tool, a.CWD, a.Action, a.ArgumentKeys, a.StartedAt, a.InputBytes)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}
func (s *Store) FinishActivity(ctx context.Context, id int64, status string, duration int64, outputBytes int, jobID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE dashboard_activity SET status=?,duration_ms=?,output_bytes=?,job_id=? WHERE id=?`, status, duration, outputBytes, jobID, id)
	if err == nil && id%128 == 0 {
		_, err = s.db.ExecContext(ctx, `DELETE FROM dashboard_activity WHERE id < (SELECT max(id)-20000 FROM dashboard_activity) AND status!='running'`)
	}
	return err
}
func (s *Store) Activities(ctx context.Context, session string, before int64, limit int) ([]Activity, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,session,client,tool,cwd,action,argument_keys,status,started_at,duration_ms,input_bytes,output_bytes,job_id FROM dashboard_activity WHERE (?='' OR session=?) AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?`, session, session, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Session, &a.Client, &a.Tool, &a.CWD, &a.Action, &a.ArgumentKeys, &a.Status, &a.StartedAt, &a.DurationMS, &a.InputBytes, &a.OutputBytes, &a.JobID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type Conversation struct {
	ID        string `json:"id"`
	Client    string `json:"client"`
	CWD       string `json:"cwd"`
	FirstSeen int64  `json:"first_seen"`
	LastSeen  int64  `json:"last_seen"`
	Calls     int    `json:"calls"`
	Active    int    `json:"active"`
}
type ActivityStats struct {
	Calls  int `json:"calls"`
	Active int `json:"active"`
	Errors int `json:"errors"`
}

func (s *Store) ActivityOverview(ctx context.Context) ([]Conversation, ActivityStats, error) {
	var stats ActivityStats
	if err := s.db.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(status='running'),0),coalesce(sum(status='error'),0) FROM dashboard_activity`).Scan(&stats.Calls, &stats.Active, &stats.Errors); err != nil {
		return nil, stats, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.session,a.client,a.cwd,g.first_seen,g.last_seen,g.calls,g.active FROM (SELECT session,min(started_at) first_seen,max(started_at) last_seen,count(*) calls,sum(status='running') active,max(id) last_id FROM dashboard_activity GROUP BY session) g JOIN dashboard_activity a ON a.id=g.last_id ORDER BY g.last_seen DESC LIMIT 200`)
	if err != nil {
		return nil, stats, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		if err := rows.Scan(&c.ID, &c.Client, &c.CWD, &c.FirstSeen, &c.LastSeen, &c.Calls, &c.Active); err != nil {
			return nil, stats, err
		}
		out = append(out, c)
	}
	return out, stats, rows.Err()
}

type WorkspaceOverview struct {
	ID         string          `json:"id"`
	Path       string          `json:"path"`
	LastUsedAt int64           `json:"last_used_at"`
	Mode       string          `json:"mode"`
	Status     string          `json:"status"`
	PlanID     string          `json:"plan_id"`
	Title      string          `json:"title"`
	Markdown   string          `json:"markdown"`
	Todos      json.RawMessage `json:"todos"`
}

func (s *Store) WorkspaceOverview(ctx context.Context) ([]WorkspaceOverview, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.id,w.canonical_path,w.last_used_at,coalesce(f.mode,'build'),coalesce(f.status,'idle'),coalesce(f.plan_id,''),coalesce(f.title,''),coalesce(f.markdown,''),coalesce(t.data,'[]') FROM workspaces w LEFT JOIN workflow f ON w.id=f.workspace_id LEFT JOIN todos t ON w.id=t.workspace_id ORDER BY w.last_used_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkspaceOverview{}
	for rows.Next() {
		var w WorkspaceOverview
		var raw string
		if err := rows.Scan(&w.ID, &w.Path, &w.LastUsedAt, &w.Mode, &w.Status, &w.PlanID, &w.Title, &w.Markdown, &raw); err != nil {
			return nil, err
		}
		if !json.Valid([]byte(raw)) {
			raw = "[]"
		}
		w.Todos = json.RawMessage(raw)
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) SaveJobCompletion(ctx context.Context, j process.JobCompletion) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO dashboard_jobs(id,name,cwd,status,duration_ms,finished_at) VALUES(?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name,cwd=excluded.cwd,status=excluded.status,duration_ms=excluded.duration_ms,finished_at=excluded.finished_at`, j.SessionID, j.Name, j.CWD, j.Status, j.DurationMS, j.FinishedAt)
	return err
}

type JobEstimate struct {
	CWD       string `json:"cwd"`
	Name      string `json:"name"`
	AverageMS int64  `json:"average_ms"`
	Samples   int    `json:"samples"`
}

func (s *Store) JobEstimates(ctx context.Context) ([]JobEstimate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT cwd,name,CAST(avg(duration_ms) AS INTEGER),count(*) FROM dashboard_jobs WHERE status='succeeded' AND name!='' AND duration_ms>0 GROUP BY cwd,name HAVING count(*)>=3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobEstimate{}
	for rows.Next() {
		var e JobEstimate
		if err := rows.Scan(&e.CWD, &e.Name, &e.AverageMS, &e.Samples); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
