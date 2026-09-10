package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	codeforgemcp "github.com/divyam234/codeforge/internal/mcp"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCamofoxCreateTabUsesOpenAPISchema(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/tabs" {
			t.Fatalf("request = %s %s, want POST /tabs", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("Authorization = %q, want bearer token", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["userId"] != "agent" || body["sessionKey"] != "task" || body["url"] != "https://example.com" || body["trace"] != true {
			t.Fatalf("body = %#v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tabId":"tab-1","url":"https://example.com"}`))
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	client.apiKey = "secret"
	output, err := client.createTab(context.Background(), CamofoxCreateTabInput{URL: "https://example.com", Trace: true})
	if err != nil {
		t.Fatal(err)
	}
	if output.TabID != "tab-1" {
		t.Fatalf("tabId = %q, want tab-1", output.TabID)
	}
}

func TestCamofoxSnapshotUsesOpenAPIQueryAndPreservesOutput(t *testing.T) {
	t.Parallel()

	image := []byte("png bytes")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab-1/snapshot" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		want := map[string]string{"userId": "agent", "includeScreenshot": "true", "offset": "42", "format": "json"}
		for key, value := range want {
			if got := r.URL.Query().Get(key); got != value {
				t.Fatalf("%s = %q, want %q", key, got, value)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"url": "https://example.com", "snapshot": "button e1 Submit", "refsCount": 1,
			"truncated": false, "totalChars": 16, "hasMore": false, "nextOffset": 0,
			"screenshot": map[string]any{"data": base64.StdEncoding.EncodeToString(image), "mimeType": "image/png"},
		})
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	result, output, err := client.snapshot(context.Background(), CamofoxSnapshotInput{
		CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, Format: "json", Offset: 42, IncludeScreenshot: "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	if output.URL != "https://example.com" || output.RefsCount != 1 || output.TotalChars != 16 {
		t.Fatalf("snapshot output = %#v", output)
	}
	if len(result.Content) != 1 {
		t.Fatalf("content count = %d, want 1", len(result.Content))
	}
	content, ok := result.Content[0].(*sdkmcp.ImageContent)
	if !ok || string(content.Data) != string(image) || content.MIMEType != "image/png" {
		t.Fatalf("image content = %#v", result.Content[0])
	}
}

func TestCamofoxTypeUsesClearAndSubmit(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab-1/type" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["clear"] != true || body["submit"] != true || body["text"] != "hello" || body["userId"] != "agent" {
			t.Fatalf("body = %#v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	_, err := client.typeText(context.Background(), CamofoxTypeInput{
		CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, Text: "hello", Clear: true, Submit: true,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCamofoxScreenshotDecodesOpenAPIJSON(t *testing.T) {
	t.Parallel()

	image := []byte("png bytes")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab-1/screenshot" || r.URL.Query().Get("userId") != "agent" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"screenshot": map[string]any{"data": base64.StdEncoding.EncodeToString(image), "mimeType": "image/png"},
		})
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	result, output, err := client.screenshot(context.Background(), CamofoxTabInput{TabID: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if output.Screenshot.Data == "" || len(result.Content) != 1 {
		t.Fatalf("output = %#v, content = %#v", output, result.Content)
	}
}

func TestCamofoxClickSupportsCoordinates(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		coordinates, ok := body["coordinates"].(map[string]any)
		if !ok || coordinates["x"] != float64(10) || coordinates["y"] != float64(20) || body["doubleClick"] != true {
			t.Fatalf("body = %#v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	_, err := client.click(context.Background(), CamofoxClickInput{
		CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, DoubleClick: true,
		Coordinates: &CamofoxCoordinates{X: 10, Y: 20},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCamofoxHTTPErrorIncludesStatusAndBody(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "tab not found", http.StatusNotFound)
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	_, err := client.closeTab(context.Background(), CamofoxTabInput{TabID: "missing"})
	if err == nil || err.Error() != "CamoFox returned HTTP 404: tab not found" {
		t.Fatalf("error = %v", err)
	}
}

func TestNewCamofoxClientRejectsUnsupportedURL(t *testing.T) {
	t.Parallel()
	if _, err := NewCamofoxClient("file:///tmp/camofox", "", "", "", time.Second); err == nil {
		t.Fatal("expected unsupported URL error")
	}
}

func TestBrowserAdvertisedSchemasAreFocusedAndTyped(t *testing.T) {
	server := codeforgemcp.NewServer("test", "1", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	client := newTestCamofoxClient(t, "http://127.0.0.1:9377")
	(&Registry{Camofox: client}).registerCamofox(server)

	httpServer := httptest.NewServer(server.HTTPHandler())
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sdkClient := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "schema-test", Version: "1"}, nil)
	session, err := sdkClient.Connect(ctx, &sdkmcp.StreamableClientTransport{Endpoint: httpServer.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 13 {
		t.Fatalf("browser tool count = %d, want 13 focused tools", len(listed.Tools))
	}
	toolsByName := make(map[string]*sdkmcp.Tool, len(listed.Tools))
	for _, tool := range listed.Tools {
		if strings.HasPrefix(tool.Name, "camofox_") || tool.Name == "browser_metrics" {
			t.Fatalf("unexpected public tool name %q", tool.Name)
		}
		toolsByName[tool.Name] = tool
	}
	for _, name := range []string{
		"browser_status", "browser_control", "browser_tabs", "browser_navigate", "browser_snapshot",
		"browser_act", "browser_inspect", "browser_screenshot", "browser_evaluate", "browser_extract",
		"browser_import_cookies", "browser_close", "browser_trace",
	} {
		if toolsByName[name] == nil {
			t.Fatalf("missing browser tool %q", name)
		}
	}

	assertSchemaProperties(t, toolsByName["browser_control"].InputSchema, []string{"action"}, []string{"action"})
	assertSchemaValue(t, toolsByName["browser_control"].InputSchema, []string{"properties", "action", "enum"}, []any{"start", "stop"})
	assertSchemaProperties(t, toolsByName["browser_tabs"].InputSchema, []string{"action", "sessionKey", "listItemId", "url", "trace"}, []string{"action"})
	assertSchemaValue(t, toolsByName["browser_navigate"].InputSchema, []string{"properties", "action", "enum"}, []any{"goto", "back", "forward", "refresh"})
	assertSchemaValue(t, toolsByName["browser_act"].InputSchema, []string{"properties", "action", "enum"}, []any{"wait", "click", "type", "press", "scroll"})
	assertSchemaValue(t, toolsByName["browser_inspect"].InputSchema, []string{"properties", "kind", "enum"}, []any{"links", "images", "downloads", "stats"})
	assertSchemaProperties(t, toolsByName["browser_snapshot"].OutputSchema, []string{"status", "summary", "warnings", "truncated", "result"}, []string{"status", "result"})
	assertSchemaPropertiesAt(t, toolsByName["browser_snapshot"].OutputSchema, []string{"properties", "result"}, []string{"url", "snapshot", "refsCount", "truncated", "totalChars", "hasMore", "nextOffset"}, nil)
	assertSchemaPropertiesAt(t, toolsByName["browser_screenshot"].OutputSchema, []string{"properties", "result"}, []string{"screenshot"}, nil)
	assertSchemaProperties(t, toolsByName["browser_import_cookies"].InputSchema, []string{"cookies"}, []string{"cookies"})
	assertSchemaValue(t, toolsByName["browser_snapshot"].InputSchema, []string{"properties", "format", "enum"}, []any{"text", "json"})
	assertSchemaValue(t, toolsByName["browser_snapshot"].InputSchema, []string{"properties", "includeScreenshot", "enum"}, []any{"true", "false"})
	assertSchemaValue(t, toolsByName["browser_import_cookies"].InputSchema, []string{"properties", "cookies", "maxItems"}, float64(500))
}

func assertSchemaValue(t *testing.T, schema any, path []string, want any) {
	t.Helper()
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	for _, key := range path {
		object, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("schema path %v is not an object in %s", path, raw)
		}
		value = object[key]
	}
	got, _ := json.Marshal(value)
	expected, _ := json.Marshal(want)
	if string(got) != string(expected) {
		t.Fatalf("schema path %v = %s, want %s; schema=%s", path, got, expected, raw)
	}
}

func assertSchemaProperties(t *testing.T, schema any, wantProperties, wantRequired []string) {
	t.Helper()
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	properties, _ := decoded["properties"].(map[string]any)
	if len(properties) != len(wantProperties) {
		t.Fatalf("schema properties = %v, want exactly %v; schema=%s", mapKeys(properties), wantProperties, raw)
	}
	for _, name := range wantProperties {
		if _, ok := properties[name]; !ok {
			t.Fatalf("schema missing property %q: %s", name, raw)
		}
	}
	requiredValues, _ := decoded["required"].([]any)
	required := make(map[string]bool, len(requiredValues))
	for _, value := range requiredValues {
		if name, ok := value.(string); ok {
			required[name] = true
		}
	}
	if len(required) != len(wantRequired) {
		t.Fatalf("schema required = %v, want %v; schema=%s", mapKeysBool(required), wantRequired, raw)
	}
	for _, name := range wantRequired {
		if !required[name] {
			t.Fatalf("schema missing required field %q: %s", name, raw)
		}
	}
}

func assertSchemaPropertiesAt(t *testing.T, schema any, path, wantProperties, wantRequired []string) {
	t.Helper()
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	for _, key := range path {
		object, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("schema path %v is not an object in %s", path, raw)
		}
		value = object[key]
	}
	decoded, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("schema path %v is not an object in %s", path, raw)
	}
	properties, _ := decoded["properties"].(map[string]any)
	if len(properties) != len(wantProperties) {
		t.Fatalf("schema properties at %v = %v, want exactly %v; schema=%s", path, mapKeys(properties), wantProperties, raw)
	}
	for _, name := range wantProperties {
		if _, ok := properties[name]; !ok {
			t.Fatalf("schema at %v missing property %q: %s", path, name, raw)
		}
	}
	requiredValues, _ := decoded["required"].([]any)
	required := make(map[string]bool, len(requiredValues))
	for _, item := range requiredValues {
		if name, ok := item.(string); ok {
			required[name] = true
		}
	}
	if len(required) != len(wantRequired) {
		t.Fatalf("schema required at %v = %v, want %v; schema=%s", path, mapKeysBool(required), wantRequired, raw)
	}
	for _, name := range wantRequired {
		if !required[name] {
			t.Fatalf("schema at %v missing required field %q: %s", path, name, raw)
		}
	}
}

func mapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func mapKeysBool(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func newTestCamofoxClient(t *testing.T, rawURL string) *CamofoxClient {
	t.Helper()
	client, err := NewCamofoxClient(rawURL, "", "agent", "task", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return client
}
