package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/divyam234/codeforge/internal/mcp"
	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxCamofoxResponseBytes = 16 << 20

type CamofoxClient struct {
	baseURL    *url.URL
	apiKey     string
	userID     string
	sessionKey string
	httpClient *http.Client
}

func NewCamofoxClient(rawURL, apiKey, userID, sessionKey string, timeout time.Duration) (*CamofoxClient, error) {
	baseURL, err := url.Parse(strings.TrimRight(strings.TrimSpace(rawURL), "/"))
	if err != nil {
		return nil, fmt.Errorf("parse CamoFox URL: %w", err)
	}
	if baseURL.Scheme != "http" && baseURL.Scheme != "https" {
		return nil, fmt.Errorf("CamoFox URL must use http or https")
	}
	if baseURL.Host == "" {
		return nil, fmt.Errorf("CamoFox URL must include a host")
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	if strings.TrimSpace(userID) == "" {
		userID = "codeforge"
	}
	if strings.TrimSpace(sessionKey) == "" {
		sessionKey = "default"
	}
	return &CamofoxClient{
		baseURL: baseURL, apiKey: strings.TrimSpace(apiKey), userID: strings.TrimSpace(userID),
		sessionKey: strings.TrimSpace(sessionKey), httpClient: &http.Client{Timeout: timeout},
	}, nil
}

type CamofoxObject map[string]any

type CamofoxCreateTabInput struct {
	SessionKey string `json:"sessionKey,omitempty" jsonschema:"Tab group identifier. Defaults to the configured session key."`
	ListItemID string `json:"listItemId,omitempty" jsonschema:"Legacy alias for sessionKey."`
	URL        string `json:"url,omitempty" jsonschema:"Optional initial URL."`
	Trace      bool   `json:"trace,omitempty" jsonschema:"Enable Playwright tracing for this session. Must be set on first tab creation."`
}

type CamofoxTabInput struct {
	TabID string `json:"tabId" jsonschema:"CamoFox tab identifier."`
}

type CamofoxNavigateInput struct {
	CamofoxTabInput
	URL        string `json:"url,omitempty"`
	Macro      string `json:"macro,omitempty" jsonschema:"Search macro such as @google_search."`
	Query      string `json:"query,omitempty" jsonschema:"Search query for macro."`
	SessionKey string `json:"sessionKey,omitempty"`
	ListItemID string `json:"listItemId,omitempty"`
}

type CamofoxSnapshotInput struct {
	CamofoxTabInput
	Format            string `json:"format,omitempty" jsonschema:"Snapshot format: text or json. Defaults to text."`
	Offset            int    `json:"offset,omitempty" jsonschema:"Character offset for paginated retrieval."`
	IncludeScreenshot string `json:"includeScreenshot,omitempty" jsonschema:"Whether to include a base64 screenshot: true or false."`
}

type CamofoxWaitInput struct {
	CamofoxTabInput
	Selector string `json:"selector,omitempty"`
	Timeout  int    `json:"timeout,omitempty" jsonschema:"Maximum wait in milliseconds."`
}

type CamofoxCoordinates struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type CamofoxClickInput struct {
	CamofoxTabInput
	Ref         string              `json:"ref,omitempty" jsonschema:"Element ref ID, for example e3."`
	Selector    string              `json:"selector,omitempty" jsonschema:"CSS selector fallback."`
	DoubleClick bool                `json:"doubleClick,omitempty"`
	Coordinates *CamofoxCoordinates `json:"coordinates,omitempty"`
}

type CamofoxTypeInput struct {
	CamofoxTabInput
	Ref      string `json:"ref,omitempty"`
	Selector string `json:"selector,omitempty"`
	Text     string `json:"text"`
	Clear    bool   `json:"clear,omitempty" jsonschema:"Clear the field before typing."`
	Submit   bool   `json:"submit,omitempty" jsonschema:"Press Enter after typing."`
}

type CamofoxPressInput struct {
	CamofoxTabInput
	Key string `json:"key" jsonschema:"Key name such as Enter, Escape, or Tab."`
}

type CamofoxScrollInput struct {
	CamofoxTabInput
	Direction string `json:"direction,omitempty" jsonschema:"Scroll direction: up or down. Defaults to down."`
	Amount    int    `json:"amount,omitempty" jsonschema:"Pixels to scroll."`
}

type CamofoxEvaluateInput struct {
	CamofoxTabInput
	Expression string `json:"expression" jsonschema:"JavaScript expression to evaluate."`
}

type CamofoxExtractProperty struct {
	Type string `json:"type,omitempty" jsonschema:"Property type: string, number, integer, boolean, object, or null."`
	Ref  string `json:"x-ref,omitempty" jsonschema:"Snapshot element ref, for example e1."`
}

type CamofoxExtractSchema struct {
	Type       string                            `json:"type" jsonschema:"Must be object."`
	Properties map[string]CamofoxExtractProperty `json:"properties"`
	Required   []string                          `json:"required,omitempty"`
}

type CamofoxExtractInput struct {
	CamofoxTabInput
	Schema CamofoxExtractSchema `json:"schema"`
}

type CamofoxCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path,omitempty"`
	Expires  float64 `json:"expires,omitempty"`
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	SameSite string  `json:"sameSite,omitempty" jsonschema:"Cookie SameSite value: Strict, Lax, or None."`
}

type CamofoxImportCookiesInput struct {
	Cookies []CamofoxCookie `json:"cookies" jsonschema:"Cookies to import. Maximum 500."`
}

type CamofoxGroupInput struct {
	ListItemID string `json:"listItemId"`
}

type CamofoxTraceInput struct {
	Filename string `json:"filename" jsonschema:"Trace zip filename."`
}

type CamofoxStatusOutput struct {
	OK               bool   `json:"ok,omitempty"`
	Enabled          bool   `json:"enabled,omitempty"`
	Running          bool   `json:"running,omitempty"`
	Engine           string `json:"engine,omitempty"`
	BrowserConnected bool   `json:"browserConnected,omitempty"`
	BrowserRunning   bool   `json:"browserRunning,omitempty"`
}

