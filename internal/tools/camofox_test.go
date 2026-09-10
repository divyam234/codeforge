package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestCamofoxTypeUsesJoIncModeDelayAndSubmit(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab-1/type" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["mode"] != "keyboard" || body["delay"] != float64(25) || body["submit"] != true || body["pressEnter"] != true || body["text"] != "hello" || body["userId"] != "agent" {
			t.Fatalf("body = %#v", body)
		}
		if _, exists := body["clear"]; exists {
			t.Fatalf("legacy clear field must not be sent: %#v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	_, err := client.typeText(context.Background(), CamofoxTypeInput{
		CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, Text: "hello", Mode: "keyboard", Delay: 25, Submit: true, PressEnter: true,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCamofoxScreenshotDecodesOpenAPIJSON(t *testing.T) {
	t.Parallel()

	image := []byte("png bytes")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab-1/screenshot" || r.URL.Query().Get("userId") != "agent" || r.URL.Query().Get("fullPage") != "true" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"screenshot": map[string]any{"data": base64.StdEncoding.EncodeToString(image), "mimeType": "image/png"},
		})
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	result, output, err := client.screenshot(context.Background(), CamofoxScreenshotInput{CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, FullPage: true})
	if err != nil {
		t.Fatal(err)
	}
	if output.Screenshot.Data == "" || len(result.Content) != 1 {
		t.Fatalf("output = %#v, content = %#v", output, result.Content)
	}
}

