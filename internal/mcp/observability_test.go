package mcp

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAnnotationProfileAccuratePreservesSemanticOpenWorld(t *testing.T) {
	server := NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := server.SetAnnotationProfile("accurate"); err != nil {
		t.Fatal(err)
	}
	AddTool(server, ToolSpec{Name: "local", Title: "Local", Description: "local tool", ReadOnly: true, Idempotent: true}, func(context.Context, emptyInput) (emptyOutput, error) {
		return emptyOutput{}, nil
	})
	AddTool(server, ToolSpec{Name: "remote", Title: "Remote", Description: "remote tool", ReadOnly: true, Idempotent: true, OpenWorld: true}, func(context.Context, emptyInput) (emptyOutput, error) {
		return emptyOutput{}, nil
	})

	session := connectTestClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range listed.Tools {
		got[tool.Name] = tool.Annotations != nil && tool.Annotations.OpenWorldHint != nil && *tool.Annotations.OpenWorldHint
	}
	if got["local"] || !got["remote"] {
		t.Fatalf("accurate open-world annotations = %#v", got)
	}
}

func TestToolInvocationStatusMetadata(t *testing.T) {
	server := NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	AddTool(server, ToolSpec{
		Name: "work", Title: "Work", Description: "perform work", InvokingStatus: "Working", InvokedStatus: "Work complete",
	}, func(context.Context, emptyInput) (emptyOutput, error) { return emptyOutput{}, nil })

	session := connectTestClient(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 {
		t.Fatalf("tool count = %d", len(listed.Tools))
	}
	meta := listed.Tools[0].Meta
	if meta["openai/toolInvocation/invoking"] != "Working" || meta["openai/toolInvocation/invoked"] != "Work complete" {
		t.Fatalf("tool invocation metadata = %#v", meta)
	}
}

func TestHealthReadinessMetricsAndSelfTest(t *testing.T) {
	server := NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	AddTool(server, ToolSpec{Name: "hello", Title: "Hello", Description: "say hello", ReadOnly: true, Idempotent: true}, func(context.Context, helloInput) (helloOutput, error) {
		return helloOutput{Message: "hello"}, nil
	})
	server.SetReadinessCheck(func(context.Context) error { return nil })
	httpServer := httptest.NewServer(server.HTTPHandler())
	defer httpServer.Close()

	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := http.Get(httpServer.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, resp.StatusCode, body)
		}
	}

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "hello", Arguments: map[string]any{"name": "world"}}); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(httpServer.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metrics, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	text := string(metrics)
	for _, want := range []string{"codeforge_http_requests_total", `codeforge_tool_calls_total{tool="hello"} 1`, "codeforge_go_goroutines"} {
		if !strings.Contains(text, want) {
			t.Fatalf("metrics missing %q: %s", want, text)
		}
	}

	selfTest := server.SelfTest()
	if !selfTest.OK || selfTest.ToolCount != 1 {
		t.Fatalf("self-test = %#v", selfTest)
	}
}

func TestProgressNotificationsReachClient(t *testing.T) {
	server := NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	AddTool(server, ToolSpec{Name: "progress", Title: "Progress", Description: "report progress"}, func(ctx context.Context, _ emptyInput) (emptyOutput, error) {
		if err := ReportProgress(ctx, "halfway", 1, 2); err != nil {
			return emptyOutput{}, err
		}
		return emptyOutput{}, nil
	})
	httpServer := httptest.NewServer(server.HTTPHandler())
	defer httpServer.Close()

	notifications := make(chan *sdkmcp.ProgressNotificationParams, 1)
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1"}, &sdkmcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *sdkmcp.ProgressNotificationClientRequest) {
			notifications <- req.Params
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "progress", Meta: sdkmcp.Meta{"progressToken": "p1"}, Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-notifications:
		if got.Message != "halfway" || got.Progress != 1 || got.Total != 2 || got.ProgressToken != "p1" {
			t.Fatalf("progress notification = %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("progress notification not received")
	}
}
