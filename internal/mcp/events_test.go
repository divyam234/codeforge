package mcp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/storage"
	"github.com/panyam/mcpkit/core"
	"github.com/panyam/mcpkit/experimental/ext/events"
)

func TestJobEventsWebhookLifecycle(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	db, err := storage.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := db.Webhooks(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	secret := bytes.Repeat([]byte{7}, 32)
	signingSecret := "whsec_" + base64.StdEncoding.EncodeToString(secret)
	type delivery struct {
		Event events.Event
		SubID string
	}
	delivered := make(chan delivery, 8)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		id := r.Header.Get("webhook-id")
		ts := r.Header.Get("webhook-timestamp")
		subID := r.Header.Get("X-MCP-Subscription-Id")
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(id + "." + ts + "."))
		mac.Write(raw)
		if id == "" || ts == "" || subID == "" || r.Header.Get("webhook-signature") != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
			t.Error("invalid Standard Webhooks headers or signature")
			w.WriteHeader(400)
			return
		}
		var challenge struct {
			Type      string
			Challenge string
		}
		if err := json.Unmarshal(raw, &challenge); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if challenge.Type == "verification" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": challenge.Challenge})
			return
		}
		var ev events.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if ev.EventID != id {
			t.Error("event ID must match signed webhook ID")
		}
		delivered <- delivery{ev, subID}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	// Loopback and plaintext are enabled for this test receiver only.
	reg := events.NewWebhookRegistry(events.WithWebhookStore(store), events.WithWebhookAllowPrivateNetworks(true), events.WithUnsafeWebhookAllowPlaintextCallbacks())
	s := testServer()
	s.SetAPIKey("test-key")
	if err := s.registerJobEvents(root, reg); err != nil {
		t.Fatal(err)
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	manager := process.NewManager(root, "unrestricted", nil, shell, 2, 4096, 5*time.Second, "inherit", nil)
	type runInput struct {
		Command string `json:"command"`
		YieldMS int    `json:"yield_ms"`
	}
	AddTool(s, ToolSpec{Name: "run", Title: "Run", Description: "Test retained command"}, func(ctx context.Context, in runInput) (process.RunResult, error) {
		return manager.Run(process.StartRequest{Command: in.Command, OnFinish: s.JobCompletionCallback(ctx)}, time.Duration(in.YieldMS)*time.Millisecond)
	})
	handler := s.HTTPHandler()
	rpc := func(method string, params any, key string) map[string]any {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if method == "server/discover" {
			req.Header.Set("MCP-Protocol-Version", LatestProtocolVersion)
			req.Header.Set("Mcp-Method", method)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s HTTP status %d: %s", method, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s invalid response: %v", method, err)
		}
		if out["error"] != nil {
			t.Fatalf("%s error: %v", method, out["error"])
		}
		result, ok := out["result"].(map[string]any)
		if !ok {
			t.Fatalf("%s missing result", method)
		}
		return result
	}
	init := rpc("initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "test", "version": "1"}}, "test-key")
	discovery := rpc("server/discover", map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": LatestProtocolVersion, "io.modelcontextprotocol/clientCapabilities": map[string]any{}}}, "test-key")
	for method, result := range map[string]map[string]any{"initialize": init, "server/discover": discovery} {
		caps, _ := result["capabilities"].(map[string]any)
		extensions, _ := caps["extensions"].(map[string]any)
		if extensions["io.modelcontextprotocol/events"] == nil || caps["events"] != nil {
			t.Fatalf("%s advertised unexpected events capabilities: %v", method, caps)
		}
	}
	list := rpc("events/list", map[string]any{}, "test-key")
	if !bytes.Contains(mustJSON(t, list), []byte(JobFinishedEvent)) {
		t.Fatalf("missing event definition: %v", list)
	}

	params := map[string]any{"name": JobFinishedEvent, "arguments": map[string]any{"cwd": "."}, "delivery": map[string]any{"mode": "webhook", "url": receiver.URL, "secret": signingSecret}, "cursor": nil}
	sub := rpc("events/subscribe", params, "test-key")
	subID, ok := sub["id"].(string)
	if !ok || subID == "" {
		t.Fatalf("invalid subscription response: %v", sub)
	}
	refresh := rpc("events/subscribe", params, "test-key")
	if refresh["id"] != subID {
		t.Fatal("subscription refresh changed identity")
	}

	// Wrong workspace and wrong principal must not receive a webhook.
	wrong := s.JobCompletionCallback(core.WithStatelessClaims(context.Background(), &core.Claims{Subject: "other"}))
	wrong(process.JobCompletion{SessionID: "other", CWD: ".", Status: "failed"})
	owner := s.JobCompletionCallback(core.WithStatelessClaims(context.Background(), &core.Claims{Subject: "api-key"}))
	owner(process.JobCompletion{SessionID: "wrong-cwd", CWD: "other", Status: "failed"})

	// A foreground result needs no wake-up; promoted jobs do.
	rpc("tools/call", map[string]any{"name": "run", "arguments": map[string]any{"command": "true", "yield_ms": 1000}}, "test-key")
	out := rpc("tools/call", map[string]any{"name": "run", "arguments": map[string]any{"command": "sleep 0.1; exit 7", "yield_ms": 5}}, "test-key")
	result := out["structuredContent"].(map[string]any)["result"].(map[string]any)
	if result["mode"] != "background" {
		t.Fatalf("expected background result, got %v", result)
	}
	select {
	case got := <-delivered:
		var job process.JobCompletion
		if err := json.Unmarshal(got.Event.Data, &job); err != nil {
			t.Fatal(err)
		}
		if got.SubID != subID || got.Event.Name != JobFinishedEvent || got.Event.Cursor != nil || got.Event.Meta != nil || job.SessionID != result["session_id"] || job.Status != "failed" || job.ExitCode == nil || *job.ExitCode != 7 {
			t.Fatalf("unexpected completion event: %+v, %+v", got.Event, job)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("background job did not trigger webhook")
	}

	// The persisted subscription remains available to a newly opened store.
	reopened, err := storage.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	persisted, err := reopened.Webhooks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	targets, err := persisted.ListWebhooks(context.Background(), events.ListWebhooksRequest{})
	if err != nil || len(targets.Targets) != 1 || targets.Targets[0].ID != subID || targets.Targets[0].VerifiedAt == nil {
		t.Fatalf("subscription not persisted: count=%d err=%v", len(targets.Targets), err)
	}

	rpc("events/unsubscribe", map[string]any{"name": JobFinishedEvent, "arguments": map[string]any{"cwd": "."}, "delivery": map[string]any{"url": receiver.URL}}, "test-key")
	owner(process.JobCompletion{SessionID: "unsubscribed", CWD: ".", Status: "succeeded"})
	select {
	case got := <-delivered:
		t.Fatalf("unexpected extra webhook: %s", got.Event.EventID)
	case <-time.After(250 * time.Millisecond):
	}
	count, err := persisted.CountWebhooks(context.Background(), events.CountWebhooksRequest{})
	if err != nil || count.Count != 0 {
		t.Fatalf("unsubscribe was not persisted: %v %v", count, err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestJobEventsRejectUnauthenticatedSubscription(t *testing.T) {
	s := testServer()
	if err := s.RegisterJobEvents(filepath.Clean(t.TempDir()), events.NewInMemoryWebhookStore()); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"events/subscribe","params":{"name":"job.finished","arguments":{"cwd":"."},"delivery":{"mode":"webhook","url":"https://example.com/callback","secret":"whsec_BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc="},"cursor":null}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	s.HTTPHandler().ServeHTTP(rec, req)
	var result struct{ Error *struct{ Code int } }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Error == nil || result.Error.Code != -32024 {
		t.Fatalf("expected forbidden subscription: %d %s", rec.Code, rec.Body.String())
	}
}