type CamofoxHealthOutput struct {
	OK                  bool   `json:"ok,omitempty"`
	Engine              string `json:"engine,omitempty"`
	BrowserConnected    bool   `json:"browserConnected,omitempty"`
	BrowserRunning      bool   `json:"browserRunning,omitempty"`
	ActiveTabs          int    `json:"activeTabs,omitempty"`
	ActiveSessions      int    `json:"activeSessions,omitempty"`
	ConsecutiveFailures int    `json:"consecutiveFailures,omitempty"`
}

type CamofoxStartOutput struct {
	OK      bool   `json:"ok,omitempty"`
	Profile string `json:"profile,omitempty"`
}

type CamofoxStopOutput struct {
	OK      bool   `json:"ok,omitempty"`
	Stopped bool   `json:"stopped,omitempty"`
	Profile string `json:"profile,omitempty"`
}

type CamofoxCreateTabOutput struct {
	TabID string `json:"tabId,omitempty"`
	URL   string `json:"url,omitempty"`
}

type CamofoxTabSummary struct {
	TabID      string `json:"tabId,omitempty"`
	TargetID   string `json:"targetId,omitempty"`
	URL        string `json:"url,omitempty"`
	Title      string `json:"title,omitempty"`
	ListItemID string `json:"listItemId,omitempty"`
}

type CamofoxListTabsOutput struct {
	Running bool                `json:"running,omitempty"`
	Tabs    []CamofoxTabSummary `json:"tabs,omitempty"`
}

type CamofoxSnapshotOutput struct {
	URL        string `json:"url,omitempty"`
	Snapshot   string `json:"snapshot,omitempty"`
	RefsCount  int    `json:"refsCount,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	TotalChars int    `json:"totalChars,omitempty"`
	HasMore    bool   `json:"hasMore,omitempty"`
	NextOffset int    `json:"nextOffset,omitempty"`
}

type CamofoxOKOutput struct {
	OK bool `json:"ok,omitempty"`
}

type CamofoxHistoryOutput struct {
	OK  bool   `json:"ok,omitempty"`
	URL string `json:"url,omitempty"`
}

type CamofoxLink struct {
	Text string `json:"text,omitempty"`
	Href string `json:"href,omitempty"`
	Ref  string `json:"ref,omitempty"`
}

type CamofoxLinksOutput struct {
	Links []CamofoxLink `json:"links,omitempty"`
}

type CamofoxDownload struct {
	Filename string `json:"filename,omitempty"`
	URL      string `json:"url,omitempty"`
	State    string `json:"state,omitempty"`
}

type CamofoxDownloadsOutput struct {
	Downloads []CamofoxDownload `json:"downloads,omitempty"`
}

type CamofoxImage struct {
	Src    string `json:"src,omitempty"`
	Alt    string `json:"alt,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type CamofoxImagesOutput struct {
	Images []CamofoxImage `json:"images,omitempty"`
}

type CamofoxScreenshotOutput struct {
	Screenshot CamofoxScreenshot `json:"screenshot,omitempty"`
}