func TestCamofoxClickUsesJoIncRefContract(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["ref"] != "e1" {
			t.Fatalf("body = %#v", body)
		}
		if _, exists := body["coordinates"]; exists {
			t.Fatalf("jo-inc canonical click does not accept coordinates: %#v", body)
		}
		if _, exists := body["doubleClick"]; exists {
			t.Fatalf("jo-inc canonical click handler ignores doubleClick; CodeForge routes double-click through /act: %#v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer server.Close()

	client := newTestCamofoxClient(t, server.URL)
	_, err := client.click(context.Background(), CamofoxClickInput{
		CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, Ref: "e1",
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
	if _, err := NewCamofoxClient(CamofoxClientConfig{URL: "file:///tmp/camofox", Timeout: time.Second}); err == nil {
		t.Fatal("expected unsupported URL error")
	}
}

func TestCamofoxJoIncAuthKeysAreSeparated(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if got := r.Header.Get("Authorization"); got != "Bearer access-secret" {
				t.Fatalf("status Authorization = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/sessions/agent/cookies":
			if got := r.Header.Get("Authorization"); got != "Bearer api-secret" {
				t.Fatalf("cookie Authorization = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": "agent", "count": 1})
		case "/stop":
			if got := r.Header.Get("Authorization"); got != "Bearer access-secret" {
				t.Fatalf("stop Authorization = %q", got)
			}
			if got := r.Header.Get("X-Admin-Key"); got != "admin-secret" {
				t.Fatalf("X-Admin-Key = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "stopped": true})
		default:
			t.Fatalf("unexpected route %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewCamofoxClient(CamofoxClientConfig{URL: server.URL, AccessKey: "access-secret", APIKey: "api-secret", AdminKey: "admin-secret", UserID: "agent", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.status(context.Background(), NoInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.importCookies(context.Background(), CamofoxImportCookiesInput{Cookies: []CamofoxCookie{{Name: "sid", Value: "1", Domain: "example.com"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.stop(context.Background(), NoInput{}); err != nil {
		t.Fatal(err)
	}
}

func TestCamofoxJoIncExtendedRoutes(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tabs/tab-1/wait":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["waitForNetwork"] != false || body["dismissConsent"] != true {
				t.Fatalf("wait body = %#v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "ready": true})
		case "/tabs/tab-1/viewport":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "width": 1280, "height": 720})
		case "/tabs/tab-1/upload":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			paths, _ := body["path"].([]any)
			if len(paths) != 1 || paths[0] != "/uploads/a.txt" {
				t.Fatalf("upload body = %#v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "attached": []string{"/uploads/a.txt"}})
		case "/tabs/tab-1/links":
			if r.URL.Query().Get("limit") != "7" || r.URL.Query().Get("offset") != "3" || r.URL.Query().Get("userId") != "agent" {
				t.Fatalf("links query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"links": []any{map[string]any{"url": "https://example.com/a", "text": "A"}}, "pagination": map[string]any{"total": 10, "offset": 3, "limit": 7, "hasMore": false}})
		case "/tabs/tab-1/downloads":
			if r.URL.Query().Get("includeData") != "true" || r.URL.Query().Get("consume") != "true" || r.URL.Query().Get("maxBytes") != "1234" {
				t.Fatalf("downloads query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tabId": "tab-1", "downloads": []any{map[string]any{"id": "d1", "suggestedFilename": "a.txt", "bytes": 1, "dataBase64": "eA=="}}})
		case "/tabs/tab-1/images":
			if r.URL.Query().Get("includeData") != "true" || r.URL.Query().Get("limit") != "4" || r.URL.Query().Get("maxBytes") != "2048" {
				t.Fatalf("images query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tabId": "tab-1", "images": []any{map[string]any{"src": "https://example.com/a.png", "mimeType": "image/png", "bytes": 10, "dataUrl": "data:image/png;base64,eA=="}}})
		case "/act":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["targetId"] != "tab-1" || body["kind"] != "hover" || body["selector"] != "#x" {
				t.Fatalf("act body = %#v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/pressure/cleanup":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["dryRun"] != true || body["maxTabsToClose"] != float64(0) {
				t.Fatalf("pressure body = %#v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "dryRun": true})
		case "/metrics":
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			_, _ = w.Write([]byte("camofox_requests_total 1\n"))
		case "/sessions/agent/storage_state", "/vnc/status", "/youtube/transcript", "/openapi.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			t.Fatalf("unexpected route %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client := newTestCamofoxClient(t, server.URL)
	waitForNetwork := false
	if _, err := client.waitReady(context.Background(), CamofoxWaitInput{CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, WaitForNetwork: &waitForNetwork, DismissConsent: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.viewport(context.Background(), CamofoxViewportInput{CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, Width: 1280, Height: 720}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.upload(context.Background(), CamofoxUploadInput{CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, Paths: []string{"/uploads/a.txt"}}); err != nil {
		t.Fatal(err)
	}
	links, err := client.links(context.Background(), CamofoxLinksInput{CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, Limit: 7, Offset: 3})
	if err != nil || len(links.Links) != 1 || links.Links[0].URL == "" || links.Pagination.Total != 10 {
		t.Fatalf("links=%#v err=%v", links, err)
	}
	downloads, err := client.downloads(context.Background(), CamofoxDownloadsInput{CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, IncludeData: true, Consume: true, MaxBytes: 1234})
	if err != nil || len(downloads.Downloads) != 1 || downloads.Downloads[0].SuggestedFilename != "a.txt" {
		t.Fatalf("downloads=%#v err=%v", downloads, err)
	}
	images, err := client.images(context.Background(), CamofoxImagesInput{CamofoxTabInput: CamofoxTabInput{TabID: "tab-1"}, IncludeData: true, MaxBytes: 2048, Limit: 4})
	if err != nil || len(images.Images) != 1 || images.Images[0].MIMEType != "image/png" {
		t.Fatalf("images=%#v err=%v", images, err)
	}
	if _, err := client.legacyAct(context.Background(), "tab-1", "hover", CamofoxObject{"selector": "#x"}); err != nil {
		t.Fatal(err)
	}
	zero := 0
	if _, err := client.pressurePreview(context.Background(), CamofoxPressureInput{MaxTabsToClose: &zero}); err != nil {
		t.Fatal(err)
	}
	if metrics, err := client.metrics(context.Background(), NoInput{}); err != nil || !strings.Contains(metrics.Text, "camofox_requests_total") {
		t.Fatalf("metrics=%#v err=%v", metrics, err)
	}
	if _, err := client.exportStorageState(context.Background(), NoInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.resetStorageState(context.Background(), NoInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.vncStatus(context.Background(), NoInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.youtubeTranscript(context.Background(), CamofoxYouTubeTranscriptInput{URL: "https://youtu.be/test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.openAPI(context.Background(), NoInput{}); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserToolsExposeGroupedActionSchemas(t *testing.T) {
	client := newTestCamofoxClient(t, "http://127.0.0.1:9377")
	registry, _ := testRegistry(t)
	registry.Camofox = client
	session := connectRegistry(t, registry)
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]*sdkmcp.Tool{}
	for _, tool := range listed.Tools {
		tools[tool.Name] = tool
	}
	for _, name := range []string{"browser_read", "browser_action", "browser_admin"} {
		if tools[name] == nil {
			t.Fatalf("missing grouped browser tool %q", name)
		}
	}
	assertSchemaValue(t, tools["browser_read"].InputSchema, []string{"properties", "action", "enum"}, []any{"status", "openapi", "tabs", "snapshot", "screenshot", "links", "images", "downloads", "stats", "extract", "traces", "trace_download", "metrics", "pressure_preview", "storage_export", "vnc_status", "youtube_transcript"})
	assertSchemaValue(t, tools["browser_action"].InputSchema, []string{"properties", "action", "enum"}, []any{"start", "tab_create", "goto", "back", "forward", "refresh", "wait_ready", "wait_for", "click", "type", "press", "scroll", "hover", "scroll_into_view", "viewport", "upload", "evaluate", "import_cookies"})
	assertSchemaValue(t, tools["browser_admin"].InputSchema, []string{"properties", "action", "enum"}, []any{"stop", "downloads_consume", "close", "trace_delete", "pressure_cleanup", "storage_reset"})
	assertSchemaValue(t, tools["browser_action"].InputSchema, []string{"properties", "direction", "enum"}, []any{"up", "down", "left", "right"})
	assertSchemaValue(t, tools["browser_action"].InputSchema, []string{"properties", "cookies", "maxItems"}, float64(500))
	assertSchemaValue(t, tools["browser_read"].InputSchema, []string{"properties", "limit", "maximum"}, float64(20))
}

func TestBrowserGroupedToolsDispatchOverMCP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodPost && r.URL.Path == "/tabs":
			_ = json.NewEncoder(w).Encode(map[string]any{"tabId": "tab-1"})
		case r.Method == http.MethodGet && r.URL.Path == "/tabs/tab-1/snapshot":
			_ = json.NewEncoder(w).Encode(map[string]any{"snapshot": "hello", "url": "https://example.com"})
		case r.Method == http.MethodPost && r.URL.Path == "/tabs/tab-1/evaluate":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/tabs/tab-1/stats":
			_ = json.NewEncoder(w).Encode(map[string]any{"tabId": "tab-1"})
		case r.Method == http.MethodDelete && r.URL.Path == "/tabs/tab-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			t.Fatalf("unexpected route %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	registry, _ := testRegistry(t)
	registry.Camofox = newTestCamofoxClient(t, server.URL)
	session := connectRegistry(t, registry)

	status := call(t, session, "browser_read", map[string]any{"action": "status"}).StructuredContent.(map[string]any)
	if status["action"] != "status" {
		t.Fatalf("browser_read status action = %#v", status)
	}
	created := call(t, session, "browser_action", map[string]any{"action": "tab_create"}).StructuredContent.(map[string]any)
	createdResult := created["result"].(map[string]any)
	if createdResult["tabId"] != "tab-1" {
		t.Fatalf("browser tab_create result = %#v", createdResult)
	}
	snapshot := call(t, session, "browser_read", map[string]any{"action": "snapshot", "tabId": "tab-1"}).StructuredContent.(map[string]any)
	if snapshot["result"].(map[string]any)["snapshot"] != "hello" {
		t.Fatalf("browser snapshot result = %#v", snapshot)
	}
	evaluated := call(t, session, "browser_action", map[string]any{"action": "evaluate", "tabId": "tab-1", "expression": "document.title"}).StructuredContent.(map[string]any)
	if evaluated["result"].(map[string]any)["ok"] != true {
		t.Fatalf("browser evaluate result = %#v", evaluated)
	}
	stats := call(t, session, "browser_read", map[string]any{"action": "stats", "tabId": "tab-1"}).StructuredContent.(map[string]any)
	if stats["result"].(map[string]any)["tabId"] != "tab-1" {
		t.Fatalf("browser stats result = %#v", stats)
	}
	closed := call(t, session, "browser_admin", map[string]any{"action": "close", "scope": "tab", "tabId": "tab-1"}).StructuredContent.(map[string]any)
	if closed["result"].(map[string]any)["ok"] != true {
		t.Fatalf("browser close result = %#v", closed)
	}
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
	client, err := NewCamofoxClient(CamofoxClientConfig{URL: rawURL, UserID: "agent", SessionKey: "task", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return client
}
