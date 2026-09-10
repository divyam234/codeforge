package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/divyam234/codeforge/internal/mcp"
	proc "github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/storage"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

func testShell() string {
	if shell, err := exec.LookPath("bash"); err == nil {
		return shell
	}
	if shell, err := exec.LookPath("sh"); err == nil {
		return shell
	}
	return "/bin/sh"
}

func testRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	root := t.TempDir()
	processes := proc.NewManager(root, "unrestricted", nil, testShell(), 3, 1<<20, 5*time.Second, "inherit", nil)
	return &Registry{
		Root: root, MaxFileBytes: 1 << 20, MaxSearchResults: 100, MaxTreeEntries: 100,
		AllowDelete: true, Processes: processes, ForegroundYield: 100 * time.Millisecond,
	}, root
}

func testPersistentRegistry(t *testing.T, root, stateDir string) *Registry {
	t.Helper()
	store, err := storage.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TouchWorkspace(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	processes := proc.NewManager(root, "unrestricted", nil, testShell(), 3, 1<<20, 5*time.Second, "inherit", nil)
	return &Registry{
		Root: root, MaxFileBytes: 1 << 20, MaxSearchResults: 100, MaxTreeEntries: 100,
		AllowDelete: true, Store: store, Processes: processes, ForegroundYield: 100 * time.Millisecond,
	}
}

func connectRegistry(t *testing.T, registry *Registry) *sdkmcp.ClientSession {
	t.Helper()
	server := mcp.NewServer("test", "1", "instructions", slog.New(slog.NewTextHandler(io.Discard, nil)))
	registry.Register(server)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	httpServer := httptest.NewServer(server.HTTPHandler())
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "tools-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		httpServer.Close()
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		httpServer.Close()
		cancel()
	})
	return session
}

func call(t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any) *sdkmcp.CallToolResult {
	t.Helper()
	result := callEnvelope(t, session, name, args)
	envelope, ok := result.StructuredContent.(map[string]any)
	if !ok || envelope["status"] != "ok" {
		t.Fatalf("tool %s returned invalid response envelope: %#v", name, result.StructuredContent)
	}
	result.StructuredContent = envelope["result"]
	return result
}

func callEnvelope(t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any) *sdkmcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	actualName, actualArgs, virtual := routeTestTool(t, name, args)
	result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: actualName, Arguments: actualArgs})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool %s failed: %#v", name, result.Content)
	}
	if virtual {
		unwrapVirtualTestResult(t, name, result)
	}
	return result
}

func callError(t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any) *sdkmcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	actualName, actualArgs, _ := routeTestTool(t, name, args)
	result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: actualName, Arguments: actualArgs})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("tool %s unexpectedly succeeded: %#v", name, result.StructuredContent)
	}
	return result
}

func routeTestTool(t *testing.T, name string, args map[string]any) (string, map[string]any, bool) {
	t.Helper()
	for _, candidate := range []string{"doctor", "ast_grep", "ast_preview", "plan_draft", "plan_status", "todo_view", "lsp_inspect"} {
		if name == candidate {
			return "read", map[string]any{"path": "cf://" + name, "arguments": args}, true
		}
	}
	for _, candidate := range []string{"ast_rewrite", "plan_control", "todo_update"} {
		if name == candidate {
			content, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			return "write", map[string]any{"path": "cf://" + name, "content": string(content)}, true
		}
	}
	return name, args, false
}

func unwrapVirtualTestResult(t *testing.T, name string, result *sdkmcp.CallToolResult) {
	t.Helper()
	envelope, ok := result.StructuredContent.(map[string]any)
	if !ok || envelope["status"] != "ok" {
		t.Fatalf("virtual tool %s returned invalid outer envelope: %#v", name, result.StructuredContent)
	}
	outer, ok := envelope["result"].(map[string]any)
	if !ok {
		t.Fatalf("virtual tool %s returned invalid read/write result: %#v", name, envelope["result"])
	}
	capability, ok := outer["capability_result"].(map[string]any)
	if !ok {
		t.Fatalf("virtual tool %s returned no capability result: %#v", name, outer)
	}
	envelope["result"] = capability["result"]
	result.StructuredContent = envelope
}

func TestRegisterExposesCompactHarnessTools(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
		if tool.InputSchema == nil || tool.OutputSchema == nil {
			t.Fatalf("tool %s lacks typed schemas", tool.Name)
		}
	}
	want := []string{"workspace", "instructions", "read", "publish_image", "write", "edit", "find", "search", "bash", "job_status", "job_control"}
	if len(listed.Tools) != len(want) {
		t.Fatalf("tool count = %d, want %d: %#v", len(listed.Tools), len(want), names)
	}
	for _, name := range want {
		if !names[name] {
			t.Fatalf("tool %s missing", name)
		}
	}
	for _, removed := range []string{"project_list", "project_create", "project_select", "plan_list", "file_read", "command_run", "process_start", "ast_edit", "plan", "todo", "lsp", "job", "doctor", "ast_grep", "ast_preview", "ast_rewrite", "plan_draft", "plan_status", "plan_control", "todo_view", "todo_update", "lsp_inspect"} {
		if names[removed] {
			t.Fatalf("virtualized/removed tool %s is still registered", removed)
		}
	}
}

