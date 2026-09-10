package tools

import (
	"context"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVirtualCapabilityCatalogDocsAndExecution(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)

	catalog := call(t, session, "read", map[string]any{"path": "cf://"}).StructuredContent.(map[string]any)
	if catalog["type"] != "capability_catalog" {
		t.Fatalf("catalog type = %#v", catalog["type"])
	}
	items, ok := catalog["capabilities"].([]any)
	if !ok || len(items) < 10 {
		t.Fatalf("catalog capabilities = %#v", catalog["capabilities"])
	}
	foundTodo := false
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item["name"] == "todo_update" {
			foundTodo = item["uri"] == "cf://todo_update" && item["execute_via"] == "write.content"
		}
	}
	if !foundTodo {
		t.Fatalf("todo_update missing from virtual catalog: %#v", items)
	}

	docs := call(t, session, "read", map[string]any{"path": "cf://todo_update"}).StructuredContent.(map[string]any)
	if docs["type"] != "capability" || docs["capability"] == nil {
		t.Fatalf("virtual docs = %#v", docs)
	}

	written := call(t, session, "write", map[string]any{
		"path":    "cf://todo_update",
		"content": `{"action":"init","list":[{"phase":"Build","items":["Wire virtual tools"]}]}`,
	}).StructuredContent.(map[string]any)
	capabilityResult, ok := written["capability_result"].(map[string]any)
	if !ok || capabilityResult["name"] != "todo_update" {
		t.Fatalf("virtual write result = %#v", written)
	}

	view := call(t, session, "read", map[string]any{
		"path":      "cf://todo_view",
		"arguments": map[string]any{},
	}).StructuredContent.(map[string]any)
	viewResult, ok := view["capability_result"].(map[string]any)
	if !ok || viewResult["name"] != "todo_view" {
		t.Fatalf("virtual read result = %#v", view)
	}
	result, _ := viewResult["result"].(map[string]any)
	if summary, _ := result["summary"].(string); summary == "" {
		t.Fatalf("todo view result missing summary: %#v", result)
	}
}

func TestVirtualCapabilityEnforcesReadWriteDirection(t *testing.T) {
	registry, _ := testRegistry(t)
	session := connectRegistry(t, registry)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	readMutation, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "read", Arguments: map[string]any{
		"path":      "cf://todo_update",
		"arguments": map[string]any{"action": "archive"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !readMutation.IsError {
		t.Fatalf("read unexpectedly executed mutating capability: %#v", readMutation.StructuredContent)
	}

	writeInspection, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "write", Arguments: map[string]any{
		"path": "cf://todo_view", "content": `{}`,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !writeInspection.IsError {
		t.Fatalf("write unexpectedly executed read-only capability: %#v", writeInspection.StructuredContent)
	}
}
