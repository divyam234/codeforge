package mcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type helloInput struct {
	Name string `json:"name" jsonschema:"name to greet"`
}

type helloOutput struct {
	Message string `json:"message" jsonschema:"generated greeting"`
}

type emptyInput struct{}
type emptyOutput struct{}

func testServer() *Server {
	server := NewServer("test", "1", "instructions", slog.New(slog.NewTextHandler(io.Discard, nil)))
	AddTool(server, ToolSpec{Name: "hello", Title: "Hello", Description: "hello", ReadOnly: true, Idempotent: true}, func(_ context.Context, in helloInput) (helloOutput, error) {
		return helloOutput{Message: "hello " + in.Name}, nil
	})
	AddTool(server, ToolSpec{Name: "fail", Description: "fail"}, func(context.Context, emptyInput) (emptyOutput, error) {
		return emptyOutput{}, errors.New("tool failed")
	})
	return server
}

func connectTestClient(t *testing.T, server *Server) *sdkmcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	httpServer := httptest.NewServer(server.HTTPHandler())

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		httpServer.Close()
		cancel()
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		httpServer.Close()
		cancel()
	})
	return session
}

func TestTypedToolExposesInputAndOutputSchemas(t *testing.T) {
	session := connectTestClient(t, testServer())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var hello *sdkmcp.Tool
	for _, tool := range listed.Tools {
		if tool.Name == "hello" {
			hello = tool
		}
	}
	if hello == nil || hello.InputSchema == nil || hello.OutputSchema == nil {
		t.Fatalf("typed schemas missing: %#v", hello)
	}
	if hello.Annotations == nil || !hello.Annotations.ReadOnlyHint {
		t.Fatalf("annotations missing: %#v", hello)
	}

	result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "hello", Arguments: map[string]any{"name": "world"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %#v", result)
	}
	content, ok := result.StructuredContent.(map[string]any)
	if !ok || content["status"] != "ok" || content["summary"] != "Hello completed" {
		t.Fatalf("unexpected structured envelope: %#v", result.StructuredContent)
	}
	payload, ok := content["result"].(map[string]any)
	if !ok || payload["message"] != "hello world" {
		t.Fatalf("unexpected structured result payload: %#v", content["result"])
	}
}

func TestTypedToolErrorIsVisibleToModel(t *testing.T) {
	session := connectTestClient(t, testServer())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "fail", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("tool failure became protocol failure: %v", err)
	}
	if !result.IsError || len(result.Content) != 1 {
		t.Fatalf("unexpected error result: %#v", result)
	}
	text, ok := result.Content[0].(*sdkmcp.TextContent)
	if !ok || !strings.Contains(text.Text, "Next action:") {
		t.Fatalf("tool error lacks recovery guidance: %#v", result.Content)
	}
}

func TestSDKLifecycleInfoLogsAreSuppressed(t *testing.T) {
	var logs bytes.Buffer
	server := NewServer("test", "1", "instructions", slog.New(slog.NewJSONHandler(&logs, nil)))

	session := connectTestClient(t, server)
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(logs.String(), "server connecting") || strings.Contains(logs.String(), "session initialized") {
		t.Fatalf("SDK lifecycle logs were not suppressed: %s", logs.String())
	}
}

func TestServerDoesNotAdvertiseDeprecatedLoggingCapability(t *testing.T) {
	session := connectTestClient(t, testServer())
	init := session.InitializeResult()
	if init == nil || init.Capabilities == nil {
		t.Fatalf("missing initialize capabilities: %#v", init)
	}
	if init.Capabilities.Logging != nil {
		t.Fatalf("deprecated logging capability advertised: %#v", init.Capabilities.Logging)
	}
}

func TestHTTPHandlerNegotiatesLatestStatelessProtocol(t *testing.T) {
	session := connectTestClient(t, testServer())
	init := session.InitializeResult()
	if init == nil {
		t.Fatal("missing discovery result")
	}
	if init.ProtocolVersion != LatestProtocolVersion {
		t.Fatalf("protocol version = %q, want %q", init.ProtocolVersion, LatestProtocolVersion)
	}
}

func TestRegistrationClosesAfterHTTPHandler(t *testing.T) {
	server := NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	_ = server.HTTPHandler()

	if err := AddSkill(server, Skill{
		URI:         "skill://codeforge/late/SKILL.md",
		Frontmatter: map[string]any{"name": "late", "description": "late skill"},
		Files:       []SkillFile{{URI: "skill://codeforge/late/SKILL.md", MIMEType: "text/markdown", Content: []byte("late")}},
	}); err == nil || !strings.Contains(err.Error(), "registration is closed") {
		t.Fatalf("late skill registration error = %v", err)
	}

	defer func() {
		if got := recover(); got == nil || !strings.Contains(got.(string), "registration is closed") {
			t.Fatalf("late tool registration panic = %#v", got)
		}
	}()
	AddTool(server, ToolSpec{Name: "late"}, func(context.Context, emptyInput) (emptyOutput, error) { return emptyOutput{}, nil })
}

func TestDuplicateToolPanics(t *testing.T) {
	server := NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	spec := ToolSpec{Name: "same"}
	AddTool(server, spec, func(context.Context, emptyInput) (emptyOutput, error) { return emptyOutput{}, nil })
	defer func() {
		if recover() == nil {
			t.Fatal("expected duplicate tool panic")
		}
	}()
	AddTool(server, spec, func(context.Context, emptyInput) (emptyOutput, error) { return emptyOutput{}, nil })
}

func TestHTTPHandlerExposesOnlyMCP(t *testing.T) {
	server := testServer()
	for _, path := range []string{"/openapi.json", "/tools/hello"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		server.HTTPHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, body = %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestHTTPHandlerAllowsPublicHostThroughLocalReverseProxy(t *testing.T) {
	server := testServer()
	req := httptest.NewRequest(http.MethodPost, "https://mcp.example.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"proxy-test","version":"1"}}}`))
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8080}))
	rec := httptest.NewRecorder()
	server.HTTPHandler("https://mcp.example.com").ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("reverse-proxy request rejected: %s", rec.Body.String())
	}
}

func TestHTTPHandlerRequiresAPIKeyWhenConfigured(t *testing.T) {
	server := testServer()
	server.SetAPIKey("secret")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	server.HTTPHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status without key = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	server.HTTPHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status with bearer key = %d, body = %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "secret")
	rec = httptest.NewRecorder()
	server.HTTPHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status with x-api-key = %d, body = %s", rec.Code, rec.Body.String())
	}
}
