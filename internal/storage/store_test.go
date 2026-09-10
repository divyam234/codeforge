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
	if !ok || version != "2" {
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

func TestOperationResultPersistsAndExpires(t *testing.T) {
	stateDir := t.TempDir()
	store, err := Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := store.TouchWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := OperationRecord{WorkspaceID: workspace.ID, Tool: "write", OperationID: "op-1", InputHash: "hash", OutputJSON: `{"ok":true}`}
	if err := store.SaveOperationResult(context.Background(), record, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	loaded, ok, err := reopened.OperationResult(context.Background(), workspace.ID, "write", "op-1", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || loaded.InputHash != "hash" || loaded.OutputJSON != `{"ok":true}` {
		t.Fatalf("unexpected operation replay record: %#v ok=%v", loaded, ok)
	}

	expired := record
	expired.OperationID = "old"
	expired.CreatedAt = time.Now().Add(-2 * time.Hour)
	if err := reopened.SaveOperationResult(context.Background(), expired, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reopened.OperationResult(context.Background(), workspace.ID, "write", "old", time.Hour); err != nil || ok {
		t.Fatalf("expired replay record ok=%v err=%v", ok, err)
	}
}
