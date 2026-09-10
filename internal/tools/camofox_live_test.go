package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCamofoxLiveIntegration(t *testing.T) {
	rawURL := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_URL"))
	if rawURL == "" {
		t.Skip("set CODEFORGE_CAMOFOX_LIVE_URL to run the live CamoFox integration test")
	}
	accessKey := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_ACCESS_KEY"))
	apiKey := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_API_KEY"))
	pageURL := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_PAGE_URL"))
	if pageURL == "" {
		pageURL = "https://example.com"
	}

	client, err := NewCamofoxClient(CamofoxClientConfig{URL: rawURL, AccessKey: accessKey, APIKey: apiKey, AdminKey: strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_ADMIN_KEY")), UserID: "codeforge-live", SessionKey: "integration", Timeout: 60 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	health, err := client.health(ctx, NoInput{})
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if !health.OK {
		t.Fatalf("health not ok: %+v", health)
	}
	if _, err := client.start(ctx, NoInput{}); err != nil {
		t.Fatalf("start: %v", err)
	}

	created, err := client.createTab(ctx, CamofoxCreateTabInput{URL: pageURL, Trace: true})
	if err != nil {
		t.Fatalf("create tab: %v", err)
	}
	if created.TabID == "" {
		t.Fatalf("create tab returned no tab id: %+v", created)
	}
	defer func() {
		_, _ = client.closeTab(context.Background(), CamofoxTabInput{TabID: created.TabID})
		_, _ = client.destroySession(context.Background(), NoInput{})
	}()

	tabs, err := client.listTabs(ctx, NoInput{})
	if err != nil {
		t.Fatalf("list tabs: %v", err)
	}
	found := false
	for _, tab := range tabs.Tabs {
		if tab.TabID == created.TabID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("created tab %q missing from list: %+v", created.TabID, tabs)
	}

	_, snapshot, err := client.snapshot(ctx, CamofoxSnapshotInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}, Format: "json"})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snapshot.URL == "" || snapshot.Snapshot == "" {
		t.Fatalf("snapshot missing url/content: %+v", snapshot)
	}

	evaluated, err := client.evaluate(ctx, CamofoxEvaluateInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}, Expression: "document.title"})
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if !evaluated.OK {
		t.Fatalf("evaluate not ok: %+v", evaluated)
	}

	links, err := client.links(ctx, CamofoxLinksInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}, Limit: 5})
	if err != nil {
		t.Fatalf("links: %v", err)
	}
	if links.Pagination.Limit == 0 {
		t.Fatalf("links pagination missing: %+v", links)
	}
	stats, err := client.stats(ctx, CamofoxTabInput{TabID: created.TabID})
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.TabID != "" && stats.TabID != created.TabID {
		t.Fatalf("stats tab id = %q, want %q", stats.TabID, created.TabID)
	}

	_, screenshot, err := client.screenshot(ctx, CamofoxScreenshotInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}})
	if err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	if screenshot.Screenshot.Data == "" {
		t.Fatal("screenshot returned no image data")
	}
	if _, err := client.images(ctx, CamofoxImagesInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}, Limit: 2}); err != nil {
		t.Fatalf("images: %v", err)
	}
	if _, err := client.downloads(ctx, CamofoxDownloadsInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}}); err != nil {
		t.Fatalf("downloads: %v", err)
	}
	if _, err := client.viewport(ctx, CamofoxViewportInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}, Width: 1024, Height: 768}); err != nil {
		t.Fatalf("viewport: %v", err)
	}
	if _, err := client.scroll(ctx, CamofoxScrollInput{CamofoxTabInput: CamofoxTabInput{TabID: created.TabID}, Direction: "right", Amount: 1}); err != nil {
		t.Fatalf("horizontal scroll: %v", err)
	}
	if accessKey != "" || apiKey != "" {
		if _, err := client.listTraces(ctx, NoInput{}); err != nil {
			t.Fatalf("traces: %v", err)
		}
	}
	if _, err := client.pressurePreview(ctx, CamofoxPressureInput{}); err != nil {
		t.Fatalf("pressure preview: %v", err)
	}
	if metrics, err := client.metrics(ctx, NoInput{}); err != nil || metrics.Text == "" {
		t.Fatalf("metrics=%q err=%v", metrics.Text, err)
	}
	openapi, err := client.openAPI(ctx, NoInput{})
	if err != nil {
		t.Fatalf("openapi: %v", err)
	}
	info, _ := openapi["info"].(map[string]any)
	if strings.TrimSpace(fmt.Sprint(info["version"])) == "" {
		t.Fatalf("openapi missing version: %#v", openapi)
	}
	if _, err := client.youtubeTranscript(ctx, CamofoxYouTubeTranscriptInput{URL: "https://example.com"}); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("youtube plugin route validation error = %v", err)
	}
	if apiKey != "" {
		if _, err := client.importCookies(ctx, CamofoxImportCookiesInput{Cookies: []CamofoxCookie{{Name: "codeforge-live", Value: "1", Domain: "example.com"}}}); err != nil {
			t.Fatalf("cookie import: %v", err)
		}
	}

	if _, err := client.refresh(ctx, CamofoxTabInput{TabID: created.TabID}); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := client.closeTab(ctx, CamofoxTabInput{TabID: created.TabID}); err != nil {
		t.Fatalf("close tab: %v", err)
	}
}

