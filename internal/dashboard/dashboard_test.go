package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/divyam234/codeforge/internal/mcp"
	"github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/storage"
	"github.com/divyam234/codeforge/internal/tools"
)

func TestDashboardEndToEnd(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "repo")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	store, err := storage.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.InitActivity(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TouchWorkspace(ctx, root); err != nil {
		t.Fatal(err)
	}
	manager := process.NewManager(root, "unrestricted", nil, "/bin/sh", 3, 65536, 5*time.Second, "inherit", nil)
	s := mcp.NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetAPIKey("test-secret")
	s.SetActivityStore(store)
	(&tools.Registry{Root: root, Store: store, Processes: manager, MaxFileBytes: 65536, MaxSearchResults: 100, MaxTreeEntries: 100, ForegroundYield: 10 * time.Millisecond}).Register(s)
	handler := s.HTTPHandler()
	d := New(Config{Password: "test-secret", Root: root, Version: "test", Store: store, Processes: manager, MCP: s, ToolHandler: handler, APIKey: "test-secret"})
	server := httptest.NewServer(d.Wrap(handler))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	request := func(method, path string, body any, origin string, header bool) (int, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, e := json.Marshal(body)
			if e != nil {
				t.Fatal(e)
			}
			reader = bytes.NewReader(raw)
		}
		req, e := http.NewRequest(method, server.URL+path, reader)
		if e != nil {
			t.Fatal(e)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if header {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CodeForge-Dashboard", "1")
		}
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		raw, e := io.ReadAll(resp.Body)
		if e != nil {
			t.Fatal(e)
		}
		return resp.StatusCode, raw
	}
	if code, _ := request("GET", "/dashboard/api/state", nil, "", false); code != 401 {
		t.Fatalf("unauthenticated state = %d", code)
	}
	if code, _ := request("POST", "/dashboard/api/login", map[string]string{"password": "test-secret"}, "https://evil.example", true); code != 403 {
		t.Fatalf("cross-origin login = %d", code)
	}
	if code, _ := request("POST", "/dashboard/api/login", map[string]string{"password": "wrong"}, server.URL, true); code != 401 {
		t.Fatalf("wrong password = %d", code)
	}
	if code, raw := request("POST", "/dashboard/api/login", map[string]string{"password": "test-secret"}, server.URL, true); code != 200 {
		t.Fatalf("login = %d %s", code, raw)
	}
	if code, raw := request("GET", "/dashboard/", nil, "", false); code != 200 || !bytes.Contains(raw, []byte("CodeForge Control")) {
		t.Fatalf("embedded UI = %d %s", code, raw)
	}
	var wasm string
	_ = fs.WalkDir(assets, "dist", func(path string, entry fs.DirEntry, err error) error {
		if strings.HasSuffix(path, ".wasm") {
			wasm = strings.TrimPrefix(path, "dist/")
		}
		return err
	})
	if wasm == "" {
		t.Fatal("Ghostty WASM not embedded")
	}
	if code, raw := request("GET", "/dashboard/"+wasm, nil, "", false); code != 200 || len(raw) < 100 || string(raw[:4]) != "\x00asm" {
		t.Fatalf("embedded WASM = %d", code)
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		code, raw := request("POST", "/dashboard/api/action", map[string]any{"name": name, "arguments": args}, server.URL, true)
		if code != 200 {
			t.Fatalf("%s HTTP %d %s", name, code, raw)
		}
		var r map[string]any
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if code, _ := request("POST", "/dashboard/api/action", map[string]any{"name": "workspace"}, server.URL, false); code != 403 {
		t.Fatalf("CSRF = %d", code)
	}
	if code, _ := request("POST", "/dashboard/api/action", map[string]any{"name": "bash"}, server.URL, true); code != 403 {
		t.Fatalf("unexposed tool = %d", code)
	}
	for range 3 {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "workspace", "arguments": map[string]any{"cwd": "repo"}}})
		req, _ := http.NewRequest("POST", server.URL+"/mcp", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer test-secret")
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || bytes.Contains(raw, []byte("\"isError\":true")) {
			t.Fatalf("MCP call %d %s", resp.StatusCode, raw)
		}
	}
	start := call("job_control", map[string]any{"action": "start", "cwd": "repo", "name": "test-job", "command": "sleep 2"})
	if start["isError"] == true {
		t.Fatalf("start failed: %v", start)
	}
	id := start["structuredContent"].(map[string]any)["result"].(map[string]any)["started"].(map[string]any)["session_id"].(string)
	defer manager.Cancel(id)
	if code, _ := request("GET", "/dashboard/api/job?id="+id, nil, "", false); code != 200 {
		t.Fatalf("job poll %d", code)
	}
	plan := call("plan", map[string]any{"op": "start", "cwd": "repo", "task": "test plan", "markdown": "# Test plan"})
	if plan["isError"] == true {
		t.Fatalf("plan start failed: %v", plan)
	}
	// Supplying another cwd cannot bypass the actual job's workflow gate.
	blocked := call("job_control", map[string]any{"action": "cancel", "id": id, "cwd": "."})
	if blocked["isError"] != true {
		t.Fatalf("job control bypassed plan gate: %v", blocked)
	}
	planID := plan["structuredContent"].(map[string]any)["result"].(map[string]any)["plan_id"].(string)
	for _, op := range []string{"approve", "build"} {
		result := call("plan", map[string]any{"op": op, "cwd": "repo", "plan_id": planID})
		if result["isError"] == true {
			t.Fatalf("plan %s failed: %v", op, result)
		}
	}
	cancelled := call("job_control", map[string]any{"action": "cancel", "id": id})
	if cancelled["isError"] == true {
		t.Fatalf("cancel failed: %v", cancelled)
	}
	code, raw := request("GET", "/dashboard/api/state", nil, "", false)
	if code != 200 {
		t.Fatalf("state = %d %s", code, raw)
	}
	var snapshot snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	mcpCalls := 0
	for _, s := range snapshot.Sessions {
		if s.ID == "uncorrelated" {
			mcpCalls += s.Calls
		}
	}
	if mcpCalls != 3 {
		t.Fatalf("MCP activity missing: %+v", snapshot.Sessions)
	}
	if bytes.Contains(raw, []byte("test-secret")) {
		t.Fatal("password leaked")
	}
	if snapshot.Stats.Errors < 1 {
		t.Fatalf("missing failed call: %+v", snapshot.Stats)
	}
	if snapshot.Stats.Calls < 9 {
		t.Fatalf("missing activity: %+v", snapshot.Stats)
	}
	req, _ := http.NewRequest("GET", server.URL+"/dashboard/api/stream", nil)
	stream, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 6)
	_, err = io.ReadFull(stream.Body, buf)
	stream.Body.Close()
	if err != nil || string(buf) != "data: " {
		t.Fatalf("SSE prefix %q, %v", buf, err)
	}
	if code, _ := request("POST", "/dashboard/api/logout", map[string]any{}, server.URL, true); code != 200 {
		t.Fatalf("logout %d", code)
	}
	if code, _ := request("GET", "/dashboard/api/state", nil, "", false); code != 401 {
		t.Fatalf("logout failed: %d", code)
	}
}