func TestToolAnnotationsMatchHarnessCapabilities(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	type expectedAnnotations struct {
		readOnly    bool
		destructive bool
		idempotent  bool
		openWorld   bool
	}
	expected := map[string]expectedAnnotations{
		"workspace":     {readOnly: true, idempotent: true, openWorld: true},
		"instructions":  {readOnly: true, idempotent: true, openWorld: true},
		"read":          {readOnly: true, idempotent: true, openWorld: true},
		"publish_image": {readOnly: true, idempotent: true, openWorld: true},
		"find":          {readOnly: true, idempotent: true, openWorld: true},
		"search":        {readOnly: true, idempotent: true, openWorld: true},
		"job_status":    {readOnly: true, idempotent: true, openWorld: true},
		"write":         {openWorld: true},
		"edit":          {openWorld: true},
		"bash":          {openWorld: true},
		"job_control":   {openWorld: true},
	}
	for _, tool := range listed.Tools {
		want, ok := expected[tool.Name]
		if !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		if tool.Annotations == nil {
			t.Fatalf("tool %s has no annotations", tool.Name)
		}
		gotOpenWorld := tool.Annotations.OpenWorldHint != nil && *tool.Annotations.OpenWorldHint
		gotDestructive := tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint
		if tool.Annotations.ReadOnlyHint != want.readOnly || gotDestructive != want.destructive || tool.Annotations.IdempotentHint != want.idempotent || gotOpenWorld != want.openWorld {
			t.Fatalf("tool %s annotations = {readOnly:%v destructive:%v idempotent:%v openWorld:%v}, want %+v", tool.Name, tool.Annotations.ReadOnlyHint, gotDestructive, tool.Annotations.IdempotentHint, gotOpenWorld, want)
		}
	}
}

func TestToolDescriptionsGuideSelection(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if !strings.HasPrefix(tool.Description, "Use this") {
			t.Fatalf("tool %s description is not selection-oriented: %q", tool.Name, tool.Description)
		}
		if len(tool.Description) < 100 {
			t.Fatalf("tool %s description is too short to disambiguate: %q", tool.Name, tool.Description)
		}
		if tool.Name == "read" && (!strings.Contains(tool.Description, "500 lines or fewer") || !strings.Contains(tool.Description, "omit start_line and end_line") || !strings.Contains(tool.Description, "instead of rereading")) {
			t.Fatalf("read description does not guide efficient file inspection: %q", tool.Description)
		}
		if tool.Name == "read" {
			schema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"expected to exceed 500 lines", "omit both bounds", "entire file once"} {
				if !strings.Contains(string(schema), want) {
					t.Fatalf("read input schema missing %q: %s", want, schema)
				}
			}
		}
		if tool.Name == "edit" && (!strings.Contains(tool.Description, "batch known non-overlapping changes") || !strings.Contains(tool.Description, "over 100 lines") || !strings.Contains(tool.Description, "stale inputs are rejected")) {
			t.Fatalf("edit description does not guide safe file mutation: %q", tool.Description)
		}
		if tool.Name == "bash" && (!strings.Contains(tool.Description, "Do not use Python") || !strings.Contains(tool.Description, "ad hoc file edits")) {
			t.Fatalf("bash description does not direct file changes to native tools: %q", tool.Description)
		}
		if (tool.Name == "find" || tool.Name == "search") && (!strings.Contains(tool.Description, "ripgrep") || !strings.Contains(tool.Description, "instead of paging")) {
			t.Fatalf("%s description does not guide efficient search: %q", tool.Name, tool.Description)
		}
		if tool.Name == "edit" {
			schema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"Exact snapshot returned", "do not calculate or guess it", "applied atomically", "Empty replacement deletes", "allow_large_range", "more than 100 lines"} {
				if !strings.Contains(string(schema), want) {
					t.Fatalf("edit input schema missing %q: %s", want, schema)
				}
			}
		}
		if tool.Name == "search" {
			schema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"exclude_globs", "include_ignored", "whole word"} {
				if !strings.Contains(string(schema), want) {
					t.Fatalf("search input schema missing %q: %s", want, schema)
				}
			}
		}
	}
}