type CamofoxScreenshot struct {
	Data     string `json:"data,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
}

type CamofoxStatsOutput struct {
	TabID               string   `json:"tabId,omitempty"`
	URL                 string   `json:"url,omitempty"`
	ToolCalls           int      `json:"toolCalls,omitempty"`
	VisitedURLs         []string `json:"visitedUrls,omitempty"`
	DownloadCount       int      `json:"downloadCount,omitempty"`
	ConsecutiveFailures int      `json:"consecutiveFailures,omitempty"`
}

type CamofoxEvaluateOutput struct {
	OK     bool `json:"ok,omitempty"`
	Result any  `json:"result,omitempty"`
}

type CamofoxExtractOutput struct {
	OK   bool           `json:"ok,omitempty"`
	Data map[string]any `json:"data,omitempty"`
}

type CamofoxCountOutput struct {
	OK     bool `json:"ok,omitempty"`
	Closed int  `json:"closed,omitempty"`
}

type CamofoxImportCookiesOutput struct {
	OK     bool   `json:"ok,omitempty"`
	UserID string `json:"userId,omitempty"`
	Count  int    `json:"count,omitempty"`
}

type CamofoxTrace struct {
	Filename   string  `json:"filename,omitempty"`
	SizeBytes  int     `json:"sizeBytes,omitempty"`
	CreatedAt  float64 `json:"createdAt,omitempty"`
	ModifiedAt float64 `json:"modifiedAt,omitempty"`
}

type CamofoxListTracesOutput struct {
	Traces []CamofoxTrace `json:"traces,omitempty"`
}

type CamofoxBinaryOutput struct {
	Filename string `json:"filename"`
	MIMEType string `json:"mimeType"`
	Data     string `json:"data" jsonschema:"Base64-encoded binary data."`
	Bytes    int    `json:"bytes"`
}

type BrowserControlInput struct {
	Action string `json:"action" jsonschema:"Browser lifecycle action: start or stop."`
}

type BrowserControlOutput struct {
	Action string              `json:"action"`
	Start  *CamofoxStartOutput `json:"start,omitempty"`
	Stop   *CamofoxStopOutput  `json:"stop,omitempty"`
}

type BrowserTabsInput struct {
	Action     string `json:"action" jsonschema:"Tab action: create or list."`
	SessionKey string `json:"sessionKey,omitempty" jsonschema:"Tab group identifier. Defaults to the configured session key."`
	ListItemID string `json:"listItemId,omitempty" jsonschema:"Legacy alias for sessionKey."`
	URL        string `json:"url,omitempty" jsonschema:"Optional initial URL when creating a tab."`
	Trace      bool   `json:"trace,omitempty" jsonschema:"Enable tracing when creating the first tab in a session."`
}

type BrowserTabsOutput struct {
	Action  string                  `json:"action"`
	Created *CamofoxCreateTabOutput `json:"created,omitempty"`
	List    *CamofoxListTabsOutput  `json:"list,omitempty"`
}

type BrowserNavigateInput struct {
	Action     string `json:"action" jsonschema:"Navigation action: goto, back, forward, or refresh."`
	TabID      string `json:"tabId" jsonschema:"Browser tab identifier."`
	URL        string `json:"url,omitempty" jsonschema:"Destination URL for goto."`
	Macro      string `json:"macro,omitempty" jsonschema:"Search macro for goto, such as @google_search."`
	Query      string `json:"query,omitempty" jsonschema:"Search query used with macro."`
	SessionKey string `json:"sessionKey,omitempty"`
	ListItemID string `json:"listItemId,omitempty"`
}

type BrowserNavigateOutput struct {
	Action string        `json:"action"`
	Result CamofoxObject `json:"result"`
}

type BrowserActInput struct {
	Action      string              `json:"action" jsonschema:"Interaction action: wait, click, type, press, or scroll."`
	TabID       string              `json:"tabId" jsonschema:"Browser tab identifier."`
	Ref         string              `json:"ref,omitempty" jsonschema:"Accessibility snapshot element ref."`
	Selector    string              `json:"selector,omitempty" jsonschema:"CSS selector fallback."`
	Text        string              `json:"text,omitempty" jsonschema:"Text for the type action."`
	Clear       bool                `json:"clear,omitempty" jsonschema:"Clear the field before typing."`
	Submit      bool                `json:"submit,omitempty" jsonschema:"Press Enter after typing."`
	Key         string              `json:"key,omitempty" jsonschema:"Keyboard key for the press action."`
	Direction   string              `json:"direction,omitempty" jsonschema:"Scroll direction: up or down."`
	Amount      int                 `json:"amount,omitempty" jsonschema:"Scroll distance in pixels."`
	Timeout     int                 `json:"timeout,omitempty" jsonschema:"Wait timeout in milliseconds."`
	DoubleClick bool                `json:"doubleClick,omitempty"`
	Coordinates *CamofoxCoordinates `json:"coordinates,omitempty"`
}

type BrowserActOutput struct {
	Action string        `json:"action"`
	Result CamofoxObject `json:"result"`
}

type BrowserInspectInput struct {
	Kind  string `json:"kind" jsonschema:"Inspection kind: links, downloads, images, or stats."`
	TabID string `json:"tabId" jsonschema:"Browser tab identifier."`
}

type BrowserInspectOutput struct {
	Kind      string                  `json:"kind"`
	Links     *CamofoxLinksOutput     `json:"links,omitempty"`
	Downloads *CamofoxDownloadsOutput `json:"downloads,omitempty"`
	Images    *CamofoxImagesOutput    `json:"images,omitempty"`
	Stats     *CamofoxStatsOutput     `json:"stats,omitempty"`
}

type BrowserCloseInput struct {
	Scope      string `json:"scope" jsonschema:"Close scope: tab, group, or session."`
	TabID      string `json:"tabId,omitempty" jsonschema:"Required when scope is tab."`
	ListItemID string `json:"listItemId,omitempty" jsonschema:"Required when scope is group."`
}

type BrowserCloseOutput struct {
	Scope  string `json:"scope"`
	OK     bool   `json:"ok,omitempty"`
	Closed int    `json:"closed,omitempty"`
}

type BrowserTraceInput struct {
	Action   string `json:"action" jsonschema:"Trace action: list, download, or delete."`
	Filename string `json:"filename,omitempty" jsonschema:"Required for download and delete."`
}

type BrowserTraceOutput struct {
	Action string                   `json:"action"`
	List   *CamofoxListTracesOutput `json:"list,omitempty"`
	File   *CamofoxBinaryOutput     `json:"file,omitempty"`
	OK     bool                     `json:"ok,omitempty"`
}

func (r *Registry) registerCamofoxVirtual() {
	if r.Camofox == nil {
		return
	}
	read := func(name, title, description string) mcp.ToolSpec {
		return mcp.ToolSpec{Name: name, Title: title, Description: description, ReadOnly: true, OpenWorld: true, InputSchemaTransform: stripNullableSchema, OutputSchemaTransform: stripNullableSchema}
	}
	write := func(name, title, description string) mcp.ToolSpec {
		return mcp.ToolSpec{Name: name, Title: title, Description: description, OpenWorld: true, InputSchemaTransform: stripNullableSchema, OutputSchemaTransform: stripNullableSchema}
	}
	destructive := func(name, title, description string) mcp.ToolSpec {
		return mcp.ToolSpec{Name: name, Title: title, Description: description, Destructive: true, OpenWorld: true, InputSchemaTransform: stripNullableSchema, OutputSchemaTransform: stripNullableSchema}
	}

	addVirtualCapability(r, read("browser_status", "Inspect browser status", "Check whether the browser service is healthy and connected, including active tab/session counts and recent failure state."), r.Camofox.health)

	controlSpec := destructive("browser_control", "Control browser lifecycle", "Start the browser service or stop it and close all active browser sessions. Use action=start or action=stop.")
	controlSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, enumInputSchema("action", "start", "stop"))
	addVirtualCapability(r, controlSpec, r.Camofox.browserControl)

	tabsSpec := write("browser_tabs", "Create or list browser tabs", "Create a browser tab, optionally opening a URL, or list all tabs owned by the configured browser session. Use action=create or action=list.")
	tabsSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, enumInputSchema("action", "create", "list"))
	addVirtualCapability(r, tabsSpec, r.Camofox.browserTabs)

	navigateSpec := write("browser_navigate", "Navigate browser history", "Navigate a tab to a URL or search macro, go back, go forward, or refresh. Use action=goto, back, forward, or refresh.")
	navigateSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, enumInputSchema("action", "goto", "back", "forward", "refresh"))
	addVirtualCapability(r, navigateSpec, r.Camofox.browserNavigate)

	snapshotSpec := read("browser_snapshot", "Read accessible page snapshot", "Read the page accessibility snapshot with stable element refs for later interactions. Supports pagination. Inline screenshot content is intentionally omitted through cf://; use publish_image for local image inspection.")
	snapshotSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, snapshotInputSchema)
	addVirtualCapability(r, snapshotSpec, func(ctx context.Context, input CamofoxSnapshotInput) (CamofoxSnapshotOutput, error) {
		_, output, err := r.Camofox.snapshot(ctx, input)
		return output, err
	})

	actSpec := write("browser_act", "Interact with browser page", "Perform one page interaction: wait, click, type, press a key, or scroll. Prefer element refs from browser_snapshot over brittle CSS selectors.")
	actSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, enumInputSchema("action", "wait", "click", "type", "press", "scroll"), enumInputSchema("direction", "up", "down"))
	addVirtualCapability(r, actSpec, r.Camofox.browserAct)

	inspectSpec := read("browser_inspect", "Inspect browser page data", "Inspect links, images, downloads, or tab statistics without changing the page. Use kind=links, images, downloads, or stats.")
	inspectSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, enumInputSchema("kind", "links", "images", "downloads", "stats"))
	addVirtualCapability(r, inspectSpec, r.Camofox.browserInspect)
	addVirtualCapability(r, write("browser_evaluate", "Evaluate page JavaScript", "Run a JavaScript expression in the current page context to read state or invoke page APIs. Use only when snapshot-based interaction is insufficient."), r.Camofox.evaluate)

	extractSpec := read("browser_extract", "Extract structured page data", "Extract typed values from snapshot refs using a JSON object schema with x-ref hints. Call browser_snapshot first so refs are available.")
	extractSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, extractInputSchema)
	addVirtualCapability(r, extractSpec, r.Camofox.extract)

	cookiesSpec := write("browser_import_cookies", "Import browser cookies", "Import up to 500 cookies into the configured browser session for authenticated browsing.")
	cookiesSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, cookiesInputSchema)
	addVirtualCapability(r, cookiesSpec, r.Camofox.importCookies)

	closeSpec := destructive("browser_close", "Close browser resources", "Close one tab, all tabs in a group, or the complete configured browser session. Use scope=tab, group, or session.")
	closeSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, enumInputSchema("scope", "tab", "group", "session"))
	addVirtualCapability(r, closeSpec, r.Camofox.browserClose)

	traceSpec := destructive("browser_trace", "Manage browser traces", "List, download, or delete Playwright trace archives for the configured browser session. Use action=list, download, or delete.")
	traceSpec.InputSchemaTransform = chainSchemaTransforms(stripNullableSchema, enumInputSchema("action", "list", "download", "delete"))
	addVirtualCapability(r, traceSpec, r.Camofox.browserTrace)
}

func chainSchemaTransforms(transforms ...func(*jsonschema.Schema)) func(*jsonschema.Schema) {
	return func(schema *jsonschema.Schema) {
		for _, transform := range transforms {
			transform(schema)
		}
	}
}

func enumInputSchema(property string, values ...string) func(*jsonschema.Schema) {
	return func(schema *jsonschema.Schema) {
		field := schema.Properties[property]
		if field == nil {
			return
		}
		field.Enum = make([]any, len(values))
		for i, value := range values {
			field.Enum[i] = value
		}
	}
}

func stripNullableSchema(schema *jsonschema.Schema) {
	if schema == nil {
		return
	}
	if len(schema.Types) > 0 {
		filtered := schema.Types[:0]
		for _, typ := range schema.Types {
			if typ != "null" {
				filtered = append(filtered, typ)
			}
		}
		schema.Types = filtered
		if len(filtered) == 1 {
			schema.Type = filtered[0]
			schema.Types = nil
		}
	}
	for _, child := range schema.Defs {
		stripNullableSchema(child)
	}
	for _, child := range schema.Properties {
		stripNullableSchema(child)
	}
	stripNullableSchema(schema.Items)
	stripNullableSchema(schema.AdditionalProperties)
	for _, child := range schema.AllOf {
		stripNullableSchema(child)
	}
	for _, child := range schema.AnyOf {
		stripNullableSchema(child)
	}
	for _, child := range schema.OneOf {
		stripNullableSchema(child)
	}
}

func snapshotInputSchema(schema *jsonschema.Schema) {
	if property := schema.Properties["format"]; property != nil {
		property.Enum = []any{"text", "json"}
	}
	if property := schema.Properties["includeScreenshot"]; property != nil {
		property.Enum = []any{"true", "false"}
	}
}

func cookiesInputSchema(schema *jsonschema.Schema) {
	cookies := schema.Properties["cookies"]
	if cookies == nil {
		return
	}
	maxItems := 500
	cookies.MaxItems = &maxItems
	cookie := resolveLocalSchema(schema, cookies.Items)
	if cookie != nil {
		if sameSite := cookie.Properties["sameSite"]; sameSite != nil {
			sameSite.Enum = []any{"Strict", "Lax", "None"}
		}
	}
}

func extractInputSchema(schema *jsonschema.Schema) {
	extract := resolveLocalSchema(schema, schema.Properties["schema"])
	if extract == nil {
		return
	}
	if property := extract.Properties["type"]; property != nil {
		property.Enum = []any{"object"}
	}
	properties := extract.Properties["properties"]
	if properties == nil {
		return
	}
	item := resolveLocalSchema(schema, properties.AdditionalProperties)
	if item != nil {
		if property := item.Properties["type"]; property != nil {
			property.Enum = []any{"string", "number", "integer", "boolean", "object", "null"}
		}
	}
}

func resolveLocalSchema(root, schema *jsonschema.Schema) *jsonschema.Schema {
	if schema == nil || schema.Ref == "" {
		return schema
	}
	const prefix = "#/$defs/"
	if strings.HasPrefix(schema.Ref, prefix) {
		return root.Defs[strings.TrimPrefix(schema.Ref, prefix)]
	}
	return schema
}
func (c *CamofoxClient) browserControl(ctx context.Context, in BrowserControlInput) (BrowserControlOutput, error) {
	switch in.Action {
	case "start":
		out, err := c.start(ctx, NoInput{})
		return BrowserControlOutput{Action: in.Action, Start: &out}, err
	case "stop":
		out, err := c.stop(ctx, NoInput{})
		return BrowserControlOutput{Action: in.Action, Stop: &out}, err
	default:
		return BrowserControlOutput{}, fmt.Errorf("action must be start or stop")
	}
}

func (c *CamofoxClient) browserTabs(ctx context.Context, in BrowserTabsInput) (BrowserTabsOutput, error) {
	switch in.Action {
	case "create":
		out, err := c.createTab(ctx, CamofoxCreateTabInput{SessionKey: in.SessionKey, ListItemID: in.ListItemID, URL: in.URL, Trace: in.Trace})
		return BrowserTabsOutput{Action: in.Action, Created: &out}, err
	case "list":
		out, err := c.listTabs(ctx, NoInput{})
		return BrowserTabsOutput{Action: in.Action, List: &out}, err
	default:
		return BrowserTabsOutput{}, fmt.Errorf("action must be create or list")
	}
}

func (c *CamofoxClient) browserNavigate(ctx context.Context, in BrowserNavigateInput) (BrowserNavigateOutput, error) {
	var result CamofoxObject
	var err error
	switch in.Action {
	case "goto":
		result, err = c.navigate(ctx, CamofoxNavigateInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, URL: in.URL, Macro: in.Macro, Query: in.Query, SessionKey: in.SessionKey, ListItemID: in.ListItemID})
	case "back":
		var out CamofoxHistoryOutput
		out, err = c.back(ctx, CamofoxTabInput{TabID: in.TabID})
		result = structObject(out)
	case "forward":
		var out CamofoxHistoryOutput
		out, err = c.forward(ctx, CamofoxTabInput{TabID: in.TabID})
		result = structObject(out)
	case "refresh":
		var out CamofoxHistoryOutput
		out, err = c.refresh(ctx, CamofoxTabInput{TabID: in.TabID})
		result = structObject(out)
	default:
		return BrowserNavigateOutput{}, fmt.Errorf("action must be goto, back, forward, or refresh")
	}
	return BrowserNavigateOutput{Action: in.Action, Result: result}, err
}

func (c *CamofoxClient) browserAct(ctx context.Context, in BrowserActInput) (BrowserActOutput, error) {
	var result CamofoxObject
	var err error
	switch in.Action {
	case "wait":
		var out CamofoxOKOutput
		out, err = c.wait(ctx, CamofoxWaitInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Selector: in.Selector, Timeout: in.Timeout})
		result = structObject(out)
	case "click":
		result, err = c.click(ctx, CamofoxClickInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Ref: in.Ref, Selector: in.Selector, DoubleClick: in.DoubleClick, Coordinates: in.Coordinates})
	case "type":
		result, err = c.typeText(ctx, CamofoxTypeInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Ref: in.Ref, Selector: in.Selector, Text: in.Text, Clear: in.Clear, Submit: in.Submit})
	case "press":
		var out CamofoxOKOutput
		out, err = c.press(ctx, CamofoxPressInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Key: in.Key})
		result = structObject(out)
	case "scroll":
		var out CamofoxOKOutput
		out, err = c.scroll(ctx, CamofoxScrollInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Direction: in.Direction, Amount: in.Amount})
		result = structObject(out)
	default:
		return BrowserActOutput{}, fmt.Errorf("action must be wait, click, type, press, or scroll")
	}
	return BrowserActOutput{Action: in.Action, Result: result}, err
}

func (c *CamofoxClient) browserInspect(ctx context.Context, in BrowserInspectInput) (BrowserInspectOutput, error) {
	out := BrowserInspectOutput{Kind: in.Kind}
	switch in.Kind {
	case "links":
		value, err := c.links(ctx, CamofoxTabInput{TabID: in.TabID})
		out.Links = &value
		return out, err
	case "downloads":
		value, err := c.downloads(ctx, CamofoxTabInput{TabID: in.TabID})
		out.Downloads = &value
		return out, err
	case "images":
		value, err := c.images(ctx, CamofoxTabInput{TabID: in.TabID})
		out.Images = &value
		return out, err
	case "stats":
		value, err := c.stats(ctx, CamofoxTabInput{TabID: in.TabID})
		out.Stats = &value
		return out, err
	default:
		return BrowserInspectOutput{}, fmt.Errorf("kind must be links, downloads, images, or stats")
	}
}

func (c *CamofoxClient) browserClose(ctx context.Context, in BrowserCloseInput) (BrowserCloseOutput, error) {
	switch in.Scope {
	case "tab":
		out, err := c.closeTab(ctx, CamofoxTabInput{TabID: in.TabID})
		return BrowserCloseOutput{Scope: in.Scope, OK: out.OK}, err
	case "group":
		out, err := c.closeGroup(ctx, CamofoxGroupInput{ListItemID: in.ListItemID})
		return BrowserCloseOutput{Scope: in.Scope, OK: out.OK, Closed: out.Closed}, err
	case "session":
		out, err := c.destroySession(ctx, NoInput{})
		return BrowserCloseOutput{Scope: in.Scope, OK: out.OK, Closed: out.Closed}, err
	default:
		return BrowserCloseOutput{}, fmt.Errorf("scope must be tab, group, or session")
	}
}

func (c *CamofoxClient) browserTrace(ctx context.Context, in BrowserTraceInput) (BrowserTraceOutput, error) {
	switch in.Action {
	case "list":
		out, err := c.listTraces(ctx, NoInput{})
		return BrowserTraceOutput{Action: in.Action, List: &out}, err
	case "download":
		out, err := c.downloadTrace(ctx, CamofoxTraceInput{Filename: in.Filename})
		return BrowserTraceOutput{Action: in.Action, File: &out}, err
	case "delete":
		out, err := c.deleteTrace(ctx, CamofoxTraceInput{Filename: in.Filename})
		return BrowserTraceOutput{Action: in.Action, OK: out.OK}, err
	default:
		return BrowserTraceOutput{}, fmt.Errorf("action must be list, download, or delete")
	}
}

func structObject(value any) CamofoxObject {
	raw, err := json.Marshal(value)
	if err != nil {
		return CamofoxObject{}
	}
	var out CamofoxObject
	if err := json.Unmarshal(raw, &out); err != nil {
		return CamofoxObject{}
	}
	return out
}

func (c *CamofoxClient) status(ctx context.Context, _ NoInput) (CamofoxStatusOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodGet, "/", nil, nil)
	return objectAs[CamofoxStatusOutput](out, err)
}
func (c *CamofoxClient) health(ctx context.Context, _ NoInput) (CamofoxHealthOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodGet, "/health", nil, nil)
	return objectAs[CamofoxHealthOutput](out, err)
}
func (c *CamofoxClient) start(ctx context.Context, _ NoInput) (CamofoxStartOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodPost, "/start", nil, nil)
	return objectAs[CamofoxStartOutput](out, err)
}
func (c *CamofoxClient) stop(ctx context.Context, _ NoInput) (CamofoxStopOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodPost, "/stop", nil, nil)
	return objectAs[CamofoxStopOutput](out, err)
}
func (c *CamofoxClient) createTab(ctx context.Context, in CamofoxCreateTabInput) (CamofoxCreateTabOutput, error) {
	sessionKey := strings.TrimSpace(in.SessionKey)
	if sessionKey == "" {
		sessionKey = c.sessionKey
	}
	out, err := c.jsonRequest(ctx, http.MethodPost, "/tabs", nil, CamofoxObject{
		"userId": c.userID, "sessionKey": sessionKey, "listItemId": in.ListItemID, "url": in.URL, "trace": in.Trace,
	})
	return objectAs[CamofoxCreateTabOutput](out, err)
}
func (c *CamofoxClient) listTabs(ctx context.Context, _ NoInput) (CamofoxListTabsOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodGet, "/tabs", url.Values{"userId": {c.userID}}, nil)
	return objectAs[CamofoxListTabsOutput](out, err)
}
func (c *CamofoxClient) navigate(ctx context.Context, in CamofoxNavigateInput) (CamofoxObject, error) {
	if err := validateTabID(in.TabID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.URL) == "" && strings.TrimSpace(in.Macro) == "" {
		return nil, fmt.Errorf("url or macro is required")
	}
	return c.jsonRequest(ctx, http.MethodPost, c.tabPath(in.TabID, "/navigate"), nil, CamofoxObject{
		"userId": c.userID, "url": in.URL, "macro": in.Macro, "query": in.Query, "sessionKey": in.SessionKey, "listItemId": in.ListItemID,
	})
}
func (c *CamofoxClient) snapshot(ctx context.Context, in CamofoxSnapshotInput) (*sdkmcp.CallToolResult, CamofoxSnapshotOutput, error) {
	if err := validateTabID(in.TabID); err != nil {
		return nil, CamofoxSnapshotOutput{}, err
	}
	if in.Format != "" && in.Format != "text" && in.Format != "json" {
		return nil, CamofoxSnapshotOutput{}, fmt.Errorf("format must be text or json")
	}
	if in.Offset < 0 {
		return nil, CamofoxSnapshotOutput{}, fmt.Errorf("offset cannot be negative")
	}
	q := url.Values{"userId": {c.userID}}
	if in.Format != "" {
		q.Set("format", in.Format)
	}
	if in.Offset != 0 {
		q.Set("offset", fmt.Sprint(in.Offset))
	}
	if in.IncludeScreenshot != "" && in.IncludeScreenshot != "true" && in.IncludeScreenshot != "false" {
		return nil, CamofoxSnapshotOutput{}, fmt.Errorf("includeScreenshot must be true or false")
	}
	if in.IncludeScreenshot != "" {
		q.Set("includeScreenshot", in.IncludeScreenshot)
	}
	out, err := c.jsonRequest(ctx, http.MethodGet, c.tabPath(in.TabID, "/snapshot"), q, nil)
	if err != nil {
		return nil, CamofoxSnapshotOutput{}, err
	}
	typed, err := objectAs[CamofoxSnapshotOutput](out, nil)
	return imageResult(out), typed, err
}
func (c *CamofoxClient) wait(ctx context.Context, in CamofoxWaitInput) (CamofoxOKOutput, error) {
	if in.Timeout < 0 {
		return CamofoxOKOutput{}, fmt.Errorf("timeout cannot be negative")
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/wait", CamofoxObject{"userId": c.userID, "selector": in.Selector, "timeout": in.Timeout})
	return objectAs[CamofoxOKOutput](out, err)
}
func (c *CamofoxClient) click(ctx context.Context, in CamofoxClickInput) (CamofoxObject, error) {
	if strings.TrimSpace(in.Ref) == "" && strings.TrimSpace(in.Selector) == "" && in.Coordinates == nil {
		return nil, fmt.Errorf("ref, selector, or coordinates is required")
	}
	return c.tabJSON(ctx, http.MethodPost, in.TabID, "/click", CamofoxObject{"userId": c.userID, "ref": in.Ref, "selector": in.Selector, "doubleClick": in.DoubleClick, "coordinates": in.Coordinates})
}
func (c *CamofoxClient) typeText(ctx context.Context, in CamofoxTypeInput) (CamofoxObject, error) {
	return c.tabJSON(ctx, http.MethodPost, in.TabID, "/type", CamofoxObject{"userId": c.userID, "ref": in.Ref, "selector": in.Selector, "text": in.Text, "clear": in.Clear, "submit": in.Submit})
}
func (c *CamofoxClient) press(ctx context.Context, in CamofoxPressInput) (CamofoxOKOutput, error) {
	if strings.TrimSpace(in.Key) == "" {
		return CamofoxOKOutput{}, fmt.Errorf("key is required")
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/press", CamofoxObject{"userId": c.userID, "key": in.Key})
	return objectAs[CamofoxOKOutput](out, err)
}
func (c *CamofoxClient) scroll(ctx context.Context, in CamofoxScrollInput) (CamofoxOKOutput, error) {
	if in.Direction != "" && in.Direction != "up" && in.Direction != "down" {
		return CamofoxOKOutput{}, fmt.Errorf("direction must be up or down")
	}
	if in.Amount < 0 {
		return CamofoxOKOutput{}, fmt.Errorf("amount cannot be negative")
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/scroll", CamofoxObject{"userId": c.userID, "direction": in.Direction, "amount": in.Amount})
	return objectAs[CamofoxOKOutput](out, err)
}
func (c *CamofoxClient) back(ctx context.Context, in CamofoxTabInput) (CamofoxHistoryOutput, error) {
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/back", CamofoxObject{"userId": c.userID})
	return objectAs[CamofoxHistoryOutput](out, err)
}
func (c *CamofoxClient) forward(ctx context.Context, in CamofoxTabInput) (CamofoxHistoryOutput, error) {
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/forward", CamofoxObject{"userId": c.userID})
	return objectAs[CamofoxHistoryOutput](out, err)
}
func (c *CamofoxClient) refresh(ctx context.Context, in CamofoxTabInput) (CamofoxHistoryOutput, error) {
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/refresh", CamofoxObject{"userId": c.userID})
	return objectAs[CamofoxHistoryOutput](out, err)
}
func (c *CamofoxClient) links(ctx context.Context, in CamofoxTabInput) (CamofoxLinksOutput, error) {
	out, err := c.tabGET(ctx, in.TabID, "/links")
	return objectAs[CamofoxLinksOutput](out, err)
}
func (c *CamofoxClient) downloads(ctx context.Context, in CamofoxTabInput) (CamofoxDownloadsOutput, error) {
	out, err := c.tabGET(ctx, in.TabID, "/downloads")
	return objectAs[CamofoxDownloadsOutput](out, err)
}
func (c *CamofoxClient) images(ctx context.Context, in CamofoxTabInput) (CamofoxImagesOutput, error) {
	out, err := c.tabGET(ctx, in.TabID, "/images")
	return objectAs[CamofoxImagesOutput](out, err)
}
func (c *CamofoxClient) stats(ctx context.Context, in CamofoxTabInput) (CamofoxStatsOutput, error) {
	out, err := c.tabGET(ctx, in.TabID, "/stats")
	return objectAs[CamofoxStatsOutput](out, err)
}
func (c *CamofoxClient) screenshot(ctx context.Context, in CamofoxTabInput) (*sdkmcp.CallToolResult, CamofoxScreenshotOutput, error) {
	if err := validateTabID(in.TabID); err != nil {
		return nil, CamofoxScreenshotOutput{}, err
	}
	resp, err := c.request(ctx, http.MethodGet, c.tabPath(in.TabID, "/screenshot"), url.Values{"userId": {c.userID}}, nil)
	if err != nil {
		return nil, CamofoxScreenshotOutput{}, err
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body)
	if err != nil {
		return nil, CamofoxScreenshotOutput{}, fmt.Errorf("read CamoFox response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, CamofoxScreenshotOutput{}, camofoxHTTPError(resp, raw)
	}
	if strings.EqualFold(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]), "image/png") {
		if len(raw) == 0 {
			return nil, CamofoxScreenshotOutput{}, fmt.Errorf("CamoFox screenshot data is empty")
		}
		shot := CamofoxScreenshot{Data: base64.StdEncoding.EncodeToString(raw), MIMEType: "image/png"}
		return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.ImageContent{Data: raw, MIMEType: shot.MIMEType}}}, CamofoxScreenshotOutput{Screenshot: shot}, nil
	}
	var out CamofoxObject
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, CamofoxScreenshotOutput{}, fmt.Errorf("decode CamoFox response: %w", err)
	}
	shot, err := parseScreenshot(out)
	if err != nil {
		return nil, CamofoxScreenshotOutput{}, err
	}
	decoded, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		return nil, CamofoxScreenshotOutput{}, fmt.Errorf("decode CamoFox screenshot: %w", err)
	}
	mime := shot.MIMEType
	if mime == "" {
		mime = "image/png"
	}
	return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.ImageContent{Data: decoded, MIMEType: mime}}}, CamofoxScreenshotOutput{Screenshot: shot}, nil
}
func (c *CamofoxClient) evaluate(ctx context.Context, in CamofoxEvaluateInput) (CamofoxEvaluateOutput, error) {
	if strings.TrimSpace(in.Expression) == "" {
		return CamofoxEvaluateOutput{}, fmt.Errorf("expression is required")
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/evaluate", CamofoxObject{"userId": c.userID, "expression": in.Expression})
	return objectAs[CamofoxEvaluateOutput](out, err)
}
func (c *CamofoxClient) extract(ctx context.Context, in CamofoxExtractInput) (CamofoxExtractOutput, error) {
	if in.Schema.Type != "object" {
		return CamofoxExtractOutput{}, fmt.Errorf("schema.type must be object")
	}
	if in.Schema.Properties == nil {
		return CamofoxExtractOutput{}, fmt.Errorf("schema.properties is required")
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/extract", CamofoxObject{"userId": c.userID, "schema": in.Schema})
	return objectAs[CamofoxExtractOutput](out, err)
}
func (c *CamofoxClient) closeTab(ctx context.Context, in CamofoxTabInput) (CamofoxOKOutput, error) {
	if err := validateTabID(in.TabID); err != nil {
		return CamofoxOKOutput{}, err
	}
	out, err := c.jsonRequest(ctx, http.MethodDelete, c.tabPath(in.TabID, ""), url.Values{"userId": {c.userID}}, nil)
	return objectAs[CamofoxOKOutput](out, err)
}
func (c *CamofoxClient) closeGroup(ctx context.Context, in CamofoxGroupInput) (CamofoxCountOutput, error) {
	if strings.TrimSpace(in.ListItemID) == "" {
		return CamofoxCountOutput{}, fmt.Errorf("listItemId is required")
	}
	out, err := c.jsonRequest(ctx, http.MethodDelete, "/tabs/group/"+url.PathEscape(in.ListItemID), url.Values{"userId": {c.userID}}, nil)
	return objectAs[CamofoxCountOutput](out, err)
}
func (c *CamofoxClient) importCookies(ctx context.Context, in CamofoxImportCookiesInput) (CamofoxImportCookiesOutput, error) {
	if len(in.Cookies) == 0 {
		return CamofoxImportCookiesOutput{}, fmt.Errorf("cookies is required")
	}
	if len(in.Cookies) > 500 {
		return CamofoxImportCookiesOutput{}, fmt.Errorf("cookies cannot contain more than 500 items")
	}
	for i, cookie := range in.Cookies {
		if strings.TrimSpace(cookie.Name) == "" || strings.TrimSpace(cookie.Domain) == "" {
			return CamofoxImportCookiesOutput{}, fmt.Errorf("cookies[%d].name and domain are required", i)
		}
		if cookie.SameSite != "" && cookie.SameSite != "Strict" && cookie.SameSite != "Lax" && cookie.SameSite != "None" {
			return CamofoxImportCookiesOutput{}, fmt.Errorf("cookies[%d].sameSite must be Strict, Lax, or None", i)
		}
	}
	out, err := c.jsonRequest(ctx, http.MethodPost, c.sessionPath("/cookies"), nil, CamofoxObject{"cookies": in.Cookies})
	return objectAs[CamofoxImportCookiesOutput](out, err)
}
func (c *CamofoxClient) listTraces(ctx context.Context, _ NoInput) (CamofoxListTracesOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodGet, c.sessionPath("/traces"), nil, nil)
	return objectAs[CamofoxListTracesOutput](out, err)
}
func (c *CamofoxClient) downloadTrace(ctx context.Context, in CamofoxTraceInput) (CamofoxBinaryOutput, error) {
	if err := validateTraceFilename(in.Filename); err != nil {
		return CamofoxBinaryOutput{}, err
	}
	resp, err := c.request(ctx, http.MethodGet, c.sessionPath("/traces/"+url.PathEscape(in.Filename)), nil, nil)
	if err != nil {
		return CamofoxBinaryOutput{}, err
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body)
	if err != nil {
		return CamofoxBinaryOutput{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CamofoxBinaryOutput{}, camofoxHTTPError(resp, raw)
	}
	mime := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	return CamofoxBinaryOutput{Filename: in.Filename, MIMEType: mime, Data: base64.StdEncoding.EncodeToString(raw), Bytes: len(raw)}, nil
}
func (c *CamofoxClient) deleteTrace(ctx context.Context, in CamofoxTraceInput) (CamofoxOKOutput, error) {
	if err := validateTraceFilename(in.Filename); err != nil {
		return CamofoxOKOutput{}, err
	}
	out, err := c.jsonRequest(ctx, http.MethodDelete, c.sessionPath("/traces/"+url.PathEscape(in.Filename)), nil, nil)
	return objectAs[CamofoxOKOutput](out, err)
}
func (c *CamofoxClient) destroySession(ctx context.Context, _ NoInput) (CamofoxCountOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodDelete, c.sessionPath(""), nil, nil)
	return objectAs[CamofoxCountOutput](out, err)
}

func (c *CamofoxClient) tabJSON(ctx context.Context, method, tabID, suffix string, body any) (CamofoxObject, error) {
	if err := validateTabID(tabID); err != nil {
		return nil, err
	}
	return c.jsonRequest(ctx, method, c.tabPath(tabID, suffix), nil, body)
}
func (c *CamofoxClient) tabGET(ctx context.Context, tabID, suffix string) (CamofoxObject, error) {
	if err := validateTabID(tabID); err != nil {
		return nil, err
	}
	return c.jsonRequest(ctx, http.MethodGet, c.tabPath(tabID, suffix), url.Values{"userId": {c.userID}}, nil)
}
func objectAs[T any](object CamofoxObject, requestErr error) (T, error) {
	var zero T
	if requestErr != nil {
		return zero, requestErr
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return zero, fmt.Errorf("encode CamoFox response object: %w", err)
	}
	var out T
	if err := json.Unmarshal(encoded, &out); err != nil {
		return zero, fmt.Errorf("decode typed CamoFox response: %w", err)
	}
	return out, nil
}

func (c *CamofoxClient) jsonRequest(ctx context.Context, method, path string, query url.Values, body any) (CamofoxObject, error) {
	resp, err := c.request(ctx, method, path, query, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read CamoFox response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, camofoxHTTPError(resp, raw)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return CamofoxObject{}, nil
	}
	var out CamofoxObject
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode CamoFox response: %w", err)
	}
	return out, nil
}
func (c *CamofoxClient) textRequest(ctx context.Context, method, path string, query url.Values, body any) (string, error) {
	resp, err := c.request(ctx, method, path, query, body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", camofoxHTTPError(resp, raw)
	}
	return string(raw), nil
}
func (c *CamofoxClient) request(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(c.baseURL.Path, "/") + path
	if query != nil {
		endpoint.RawQuery = query.Encode()
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode CamoFox request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("create CamoFox request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, image/png, text/plain, application/zip")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call CamoFox at %s: %w", c.baseURL.Redacted(), err)
	}
	return resp, nil
}
func readLimited(reader io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(reader, maxCamofoxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxCamofoxResponseBytes {
		return nil, fmt.Errorf("CamoFox response exceeds %d bytes", maxCamofoxResponseBytes)
	}
	return raw, nil
}
func imageResult(out CamofoxObject) *sdkmcp.CallToolResult {
	shot, err := parseScreenshot(out)
	if err != nil || shot.Data == "" {
		return nil
	}
	decoded, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		return nil
	}
	mime := shot.MIMEType
	if mime == "" {
		mime = "image/png"
	}
	return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.ImageContent{Data: decoded, MIMEType: mime}}}
}
func parseScreenshot(out CamofoxObject) (CamofoxScreenshot, error) {
	raw, ok := out["screenshot"]
	if !ok {
		return CamofoxScreenshot{}, fmt.Errorf("CamoFox response does not contain screenshot")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return CamofoxScreenshot{}, err
	}
	var shot CamofoxScreenshot
	if err := json.Unmarshal(encoded, &shot); err != nil {
		return CamofoxScreenshot{}, fmt.Errorf("decode CamoFox screenshot object: %w", err)
	}
	if shot.Data == "" {
		return CamofoxScreenshot{}, fmt.Errorf("CamoFox screenshot data is empty")
	}
	return shot, nil
}
func (c *CamofoxClient) tabPath(tabID, suffix string) string {
	return "/tabs/" + url.PathEscape(strings.TrimSpace(tabID)) + suffix
}
func (c *CamofoxClient) sessionPath(suffix string) string {
	return "/sessions/" + url.PathEscape(c.userID) + suffix
}
func validateTabID(tabID string) error {
	if strings.TrimSpace(tabID) == "" {
		return fmt.Errorf("tabId is required")
	}
	return nil
}
func validateTraceFilename(filename string) error {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return fmt.Errorf("filename is required")
	}
	if strings.Contains(filename, "/") || strings.Contains(filename, "\\") || filename == "." || filename == ".." {
		return fmt.Errorf("filename must be a plain trace filename")
	}
	return nil
}
func camofoxHTTPError(resp *http.Response, body []byte) error {
	message := strings.TrimSpace(string(body))
	if len(message) > 1000 {
		message = message[:1000] + "..."
	}
	if message == "" {
		message = http.StatusText(resp.StatusCode)
	}
	return fmt.Errorf("CamoFox returned HTTP %d: %s", resp.StatusCode, message)
}
