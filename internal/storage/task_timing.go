package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const taskTimingSchema = `CREATE TABLE IF NOT EXISTS dashboard_task_clock (
	workspace_id TEXT NOT NULL, phase TEXT NOT NULL, task TEXT NOT NULL,
	started_ms INTEGER NOT NULL, completed_ms INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY(workspace_id,phase,task),
	FOREIGN KEY(workspace_id) REFERENCES workspaces(id) ON DELETE CASCADE)`

type taskKey struct{ Phase, Text string }

func taskStatuses(data string) map[taskKey]string {
	var phases []struct {
		Phase string `json:"phase"`
		Items []struct {
			Text   string `json:"text"`
			Status string `json:"status"`
		} `json:"items"`
	}
	out := map[taskKey]string{}
	if json.Unmarshal([]byte(data), &phases) != nil {
		return out
	}
	for _, p := range phases {
		for _, t := range p.Items {
			out[taskKey{p.Phase, t.Text}] = t.Status
		}
	}
	return out
}

// Record only observed transitions; tasks that were already running before
// instrumentation do not receive an invented start time.
func updateTaskClock(ctx context.Context, tx *sql.Tx, workspace, oldData, newData, status string, now time.Time) error {
	before, after := taskStatuses(oldData), taskStatuses(newData)
	if status == "archived" {
		_, err := tx.ExecContext(ctx, "DELETE FROM dashboard_task_clock WHERE workspace_id=?", workspace)
		return err
	}
	for key, old := range before {
		next, exists := after[key]
		if !exists || (old != next && next != "in_progress" && next != "completed") {
			if _, err := tx.ExecContext(ctx, "DELETE FROM dashboard_task_clock WHERE workspace_id=? AND phase=? AND task=?", workspace, key.Phase, key.Text); err != nil {
				return err
			}
		}
	}
	for key, next := range after {
		old := before[key]
		if old == next {
			continue
		}
		switch {
		case next == "in_progress":
			if _, err := tx.ExecContext(ctx, `INSERT INTO dashboard_task_clock(workspace_id,phase,task,started_ms,completed_ms) VALUES(?,?,?,?,0) ON CONFLICT(workspace_id,phase,task) DO UPDATE SET started_ms=excluded.started_ms,completed_ms=0`, workspace, key.Phase, key.Text, now.UnixMilli()); err != nil {
				return err
			}
		case next == "completed" && old == "in_progress":
			if _, err := tx.ExecContext(ctx, `UPDATE dashboard_task_clock SET completed_ms=? WHERE workspace_id=? AND phase=? AND task=? AND completed_ms=0`, now.UnixMilli(), workspace, key.Phase, key.Text); err != nil {
				return err
			}
		}
	}
	return nil
}

type TaskEstimate struct {
	WorkspaceID string `json:"workspace_id"`
	AverageMS   int64  `json:"average_ms"`
	Samples     int    `json:"samples"`
}

func (s *Store) TaskEstimates(ctx context.Context) ([]TaskEstimate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT workspace_id,CAST(avg(completed_ms-started_ms) AS INTEGER),count(*) FROM dashboard_task_clock WHERE completed_ms>started_ms GROUP BY workspace_id HAVING count(*)>=3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskEstimate{}
	for rows.Next() {
		var e TaskEstimate
		if err := rows.Scan(&e.WorkspaceID, &e.AverageMS, &e.Samples); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