func TestReadReturnsMoreThanTwoThousandLinesInOneCall(t *testing.T) {
	registry, root := testRegistry(t)
	content := strings.Repeat("line\n", 2499) + "last"
	if err := os.WriteFile(filepath.Join(root, "large.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	session := connectRegistry(t, registry)
	result := call(t, session, "read", map[string]any{"path": "large.txt", "mode": "plain"}).StructuredContent.(map[string]any)
	file := result["file"].(map[string]any)
	if file["start_line"] != float64(1) || file["end_line"] != float64(2500) || file["total_lines"] != float64(2500) {
		t.Fatalf("unexpected whole-file range metadata: %#v", file)
	}
	if file["truncated"] != false {
		t.Fatalf("whole-file read was truncated: %#v", file)
	}
	readContent := file["content"].(string)
	if !strings.HasPrefix(readContent, "1\tline\n") || !strings.HasSuffix(readContent, "2500\tlast") {
		t.Fatalf("whole-file content is incomplete: first/last lines missing")
	}
}

func TestWriteOperationIDReplaysSuccessfulMutation(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	registry := testPersistentRegistry(t, root, stateDir)
	session := connectRegistry(t, registry)
	args := map[string]any{"path": "once.txt", "content": "only once\n", "create_only": true, "operation_id": "write-once"}
	first := call(t, session, "write", args).StructuredContent.(map[string]any)
	if first["operation_id"] != "write-once" || first["replayed"] == true {
		t.Fatalf("unexpected first operation result: %#v", first)
	}
	second := call(t, session, "write", args).StructuredContent.(map[string]any)
	if second["operation_id"] != "write-once" || second["replayed"] != true {
		t.Fatalf("expected replayed write result: %#v", second)
	}
	callError(t, session, "write", map[string]any{"path": "once.txt", "content": "different\n", "create_only": true, "operation_id": "write-once"})
}

func TestEditAppliesMultipleAnchoredChangesAndRejectsStaleSnapshotOverMCP(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	call(t, session, "write", map[string]any{"path": "edit.txt", "content": "one\ntwo\nthree\n", "create_only": true})

	read := call(t, session, "read", map[string]any{"path": "edit.txt", "mode": "hashline"}).StructuredContent.(map[string]any)
	file := read["file"].(map[string]any)
	content := file["content"].(string)
	firstLine, firstHash := hashlineFor(t, content, "one")
	lastLine, lastHash := hashlineFor(t, content, "three")
	result := call(t, session, "edit", map[string]any{
		"path": "edit.txt", "snapshot": file["snapshot"],
		"edits": []any{
			map[string]any{"mode": "replace", "start_line": firstLine, "start_hash": firstHash, "replacement": "ONE"},
			map[string]any{"mode": "insert_after", "start_line": lastLine, "start_hash": lastHash, "replacement": "four"},
		},
	}).StructuredContent.(map[string]any)
	editResult := result["result"].(map[string]any)
	if editResult["edits"] != float64(2) || !strings.Contains(editResult["preview"].(map[string]any)["content"].(string), "ONE") {
		t.Fatalf("unexpected edit result: %#v", editResult)
	}

	updated := call(t, session, "read", map[string]any{"path": "edit.txt", "mode": "plain"}).StructuredContent.(map[string]any)
	if got := updated["file"].(map[string]any)["content"].(string); !strings.Contains(got, "1\tONE") || !strings.Contains(got, "4\tfour") {
		t.Fatalf("multiple edits were not applied: %q", got)
	}
	callError(t, session, "edit", map[string]any{
		"path": "edit.txt", "snapshot": file["snapshot"],
		"edits": []any{map[string]any{"start_line": firstLine, "start_hash": firstHash, "replacement": "stale"}},
	})
}

func TestCWDScopedReadWriteEditFindAndSearch(t *testing.T) {
	registry, root := testRegistry(t)
	for _, dir := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	session := connectRegistry(t, registry)

	call(t, session, "write", map[string]any{"cwd": "one", "path": "pkg/a.go", "content": "package pkg\n\nfunc Alpha() string { return \"one\" }\n", "create_only": true})
	call(t, session, "write", map[string]any{"cwd": "two", "path": "pkg/a.go", "content": "package pkg\n\nfunc Beta() string { return \"two\" }\n", "create_only": true})

	info := call(t, session, "workspace", map[string]any{"cwd": "one"}).StructuredContent.(map[string]any)
	if info["cwd"] != filepath.Join(root, "one") {
		t.Fatalf("unexpected workspace info: %#v", info)
	}
	dir := call(t, session, "read", map[string]any{"cwd": "one", "path": ".", "depth": 3}).StructuredContent.(map[string]any)
	if dir["type"] != "directory" || len(dir["entries"].([]any)) == 0 {
		t.Fatalf("unexpected directory read: %#v", dir)
	}
	found := call(t, session, "find", map[string]any{"cwd": "one", "pattern": "**/*.go"}).StructuredContent.(map[string]any)
	if paths := found["paths"].([]any); found["backend"] != "native" || len(paths) != 1 || paths[0] != "pkg/a.go" {
		t.Fatalf("unexpected find result: %#v", found)
	}
	searched := call(t, session, "search", map[string]any{"cwd": "one", "query": "Alpha", "glob": "**/*.go", "case_sensitive": true}).StructuredContent.(map[string]any)
	if searched["backend"] != "native" || len(searched["matches"].([]any)) != 1 {
		t.Fatalf("unexpected search result: %#v", searched)
	}
	miss := call(t, session, "search", map[string]any{"cwd": "one", "query": "Beta", "glob": "**/*.go", "case_sensitive": true}).StructuredContent.(map[string]any)
	if len(miss["matches"].([]any)) != 0 {
		t.Fatalf("cwd leaked across workspaces: %#v", miss)
	}

	read := call(t, session, "read", map[string]any{"cwd": "one", "path": "pkg/a.go", "mode": "hashline"}).StructuredContent.(map[string]any)
	file := read["file"].(map[string]any)
	line, hash := hashlineFor(t, file["content"].(string), "func Alpha")
	call(t, session, "edit", map[string]any{
		"cwd": "one", "path": "pkg/a.go", "snapshot": file["snapshot"],
		"edits": []any{map[string]any{"mode": "replace", "start_line": line, "start_hash": hash, "replacement": "func Alpha() string { return \"changed\" }"}},
	})
	data, err := os.ReadFile(filepath.Join(root, "one", "pkg", "a.go"))
	if err != nil || !strings.Contains(string(data), "changed") {
		t.Fatalf("edit missing: %s, %v", data, err)
	}
}

func TestWorkspaceIncludesGitStateAndDoctorIsStructured(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	registry, root := testRegistry(t)
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test User"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "tracked.txt"}, {"commit", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	session := connectRegistry(t, registry)
	info := call(t, session, "workspace", map[string]any{"cwd": "repo"}).StructuredContent.(map[string]any)
	if info["is_git_repo"] != true || info["repo_root"] != repo || info["git_dirty"] != true || info["git_head"] == "" {
		t.Fatalf("workspace missing git state: %#v", info)
	}
	changed := info["git_changed_files"].([]any)
	if len(changed) != 1 || changed[0] != "tracked.txt" {
		t.Fatalf("unexpected changed files: %#v", changed)
	}
	if info["environment_policy"] != "inherit" {
		t.Fatalf("unexpected environment policy: %#v", info)
	}

	doctor := call(t, session, "doctor", map[string]any{"cwd": "repo"}).StructuredContent.(map[string]any)
	if doctor["mcp_sdk_version"] == "" || doctor["mcp_protocol_version"] == "" || doctor["environment_policy"] != "inherit" {
		t.Fatalf("unexpected doctor metadata: %#v", doctor)
	}
	checks := doctor["checks"].([]any)
	if len(checks) == 0 {
		t.Fatalf("doctor returned no checks: %#v", doctor)
	}
}

func TestWorkspaceLoadsAgentsInstructionsInScopeOrder(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	registry, root := testRegistry(t)
	repo := filepath.Join(root, "repo")
	for _, dir := range []string{repo, filepath.Join(repo, "pkg", "api")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("git", "init")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v: %s", err, out)
	}
	for path, content := range map[string]string{
		filepath.Join(root, "AGENTS.md"):               "workspace instructions",
		filepath.Join(repo, "AGENTS.md"):               "repo instructions",
		filepath.Join(repo, "pkg", "AGENTS.md"):        "pkg instructions",
		filepath.Join(repo, "pkg", "api", "AGENTS.md"): "api instructions",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	session := connectRegistry(t, registry)
	out := call(t, session, "instructions", map[string]any{"cwd": "repo/pkg/api"}).StructuredContent.(map[string]any)
	instructions := out["instructions"].([]any)
	if len(instructions) != 4 {
		t.Fatalf("instruction count = %d: %#v", len(instructions), out)
	}
	want := []string{"workspace instructions", "repo instructions", "pkg instructions", "api instructions"}
	for i, item := range instructions {
		got := item.(map[string]any)["content"].(string)
		if got != want[i] {
			t.Fatalf("instruction[%d] = %q, want %q; %#v", i, got, want[i], instructions)
		}
	}
}

func TestHarnessRejectsEscapingCWD(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	callError(t, session, "read", map[string]any{"cwd": "..", "path": "."})
	callError(t, session, "write", map[string]any{"path": "../escape", "content": "nope"})
}

func TestReadAllowsAbsolutePathsButMutationsStaySandboxed(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	outside := t.TempDir()
	filePath := filepath.Join(outside, "notes.md")
	if err := os.WriteFile(filePath, []byte("# Outside\nread me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := call(t, session, "read", map[string]any{"path": filePath, "mode": "plain"}).StructuredContent.(map[string]any)
	if read["type"] != "file" || !strings.Contains(read["file"].(map[string]any)["content"].(string), "read me") {
		t.Fatalf("absolute file read failed: %#v", read)
	}
	dir := call(t, session, "read", map[string]any{"path": outside, "depth": 1}).StructuredContent.(map[string]any)
	if dir["type"] != "directory" || len(dir["entries"].([]any)) != 1 {
		t.Fatalf("absolute directory read failed: %#v", dir)
	}
	found := call(t, session, "find", map[string]any{"path": outside, "pattern": "**/*.md"}).StructuredContent.(map[string]any)
	if len(found["paths"].([]any)) != 1 {
		t.Fatalf("absolute find failed: %#v", found)
	}
	searched := call(t, session, "search", map[string]any{"path": outside, "query": "read me"}).StructuredContent.(map[string]any)
	if len(searched["matches"].([]any)) != 1 {
		t.Fatalf("absolute search failed: %#v", searched)
	}
	callError(t, session, "write", map[string]any{"path": filepath.Join(outside, "write.md"), "content": "nope"})
	callError(t, session, "edit", map[string]any{"path": filePath, "snapshot": "bad", "edits": []any{map[string]any{"mode": "replace", "start_line": 1, "start_hash": "bad", "replacement": "nope"}}})
}

func TestPublishImageReturnsInlineImageContentFromAbsolutePath(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	out := t.TempDir()
	path := filepath.Join(out, "pixel.png")
	var encoded bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 0x25, G: 0x6f, B: 0xa1, A: 0xff})
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	result := call(t, session, "publish_image", map[string]any{"path": path})
	if len(result.Content) != 1 {
		t.Fatalf("content count = %d, want 1", len(result.Content))
	}
	published, ok := result.Content[0].(*sdkmcp.ImageContent)
	if !ok || published.MIMEType != "image/png" || !bytes.Equal(published.Data, encoded.Bytes()) {
		t.Fatalf("unexpected image content: %#v", result.Content[0])
	}
	metadata := result.StructuredContent.(map[string]any)
	if metadata["path"] != filepath.ToSlash(path) || metadata["mime_type"] != "image/png" || metadata["bytes"] != float64(encoded.Len()) {
		t.Fatalf("unexpected image metadata: %#v", metadata)
	}
}

func TestPublishImageRejectsInvalidInputs(t *testing.T) {
	registry, root := testRegistry(t)
	session := connectRegistry(t, registry)
	textPath := filepath.Join(root, "not-image.txt")
	if err := os.WriteFile(textPath, []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	unsupported := callError(t, session, "publish_image", map[string]any{"path": textPath})
	if text, ok := unsupported.Content[0].(*sdkmcp.TextContent); !ok || !strings.Contains(text.Text, "unsupported image type") {
		t.Fatalf("unexpected unsupported-format error: %#v", unsupported.Content)
	}
	callError(t, session, "publish_image", map[string]any{"path": root})
	callError(t, session, "publish_image", map[string]any{"path": filepath.Join(root, "missing.png")})
}

func TestPublishImageRejectsAnimatedGIFAndOversizedFiles(t *testing.T) {
	registry, root := testRegistry(t)
	session := connectRegistry(t, registry)
	palette := color.Palette{color.Black, color.White}
	frame := image.NewPaletted(image.Rect(0, 0, 1, 1), palette)
	var animated bytes.Buffer
	if err := gif.EncodeAll(&animated, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{0, 1}}); err != nil {
		t.Fatal(err)
	}
	animatedPath := filepath.Join(root, "animated.gif")
	if err := os.WriteFile(animatedPath, animated.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	result := callError(t, session, "publish_image", map[string]any{"path": animatedPath})
	if text, ok := result.Content[0].(*sdkmcp.TextContent); !ok || !strings.Contains(text.Text, "animated GIF") {
		t.Fatalf("unexpected animated GIF error: %#v", result.Content)
	}

	registry.MaxFileBytes = 8
	result = callError(t, session, "publish_image", map[string]any{"path": animatedPath})
	if text, ok := result.Content[0].(*sdkmcp.TextContent); !ok || !strings.Contains(text.Text, "exceeds maximum") {
		t.Fatalf("unexpected size-limit error: %#v", result.Content)
	}
}

func TestReadWriteArchiveSQLiteURLAndInternalTargets(t *testing.T) {
	registry, root := testRegistry(t)
	session := connectRegistry(t, registry)

	call(t, session, "write", map[string]any{"path": "data.zip:docs/readme.txt", "content": "from zip"})
	zipRead := call(t, session, "read", map[string]any{"path": "data.zip:docs/readme.txt"}).StructuredContent.(map[string]any)
	if zipRead["type"] != "archive" || zipRead["content"] != "from zip" {
		t.Fatalf("unexpected zip read: %#v", zipRead)
	}
	zipList := call(t, session, "read", map[string]any{"path": "data.zip"}).StructuredContent.(map[string]any)
	if zipList["type"] != "archive" || !strings.Contains(zipList["content"].(string), "docs/readme.txt") {
		t.Fatalf("unexpected zip list: %#v", zipList)
	}
	zipSearch := call(t, session, "search", map[string]any{"path": "data.zip", "query": "from"}).StructuredContent.(map[string]any)
	if len(zipSearch["matches"].([]any)) != 1 {
		t.Fatalf("unexpected zip search: %#v", zipSearch)
	}
	if _, err := zip.OpenReader(filepath.Join(root, "data.zip")); err != nil {
		t.Fatalf("invalid zip: %v", err)
	}

	dbPath := filepath.Join(root, "app.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE notes (title TEXT, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	call(t, session, "write", map[string]any{"path": "app.db:notes", "content": `{"title":"one","body":"hello"}`})
	tables := call(t, session, "read", map[string]any{"path": "app.db"}).StructuredContent.(map[string]any)
	if got := tables["tables"].([]any); len(got) != 1 || got[0] != "notes" {
		t.Fatalf("unexpected sqlite tables: %#v", tables)
	}
	rows := call(t, session, "read", map[string]any{"path": "app.db:notes"}).StructuredContent.(map[string]any)
	if got := rows["rows"].([]any); len(got) != 1 || got[0].(map[string]any)["title"] != "one" {
		t.Fatalf("unexpected sqlite rows: %#v", rows)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("from url")) }))
	defer server.Close()
	urlRead := call(t, session, "read", map[string]any{"path": server.URL}).StructuredContent.(map[string]any)
	if urlRead["type"] != "url" || urlRead["content"] != "from url" {
		t.Fatalf("unexpected url read: %#v", urlRead)
	}
	call(t, session, "write", map[string]any{"path": "internal.txt", "content": "inside"})
	internal := call(t, session, "read", map[string]any{"path": "workspace://internal.txt", "mode": "plain"}).StructuredContent.(map[string]any)
	if internal["type"] != "file" || !strings.Contains(internal["file"].(map[string]any)["content"].(string), "inside") {
		t.Fatalf("unexpected internal read: %#v", internal)
	}
	notebook := `{"cells":[{"cell_type":"markdown","source":["# Title\n"]},{"cell_type":"code","source":["print(1)\n"]}]}`
	call(t, session, "write", map[string]any{"path": "demo.ipynb", "content": notebook})
	nb := call(t, session, "read", map[string]any{"path": "demo.ipynb"}).StructuredContent.(map[string]any)
	if nb["type"] != "notebook" || !strings.Contains(nb["content"].(string), "print(1)") {
		t.Fatalf("unexpected notebook read: %#v", nb)
	}
}

func TestTodoPhaseMutationsAreAtomic(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	created := call(t, session, "todo_update", map[string]any{"action": "init", "list": []any{
		map[string]any{"phase": "Build", "items": []any{"Wire tools", "Run tests"}},
	}}).StructuredContent.(map[string]any)
	if created["status"] != "active" || created["updated_at"] == "" || !strings.Contains(created["summary"].(string), "Wire tools") {
		t.Fatalf("unexpected todo init: %#v", created)
	}
	call(t, session, "todo_update", map[string]any{"action": "start", "task": "Wire"})
	done := call(t, session, "todo_update", map[string]any{"action": "done", "task": "Wire"}).StructuredContent.(map[string]any)
	if len(done["completed_tasks"].([]any)) != 1 {
		t.Fatalf("missing completed transition: %#v", done)
	}
	rejected := call(t, session, "todo_update", map[string]any{"action": "done", "task": "missing"}).StructuredContent.(map[string]any)
	if rejected["applied"] != false || rejected["status"] != "rejected" || rejected["error"].(map[string]any)["code"] != "missing_task" {
		t.Fatalf("missing task should be recoverable structured rejection: %#v", rejected)
	}
	view := call(t, session, "todo_view", map[string]any{}).StructuredContent.(map[string]any)
	if !strings.Contains(view["summary"].(string), "Wire tools") || !strings.Contains(view["summary"].(string), "Run tests") {
		t.Fatalf("todo state lost after failed mutation: %#v", view)
	}
}

func TestTodoInitAutoMergesDuplicatePhasesAndReportsWarnings(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	created := call(t, session, "todo_update", map[string]any{"action": "init", "list": []any{
		map[string]any{"phase": "Implement", "items": []any{"Wire API", "Run tests"}},
		map[string]any{"phase": "Implement", "items": []any{"Run tests", "Update docs"}},
	}}).StructuredContent.(map[string]any)
	if created["applied"] != true || created["status"] != "active" {
		t.Fatalf("duplicate phase init should apply: %#v", created)
	}
	warnings := fmt.Sprint(created["warnings"])
	if !strings.Contains(warnings, "merged duplicate phase") || !strings.Contains(warnings, "removed duplicate task") {
		t.Fatalf("expected merge/dedupe warnings: %#v", created)
	}
	if !strings.Contains(created["summary"].(string), "Wire API") || !strings.Contains(created["summary"].(string), "Update docs") {
		t.Fatalf("merged items missing: %#v", created)
	}
	if strings.Count(created["summary"].(string), "Run tests") != 1 {
		t.Fatalf("duplicate task not deduped: %#v", created)
	}
}

func TestTodoSetReplacesListWithOpenCodeStyleTodos(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	set := call(t, session, "todo_update", map[string]any{"action": "set", "todos": []any{
		map[string]any{"content": "Inspect todo design", "status": "in_progress", "priority": "high", "phase": "Inspect"},
		map[string]any{"content": "Implement set op", "status": "pending", "priority": "medium", "phase": "Implement"},
		map[string]any{"content": "Implement set op", "status": "pending", "priority": "medium", "phase": "Implement"},
		map[string]any{"content": "Run tests", "status": "completed", "priority": "low", "phase": "Validate"},
	}}).StructuredContent.(map[string]any)
	if set["applied"] != true || set["status"] != "active" {
		t.Fatalf("todo set should apply: %#v", set)
	}
	if !strings.Contains(fmt.Sprint(set["warnings"]), "removed duplicate task") {
		t.Fatalf("expected set warnings: %#v", set)
	}
	todos := set["todos"].([]any)
	if len(todos) != 3 {
		t.Fatalf("flat todo count = %d: %#v", len(todos), set)
	}
	first := todos[0].(map[string]any)
	if first["content"] != "Inspect todo design" || first["status"] != "in_progress" || first["priority"] != "high" || first["phase"] != "Inspect" {
		t.Fatalf("unexpected canonical todo: %#v", first)
	}
	if !strings.Contains(set["summary"].(string), "Validate") || !strings.Contains(set["summary"].(string), "Run tests") {
		t.Fatalf("phase summary missing set todos: %#v", set)
	}
	set2 := call(t, session, "todo_update", map[string]any{"action": "set", "todos": []any{
		map[string]any{"content": "Only task", "status": "pending", "priority": "low"},
	}}).StructuredContent.(map[string]any)
	if len(set2["todos"].([]any)) != 1 || !strings.Contains(set2["summary"].(string), "Only task") || strings.Contains(set2["summary"].(string), "Inspect todo design") {
		t.Fatalf("todo set should replace list: %#v", set2)
	}
}

func TestTodoValidationFailuresReturnModelGuidance(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	callError(t, session, "todo_update", map[string]any{"action": "wat"})
	emptyItem := call(t, session, "todo_update", map[string]any{"action": "append", "items": []any{""}}).StructuredContent.(map[string]any)
	if emptyItem["applied"] != false || emptyItem["error"].(map[string]any)["code"] != "empty_item" || emptyItem["error"].(map[string]any)["hint"] == "" {
		t.Fatalf("empty item should include recoverable guidance: %#v", emptyItem)
	}
	callError(t, session, "todo_update", map[string]any{"action": "set", "todos": []any{map[string]any{"content": "Task", "status": "later", "priority": "high"}}})
}

func TestTodoPersistsAcrossRegistryRestart(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	first := connectRegistry(t, testPersistentRegistry(t, root, stateDir))
	call(t, first, "todo_update", map[string]any{"action": "init", "list": []any{
		map[string]any{"phase": "Persist", "items": []any{"Save todos"}},
	}})
	_ = first.Close()
	second := connectRegistry(t, testPersistentRegistry(t, root, stateDir))
	view := call(t, second, "todo_view", map[string]any{}).StructuredContent.(map[string]any)
	if !strings.Contains(view["summary"].(string), "Save todos") {
		t.Fatalf("todo did not persist: %#v", view)
	}
	call(t, second, "todo_update", map[string]any{"action": "archive"})
	_ = second.Close()
	third := connectRegistry(t, testPersistentRegistry(t, root, stateDir))
	archived := call(t, third, "todo_view", map[string]any{}).StructuredContent.(map[string]any)
	if archived["status"] != "archived" || strings.Contains(archived["summary"].(string), "Save todos") {
		t.Fatalf("archived todo should not reload active tasks: %#v", archived)
	}
}

func TestTodoScopesToGitReposUnderWorkspaceRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	stateDir := t.TempDir()
	for _, repo := range []string{"repo-a", "repo-b"} {
		dir := filepath.Join(root, repo)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "init")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init %s failed: %v: %s", repo, err, out)
		}
	}

	first := connectRegistry(t, testPersistentRegistry(t, root, stateDir))
	call(t, first, "todo_update", map[string]any{"cwd": "repo-a", "action": "init", "list": []any{
		map[string]any{"phase": "Repo A", "items": []any{"Fix alpha"}},
	}})
	call(t, first, "todo_update", map[string]any{"cwd": "repo-b", "action": "init", "list": []any{
		map[string]any{"phase": "Repo B", "items": []any{"Fix beta"}},
	}})

	viewA := call(t, first, "todo_view", map[string]any{"cwd": "repo-a"}).StructuredContent.(map[string]any)
	if !strings.Contains(viewA["summary"].(string), "Fix alpha") || strings.Contains(viewA["summary"].(string), "Fix beta") {
		t.Fatalf("repo-a todo leaked or lost: %#v", viewA)
	}
	viewB := call(t, first, "todo_view", map[string]any{"cwd": "repo-b"}).StructuredContent.(map[string]any)
	if !strings.Contains(viewB["summary"].(string), "Fix beta") || strings.Contains(viewB["summary"].(string), "Fix alpha") {
		t.Fatalf("repo-b todo leaked or lost: %#v", viewB)
	}
	_ = first.Close()

	second := connectRegistry(t, testPersistentRegistry(t, root, stateDir))
	reloadedA := call(t, second, "todo_view", map[string]any{"cwd": "repo-a"}).StructuredContent.(map[string]any)
	if !strings.Contains(reloadedA["summary"].(string), "Fix alpha") || strings.Contains(reloadedA["summary"].(string), "Fix beta") {
		t.Fatalf("repo-a todo did not persist independently: %#v", reloadedA)
	}
}