func TestCamofoxLiveVirtualIntegration(t *testing.T) {
	rawURL := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_URL"))
	if rawURL == "" {
		t.Skip("set CODEFORGE_CAMOFOX_LIVE_URL to run the live CamoFox integration test")
	}
	accessKey := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_ACCESS_KEY"))
	apiKey := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_API_KEY"))
	pageURL := strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_PAGE_URL"))
	if pageURL == "" {
		pageURL = "https://example.com"
	}

	client, err := NewCamofoxClient(CamofoxClientConfig{URL: rawURL, AccessKey: accessKey, APIKey: apiKey, AdminKey: strings.TrimSpace(os.Getenv("CODEFORGE_CAMOFOX_LIVE_ADMIN_KEY")), UserID: "codeforge-live-mcp", SessionKey: "integration-mcp", Timeout: 60 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := testRegistry(t)
	registry.Camofox = client
	session := connectRegistry(t, registry)

	catalog := call(t, session, "read", map[string]any{"path": "cf://"}).StructuredContent.(map[string]any)
	foundBrowser := false
	for _, raw := range catalog["capabilities"].([]any) {
		item := raw.(map[string]any)
		if item["name"] == "browser_snapshot" {
			foundBrowser = true
			break
		}
	}
	if !foundBrowser {
		t.Fatalf("browser capabilities missing from catalog: %#v", catalog)
	}

	status := call(t, session, "read", map[string]any{"path": "cf://browser_status", "arguments": map[string]any{}}).StructuredContent.(map[string]any)
	statusResult := status["capability_result"].(map[string]any)["result"].(map[string]any)
	healthResult := statusResult["health"].(map[string]any)
	if healthResult["ok"] != true {
		t.Fatalf("browser health not ok: %#v", statusResult)
	}

	createPayload, err := json.Marshal(map[string]any{"url": pageURL, "trace": true})
	if err != nil {
		t.Fatal(err)
	}
	created := call(t, session, "write", map[string]any{"path": "cf://browser_tab_create", "content": string(createPayload)}).StructuredContent.(map[string]any)
	createdResult := created["capability_result"].(map[string]any)["result"].(map[string]any)
	tabID, _ := createdResult["tabId"].(string)
	if tabID == "" {
		t.Fatalf("virtual tab create returned no tab id: %#v", createdResult)
	}
	defer func() {
		_, _ = client.destroySession(context.Background(), NoInput{})
	}()

	snapshot := call(t, session, "read", map[string]any{
		"path":      "cf://browser_snapshot",
		"arguments": map[string]any{"tabId": tabID, "format": "json"},
	}).StructuredContent.(map[string]any)
	snapshotResult := snapshot["capability_result"].(map[string]any)["result"].(map[string]any)
	if snapshotResult["snapshot"] == "" {
		t.Fatalf("virtual snapshot missing content: %#v", snapshotResult)
	}

	evalPayload, err := json.Marshal(map[string]any{"tabId": tabID, "expression": "document.title"})
	if err != nil {
		t.Fatal(err)
	}
	evaluated := call(t, session, "write", map[string]any{"path": "cf://browser_evaluate", "content": string(evalPayload)}).StructuredContent.(map[string]any)
	evalResult := evaluated["capability_result"].(map[string]any)["result"].(map[string]any)
	if evalResult["ok"] != true {
		t.Fatalf("virtual evaluate not ok: %#v", evalResult)
	}

	stats := call(t, session, "read", map[string]any{
		"path":      "cf://browser_stats",
		"arguments": map[string]any{"tabId": tabID},
	}).StructuredContent.(map[string]any)
	statsResult := stats["capability_result"].(map[string]any)["result"].(map[string]any)
	if statsResult["tabId"] != tabID {
		t.Fatalf("virtual stats mismatch: %#v", statsResult)
	}

	closePayload, err := json.Marshal(map[string]any{"scope": "tab", "tabId": tabID})
	if err != nil {
		t.Fatal(err)
	}
	call(t, session, "write", map[string]any{"path": "cf://browser_close", "content": string(closePayload)})
}
