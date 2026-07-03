package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenInitializesSQLiteStore(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := os.Stat(store.Path()); err != nil {
		t.Fatal(err)
	}
	version, ok, err := store.GetMeta(context.Background(), "schema_version")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || version != "1" {
		t.Fatalf("unexpected schema version: %q %v", version, ok)
	}
}

func TestTouchWorkspaceUpsertsCanonicalPath(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	first, err := store.TouchWorkspace(context.Background(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.TouchWorkspace(context.Background(), filepath.Clean(workspace))
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID || first.CanonicalPath != second.CanonicalPath {
		t.Fatalf("workspace was not stable: %#v %#v", first, second)
	}
	loaded, ok, err := store.Workspace(context.Background(), first.CanonicalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || loaded.ID != first.ID {
		t.Fatalf("workspace not loaded: %#v ok=%v", loaded, ok)
	}
}

func TestTouchWorkspaceRejectsFiles(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TouchWorkspace(context.Background(), file); err == nil {
		t.Fatal("expected file workspace error")
	}
}

func TestTodoJSONPersistsByWorkspace(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	record, err := store.TouchWorkspace(context.Background(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTodoJSON(context.Background(), record.ID, `[{"phase":"Build"}]`, "active"); err != nil {
		t.Fatal(err)
	}
	recorded, ok, err := store.TodoJSON(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || recorded.Data != `[{"phase":"Build"}]` || recorded.Status != "active" || recorded.UpdatedAt.IsZero() {
		t.Fatalf("unexpected todo record: %#v ok=%v", recorded, ok)
	}
}

func TestWorkflowPersistsByWorkspace(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	record, err := store.TouchWorkspace(context.Background(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	approved := time.Now().UTC().Truncate(time.Second)
	if err := store.SaveWorkflow(context.Background(), WorkflowRecord{WorkspaceID: record.ID, Mode: "plan", Status: "approved", PlanID: "plan-1", Title: "Ship", Markdown: "# Plan", ApprovedAt: approved}); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := store.Workflow(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || loaded.Mode != "plan" || loaded.Status != "approved" || loaded.PlanID != "plan-1" || loaded.Markdown != "# Plan" || loaded.ApprovedAt.IsZero() || loaded.UpdatedAt.IsZero() {
		t.Fatalf("unexpected workflow record: %#v ok=%v", loaded, ok)
	}
}