func TestPlanTool(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)

	plan := call(t, session, "plan_draft", map[string]any{
		"task":        "Improve planning",
		"evidence":    []any{"PROMPT.md read", "tools.go inspected"},
		"constraints": []any{"tool budget under 30"},
		"max_chars":   4000,
	}).StructuredContent.(map[string]any)
	if !strings.Contains(plan["markdown"].(string), "## Evidence") || plan["warnings"] != nil {
		t.Fatalf("unexpected plan output: %#v", plan)
	}
}

func TestPlanBuildModeGatesMutatingTools(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	started := call(t, session, "plan_control", map[string]any{"action": "start", "task": "Gate mutations", "evidence": []any{"test request"}}).StructuredContent.(map[string]any)
	if started["mode"] != "plan" || started["status"] != "draft" || started["plan_id"] == "" {
		t.Fatalf("unexpected started plan: %#v", started)
	}
	info := call(t, session, "workspace", map[string]any{}).StructuredContent.(map[string]any)
	if info["workflow_mode"] != "plan" || info["active_plan_id"] != started["plan_id"] {
		t.Fatalf("workspace did not expose workflow state: %#v", info)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "notes.md"), []byte("plan mode read access\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call(t, session, "read", map[string]any{"path": ".", "depth": 1})
	call(t, session, "read", map[string]any{"path": outside, "depth": 1})
	call(t, session, "find", map[string]any{"path": outside, "pattern": "**/*.md"})
	call(t, session, "search", map[string]any{"path": outside, "query": "plan mode"})
	callError(t, session, "write", map[string]any{"path": "blocked.txt", "content": "no"})
	callError(t, session, "write", map[string]any{"path": filepath.Join(outside, "blocked.txt"), "content": "no"})
	callError(t, session, "todo_update", map[string]any{"action": "set", "todos": []any{map[string]any{"content": "blocked", "status": "pending"}}})
	view := call(t, session, "todo_view", map[string]any{}).StructuredContent.(map[string]any)
	if view["status"] != "active" {
		t.Fatalf("todo view should remain available: %#v", view)
	}
	callError(t, session, "bash", map[string]any{"command": "true"})
	approved := call(t, session, "plan_control", map[string]any{"action": "approve", "plan_id": started["plan_id"]}).StructuredContent.(map[string]any)
	if approved["mode"] != "plan" || approved["status"] != "approved" || approved["approved_at"] == "" {
		t.Fatalf("unexpected approved plan: %#v", approved)
	}
	built := call(t, session, "plan_control", map[string]any{"action": "build", "plan_id": started["plan_id"]}).StructuredContent.(map[string]any)
	if built["mode"] != "build" || built["status"] != "building" || built["built_at"] == "" {
		t.Fatalf("unexpected build plan: %#v", built)
	}
	call(t, session, "write", map[string]any{"path": "allowed.txt", "content": "yes"})
}

func TestPromptContainsCoordinationGuidance(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "PROMPT.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 8000 {
		t.Fatalf("PROMPT.md is %d bytes; project instructions are limited to 8000", len(data))
	}
	content := string(data)
	for _, want := range []string{
		"PLAN FORMAT",
		"Validation",
		"A valid plan must cite evidence",
		"tool-call budget",
		"Read small files completely in one call",
		"Reuse content, snapshots, and hashes already returned",
		"Batch known non-overlapping changes",
		"not ad hoc Python",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("PROMPT.md missing %q", want)
		}
	}
}

