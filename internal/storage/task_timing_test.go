package storage

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestTaskClockMeasuredTransitions(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.TouchWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	type item struct {
		Text   string `json:"text"`
		Status string `json:"status"`
	}
	data := func(statuses ...string) string {
		items := []item{}
		for i, status := range statuses {
			items = append(items, item{Text: string(rune('a' + i)), Status: status})
		}
		raw, _ := json.Marshal([]any{map[string]any{"phase": "build", "items": items}})
		return string(raw)
	}
	now := time.Unix(100, 0)
	transition := func(old, new, status string, at time.Time) {
		t.Helper()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := updateTaskClock(ctx, tx, w.ID, old, new, status, at); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	transition(data("pending", "pending", "pending", "in_progress"), data("in_progress", "in_progress", "in_progress", "in_progress"), "active", now)
	transition(data("in_progress", "in_progress", "in_progress", "in_progress"), data("completed", "completed", "completed", "completed"), "active", now.Add(2*time.Second))
	est, err := s.TaskEstimates(ctx)
	if err != nil || len(est) != 1 || est[0].Samples != 3 || est[0].AverageMS != 2000 {
		t.Fatalf("measured estimates: %+v, %v", est, err)
	}
	transition(data("completed", "completed", "completed", "completed"), data("completed", "completed", "completed", "completed"), "archived", now.Add(3*time.Second))
	est, err = s.TaskEstimates(ctx)
	if err != nil || len(est) != 0 {
		t.Fatalf("archive: %+v %v", est, err)
	}
}
