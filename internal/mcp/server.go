package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type Server struct {
	sdk     *sdkmcp.Server
	logger  *slog.Logger
	callSeq atomic.Uint64
	apiKey  string

	mu    sync.RWMutex
	tools map[string]struct{}
}

type minimumLevelHandler struct {
	slog.Handler
	level slog.Level
}

func (h minimumLevelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.level && h.Handler.Enabled(ctx, level)
}

func (h minimumLevelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return minimumLevelHandler{Handler: h.Handler.WithAttrs(attrs), level: h.level}
}

func (h minimumLevelHandler) WithGroup(name string) slog.Handler {
	return minimumLevelHandler{Handler: h.Handler.WithGroup(name), level: h.level}
}

func (s *Server) SetAPIKey(apiKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiKey = strings.TrimSpace(apiKey)
}

type ToolSpec struct {
	Name                  string
	Title                 string
	Description           string
	ReadOnly              bool
	Destructive           bool
	Idempotent            bool
	OpenWorld             bool
	InputSchema           any
	OutputSchema          any
	InputSchemaTransform  func(*jsonschema.Schema)
	OutputSchemaTransform func(*jsonschema.Schema)
}

func NewServer(name, version, instructions string, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	sdkLogger := slog.New(minimumLevelHandler{Handler: logger.Handler(), level: slog.LevelError})
	return &Server{
		logger: logger,
		sdk: sdkmcp.NewServer(
			&sdkmcp.Implementation{Name: name, Version: version},
			&sdkmcp.ServerOptions{Instructions: instructions, Logger: sdkLogger},
		),
		tools: make(map[string]struct{}),
	}
}

func AddTool[In, Out any](s *Server, spec ToolSpec, handler func(context.Context, In) (Out, error)) {
	addTool(s, spec, func(ctx context.Context, input In) (*sdkmcp.CallToolResult, Out, error) {
		output, err := handler(ctx, input)
		return nil, output, err
	})
}

func AddContentTool[In, Out any](s *Server, spec ToolSpec, handler func(context.Context, In) (*sdkmcp.CallToolResult, Out, error)) {
	addTool(s, spec, handler)
}

func addTool[In, Out any](s *Server, spec ToolSpec, handler func(context.Context, In) (*sdkmcp.CallToolResult, Out, error)) {
	if spec.Name == "" {
		panic("empty MCP tool name")
	}
	if handler == nil {
		panic("nil MCP tool handler: " + spec.Name)
	}
	s.mu.RLock()
	_, exists := s.tools[spec.Name]
	s.mu.RUnlock()
	if exists {
		panic("duplicate MCP tool: " + spec.Name)
	}

	openWorld := spec.OpenWorld
	destructive := spec.Destructive
	inputSchema := spec.InputSchema
	if inputSchema == nil && spec.InputSchemaTransform != nil {
		inferred, err := jsonschema.For[In](nil)
		if err != nil {
			panic("infer MCP input schema for " + spec.Name + ": " + err.Error())
		}
		spec.InputSchemaTransform(inferred)
		inputSchema = inferred
	}
	outputSchema := spec.OutputSchema
	if outputSchema == nil && spec.OutputSchemaTransform != nil {
		inferred, err := jsonschema.For[Out](nil)
		if err != nil {
			panic("infer MCP output schema for " + spec.Name + ": " + err.Error())
		}
		spec.OutputSchemaTransform(inferred)
		outputSchema = inferred
	}
	tool := &sdkmcp.Tool{
		Name:         spec.Name,
		Title:        spec.Title,
		Description:  spec.Description,
		InputSchema:  inputSchema,
		OutputSchema: outputSchema,
		Annotations: &sdkmcp.ToolAnnotations{
			Title:           spec.Title,
			ReadOnlyHint:    spec.ReadOnly,
			DestructiveHint: &destructive,
			IdempotentHint:  spec.Idempotent,
			OpenWorldHint:   &openWorld,
		},
	}

	sdkmcp.AddTool(s.sdk, tool, func(ctx context.Context, _ *sdkmcp.CallToolRequest, input In) (*sdkmcp.CallToolResult, Out, error) {
		var result *sdkmcp.CallToolResult
		var handlerOutput Out
		output, err := logToolCall(ctx, s, spec.Name, "mcp", input, -1, func() (Out, error) {
			var err error
			result, handlerOutput, err = handler(ctx, input)
			return handlerOutput, err
		})
		return result, output, actionableToolError(spec.Name, err)
	})

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tools[spec.Name]; exists {
		panic("duplicate MCP tool: " + spec.Name)
	}
	s.tools[spec.Name] = struct{}{}
}