func TestLSPStatusCapabilitiesAndDiagnostics(t *testing.T) {
	registry, root := testRegistry(t)
	session := connectRegistry(t, registry)
	status := call(t, session, "lsp_inspect", map[string]any{"action": "status"}).StructuredContent.(map[string]any)
	if status["success"] != true || len(status["servers"].([]any)) == 0 {
		t.Fatalf("unexpected lsp status: %#v", status)
	}
	caps := call(t, session, "lsp_inspect", map[string]any{"action": "capabilities"}).StructuredContent.(map[string]any)
	if caps["success"] != true || len(caps["capabilities"].([]any)) == 0 {
		t.Fatalf("unexpected lsp capabilities: %#v", caps)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() {\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diags := call(t, session, "lsp_inspect", map[string]any{"action": "diagnostics", "file": "main.go", "timeout": 10000}).StructuredContent.(map[string]any)
	if diags["action"] != "diagnostics" {
		t.Fatalf("unexpected lsp diagnostics: %#v", diags)
	}
	callError(t, session, "lsp_inspect", map[string]any{"action": "diagnostics", "file": "missing.go"})
}

func TestAstToolsUseRealAstGrepBackendWhenAvailable(t *testing.T) {
	if _, err := exec.LookPath("ast-grep"); err != nil {
		t.Skip("ast-grep not installed")
	}
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	call(t, session, "write", map[string]any{"path": "main.js", "content": "console.log('x')\n"})
	grep := call(t, session, "ast_grep", map[string]any{"pat": "console.log($$$)", "paths": []any{"main.js"}}).StructuredContent.(map[string]any)
	if !strings.Contains(grep["output"].(string), "console.log") {
		t.Fatalf("unexpected ast_grep output: %#v", grep)
	}
	preview := call(t, session, "ast_preview", map[string]any{"ops": []any{map[string]any{"pat": "console.log($$$ARGS)", "out": "logger.info($$$ARGS)"}}, "paths": []any{"main.js"}}).StructuredContent.(map[string]any)
	if preview["applied"] != false {
		t.Fatalf("ast_preview applied unexpectedly: %#v", preview)
	}
}

func TestBashCWDAndJobLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell commands")
	}
	registry, root := testRegistry(t)
	if err := os.Mkdir(filepath.Join(root, "one"), 0o755); err != nil {
		t.Fatal(err)
	}
	session := connectRegistry(t, registry)

	value := call(t, session, "bash", map[string]any{"cwd": "one", "command": "pwd", "yield_time_ms": 1000}).StructuredContent.(map[string]any)
	if value["mode"] != "completed" || value["status"] != "succeeded" || !strings.Contains(value["output"].(string), filepath.Join(root, "one")) {
		t.Fatalf("unexpected bash cwd result: %#v", value)
	}
	failure := call(t, session, "bash", map[string]any{"cwd": "one", "command": "printf failure; exit 7", "yield_time_ms": 1000}).StructuredContent.(map[string]any)
	if failure["mode"] != "completed" || failure["status"] != "failed" || failure["exit_code"].(float64) != 7 {
		t.Fatalf("unexpected failed bash result: %#v", failure)
	}

	promoted := call(t, session, "bash", map[string]any{"cwd": "one", "command": "printf start; sleep 0.2; printf end", "yield_time_ms": 10}).StructuredContent.(map[string]any)
	if promoted["mode"] != "background" || promoted["session_id"] == "" {
		t.Fatalf("expected bash promotion: %#v", promoted)
	}
	waitForJob(t, session, promoted["session_id"].(string), "end")

	started := call(t, session, "job_control", map[string]any{"action": "start", "cwd": "one", "command": "cat"}).StructuredContent.(map[string]any)
	start := started["started"].(map[string]any)
	id := start["session_id"].(string)
	call(t, session, "job_control", map[string]any{"action": "write", "id": id, "input": "hello\n", "close_after": true})
	waitForJob(t, session, id, "hello")
	listed := call(t, session, "job_status", map[string]any{"action": "list"}).StructuredContent.(map[string]any)
	if listed["count"].(float64) < 1 {
		t.Fatalf("job list empty: %#v", listed)
	}
	call(t, session, "job_control", map[string]any{"action": "forget", "id": id})

	cancelled := call(t, session, "job_control", map[string]any{"action": "start", "cwd": "one", "command": "sleep 5"}).StructuredContent.(map[string]any)
	cancelID := cancelled["started"].(map[string]any)["session_id"].(string)
	call(t, session, "job_control", map[string]any{"action": "cancel", "id": cancelID})
}

func TestJobSupervisionPublicContract(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process signaling")
	}
	registry, root := testRegistry(t)
	if err := os.Mkdir(filepath.Join(root, "svc"), 0o755); err != nil {
		t.Fatal(err)
	}
	session := connectRegistry(t, registry)

	started := call(t, session, "job_control", map[string]any{
		"action": "start", "cwd": "svc", "name": "web", "command": "printf ready; sleep 5",
		"ready": map[string]any{"log": "ready", "timeout_seconds": 2}, "restart": "no",
	}).StructuredContent.(map[string]any)
	start := started["started"].(map[string]any)
	if start["name"] != "web" || start["ready"] != true {
		t.Fatalf("unexpected supervised start: %#v", start)
	}

	waited := call(t, session, "job_status", map[string]any{"action": "wait", "id": "web", "for": "ready", "timeout_seconds": 2}).StructuredContent.(map[string]any)
	waitResult := waited["wait"].(map[string]any)
	if waitResult["satisfied"] != true {
		t.Fatalf("readiness wait not satisfied: %#v", waitResult)
	}

	restarted := call(t, session, "job_control", map[string]any{"action": "restart", "id": "web"}).StructuredContent.(map[string]any)
	if restarted["started"].(map[string]any)["name"] != "web" {
		t.Fatalf("restart lost stable name: %#v", restarted)
	}
	call(t, session, "job_control", map[string]any{"action": "signal", "id": "web", "signal": "SIGTERM"})
	exited := call(t, session, "job_status", map[string]any{"action": "wait", "id": "web", "for": "exit", "timeout_seconds": 2}).StructuredContent.(map[string]any)
	if exited["wait"].(map[string]any)["satisfied"] != true {
		t.Fatalf("exit wait not satisfied: %#v", exited)
	}
	call(t, session, "job_control", map[string]any{"action": "forget", "id": "web"})

	callError(t, session, "job_status", map[string]any{"action": "wait", "id": "missing", "for": "pattern"})
}

func hashlineFor(t *testing.T, content, needle string) (int, string) {
	t.Helper()
	for _, line := range strings.Split(content, "\n") {
		if strings.Contains(line, needle) {
			left, _, _ := strings.Cut(line, "|")
			parts := strings.SplitN(left, ":", 2)
			var lineNumber int
			if _, err := fmt.Sscanf(parts[0], "%d", &lineNumber); err != nil {
				t.Fatal(err)
			}
			return lineNumber, parts[1]
		}
	}
	t.Fatalf("line containing %q missing: %s", needle, content)
	return 0, ""
}

func waitForJob(t *testing.T, session *sdkmcp.ClientSession, id, wantOutput string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		value := call(t, session, "job_status", map[string]any{"action": "poll", "id": id, "cursor": 0}).StructuredContent.(map[string]any)
		poll := value["poll"].(map[string]any)
		if poll["status"] != "running" {
			if poll["status"] != "succeeded" || !strings.Contains(poll["output"].(string), wantOutput) {
				t.Fatalf("unexpected job result: %#v", poll)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
}