func actionableToolError(tool string, err error) error {
	if err == nil {
		return nil
	}
	message := strings.ToLower(err.Error())
	next := "Review the tool description and arguments, then retry with corrected input."
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(message, "timed out"):
		next = "Retry with a narrower operation or a larger supported timeout; use job polling for retained commands."
	case errors.Is(err, context.Canceled):
		next = "Confirm the request is still needed, then retry the operation."
	case strings.Contains(message, "stale") || strings.Contains(message, "snapshot") || strings.Contains(message, "line hash"):
		next = "Read the file again in hashline mode and retry using the new snapshot and line hashes."
	case strings.Contains(message, "plan mode"):
		next = "Call plan with op=approve and then op=build before retrying this mutation."
	case strings.Contains(message, "not found") || strings.Contains(message, "no such file"):
		next = "Use find for paths or search for symbols, then retry with an existing target."
	case strings.Contains(message, "required"):
		next = "Supply the required field described by the tool input schema and retry."
	case strings.Contains(message, "escapes workspace") || strings.Contains(message, "outside workspace"):
		next = "Use a path inside the configured workspace, or use a read-only tool for external inspection."
	case strings.Contains(message, "executable is required") || strings.Contains(message, "unavailable"):
		next = "Install or configure the reported external tool, or use the documented fallback tool."
	}
	return fmt.Errorf("%s failed: %w Next action: %s", tool, err, next)
}

func logToolCall[Out any](ctx context.Context, s *Server, name, transport string, input any, inputBytes int, call func() (Out, error)) (Out, error) {
	callID := s.callSeq.Add(1)
	attrs := []any{
		"call_id", callID,
		"tool", name,
		"transport", transport,
	}
	if inputBytes >= 0 {
		attrs = append(attrs, "input_bytes", inputBytes)
	}
	attrs = append(attrs, toolInputAttrs(input)...)
	s.logger.InfoContext(ctx, "tool call start", attrs...)
	start := time.Now()
	output, err := call()
	duration := time.Since(start)
	endAttrs := []any{
		"call_id", callID,
		"tool", name,
		"transport", transport,
		"duration_ms", duration.Milliseconds(),
	}
	if size, ok := jsonSize(output); ok && err == nil {
		endAttrs = append(endAttrs, "output_bytes", size)
	}
	if err != nil {
		endAttrs = append(endAttrs, "status", "error", "error", err.Error())
		s.logger.WarnContext(ctx, "tool call end", endAttrs...)
		return output, err
	}
	endAttrs = append(endAttrs, "status", "ok")
	s.logger.InfoContext(ctx, "tool call end", endAttrs...)
	return output, nil
}

func toolInputAttrs(input any) []any {
	data, err := json.Marshal(input)
	if err != nil || len(data) == 0 || string(data) == "{}" || string(data) == "null" {
		return nil
	}
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil || len(object) == 0 {
		return []any{"input_bytes", len(data)}
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	attrs := []any{"input_keys", keys}
	for _, key := range []string{"cwd", "action", "op", "path", "file", "phase"} {
		if value, ok := object[key].(string); ok && strings.TrimSpace(value) != "" {
			attrs = append(attrs, "input_"+key, truncateLogValue(value, 200))
		}
	}
	return attrs
}

func jsonSize(value any) (int, bool) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, false
	}
	return len(data), true
}

func truncateLogValue(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "..."
}

func (s *Server) RunHTTP(ctx context.Context, addr string, handlers ...http.Handler) error {
	handler := s.HTTPHandler()
	if len(handlers) > 0 && handlers[0] != nil {
		handler = handlers[0]
	}
	srv := &http.Server{Addr: addr, Handler: handler}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	return srv.ListenAndServe()
}

func (s *Server) HTTPHandler() http.Handler {
	mcpHandler := sdkmcp.NewStreamableHTTPHandler(
		func(_ *http.Request) *sdkmcp.Server { return s.sdk },
		&sdkmcp.StreamableHTTPOptions{DisableLocalhostProtection: true},
	)
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpHandler)
	mux.Handle("/mcp/", mcpHandler)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, "CodeForge\n\nMCP: /mcp\n")
			return
		}
		http.NotFound(w, r)
	})
	return s.requireAPIKey(mux)
}

func (s *Server) SDK() *sdkmcp.Server { return s.sdk }

func (s *Server) requireAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		apiKey := s.apiKey
		s.mu.RUnlock()
		if apiKey == "" || validAPIKey(r, apiKey) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="codeforge"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}

func validAPIKey(r *http.Request, apiKey string) bool {
	provided := strings.TrimSpace(r.Header.Get("X-API-Key"))
	if provided == "" {
		provided = bearerToken(r.Header.Get("Authorization"))
	}
	return provided != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(apiKey)) == 1
}

func bearerToken(header string) string {
	if len(header) < len("Bearer ") || !strings.EqualFold(header[:len("Bearer ")], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(header[len("Bearer "):])
}
