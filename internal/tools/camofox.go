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

type CamofoxClientConfig struct {
	URL        string
	AccessKey  string
	APIKey     string
	AdminKey   string
	UserID     string
	SessionKey string
	Timeout    time.Duration
}

type CamofoxClient struct {
	baseURL    *url.URL
	accessKey  string
	apiKey     string
	adminKey   string
	userID     string
	sessionKey string
	httpClient *http.Client
}

func NewCamofoxClient(cfg CamofoxClientConfig) (*CamofoxClient, error) {
	baseURL, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.URL), "/"))
	if err != nil {
		return nil, fmt.Errorf("parse CamoFox URL: %w", err)
	}
	if baseURL.Scheme != "http" && baseURL.Scheme != "https" {
		return nil, fmt.Errorf("CamoFox URL must use http or https")
	}
	if baseURL.Host == "" {
		return nil, fmt.Errorf("CamoFox URL must include a host")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	userID := strings.TrimSpace(cfg.UserID)
	if userID == "" {
		userID = "codeforge"
	}
	sessionKey := strings.TrimSpace(cfg.SessionKey)
	if sessionKey == "" {
		sessionKey = "default"
	}
	return &CamofoxClient{
		baseURL: baseURL, accessKey: strings.TrimSpace(cfg.AccessKey), apiKey: strings.TrimSpace(cfg.APIKey),
		adminKey: strings.TrimSpace(cfg.AdminKey), userID: userID, sessionKey: sessionKey,
		httpClient: &http.Client{Timeout: timeout},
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
	Timeout        int   `json:"timeout,omitempty" jsonschema:"Maximum readiness wait in milliseconds."`
	WaitForNetwork *bool `json:"waitForNetwork,omitempty" jsonschema:"Whether to wait for network quiet. Server default is true."`
	DismissConsent bool  `json:"dismissConsent,omitempty" jsonschema:"Attempt to dismiss common consent dialogs while waiting."`
}

type CamofoxClickInput struct {
	CamofoxTabInput
	Ref      string `json:"ref,omitempty" jsonschema:"Element ref ID, for example e3."`
	Selector string `json:"selector,omitempty" jsonschema:"CSS selector fallback."`
}

type CamofoxTypeInput struct {
	CamofoxTabInput
	Ref        string `json:"ref,omitempty"`
	Selector   string `json:"selector,omitempty"`
	Text       string `json:"text"`
	Mode       string `json:"mode,omitempty" jsonschema:"Typing mode: fill or keyboard. Defaults to fill."`
	Delay      int    `json:"delay,omitempty" jsonschema:"Per-character keyboard delay in milliseconds when mode=keyboard."`
	Submit     bool   `json:"submit,omitempty" jsonschema:"Press Enter after typing."`
	PressEnter bool   `json:"pressEnter,omitempty" jsonschema:"jo-inc alias for submit; press Enter after typing."`
}

type CamofoxPressInput struct {
	CamofoxTabInput
	Key string `json:"key" jsonschema:"Key name such as Enter, Escape, or Tab."`
}

type CamofoxScrollInput struct {
	CamofoxTabInput
	Direction string `json:"direction,omitempty" jsonschema:"Scroll direction: up, down, left, or right. Defaults to down."`
	Amount    int    `json:"amount,omitempty" jsonschema:"Pixels to scroll."`
}

type CamofoxViewportInput struct {
	CamofoxTabInput
	Width  int `json:"width" jsonschema:"Viewport width in pixels, 100 to 4000."`
	Height int `json:"height" jsonschema:"Viewport height in pixels, 100 to 4000."`
}

type CamofoxUploadInput struct {
	CamofoxTabInput
	Paths    []string `json:"paths" jsonschema:"Container-side absolute file paths inside CAMOFOX_UPLOADS_DIR."`
	Ref      string   `json:"ref,omitempty" jsonschema:"Upload trigger element ref. Optional when an input[type=file] already exists."`
	Selector string   `json:"selector,omitempty" jsonschema:"Upload trigger selector. Optional when an input[type=file] already exists."`
	Timeout  int      `json:"timeout,omitempty" jsonschema:"Upload UI wait budget in milliseconds. Server default is 12000."`
}

type CamofoxLinksInput struct {
	CamofoxTabInput
	Limit  int `json:"limit,omitempty" jsonschema:"Maximum links returned. Server default is 50."`
	Offset int `json:"offset,omitempty" jsonschema:"Zero-based pagination offset."`
}

type CamofoxDownloadsInput struct {
	CamofoxTabInput
	IncludeData bool  `json:"includeData,omitempty" jsonschema:"Include base64 file data when within maxBytes."`
	Consume     bool  `json:"consume,omitempty" jsonschema:"Clear captured downloads after returning them."`
	MaxBytes    int64 `json:"maxBytes,omitempty" jsonschema:"Maximum bytes to inline per download when includeData=true."`
}

type CamofoxDownloadsReadInput struct {
	CamofoxTabInput
	IncludeData bool  `json:"includeData,omitempty" jsonschema:"Include base64 file data when within maxBytes."`
	MaxBytes    int64 `json:"maxBytes,omitempty" jsonschema:"Maximum bytes to inline per download when includeData=true."`
}

type CamofoxDownloadsConsumeInput struct {
	CamofoxTabInput
	IncludeData bool  `json:"includeData,omitempty" jsonschema:"Include base64 file data when within maxBytes before clearing captures."`
	MaxBytes    int64 `json:"maxBytes,omitempty" jsonschema:"Maximum bytes to inline per download when includeData=true."`
}

type CamofoxImagesInput struct {
	CamofoxTabInput
	IncludeData bool  `json:"includeData,omitempty" jsonschema:"Include image data URLs when within maxBytes."`
	MaxBytes    int64 `json:"maxBytes,omitempty" jsonschema:"Maximum bytes to inline per image when includeData=true."`
	Limit       int   `json:"limit,omitempty" jsonschema:"Maximum images returned, capped by jo-inc at 20. Server default is 8."`
}

type CamofoxScreenshotInput struct {
	CamofoxTabInput
	FullPage bool `json:"fullPage,omitempty" jsonschema:"Capture the full scrollable page rather than only the viewport."`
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

type CamofoxPressureInput struct {
	MinIdleMS          *int  `json:"minIdleMs,omitempty" jsonschema:"Minimum idle time in milliseconds before a tab is eligible. Defaults to 600000."`
	MaxTabsToClose     *int  `json:"maxTabsToClose,omitempty" jsonschema:"Maximum tabs selected per invocation. Defaults to 4."`
	MinTabsPerSession  *int  `json:"minTabsPerSession,omitempty" jsonschema:"Minimum tabs preserved per session. Defaults to 1."`
	CloseEmptySessions *bool `json:"closeEmptySessions,omitempty" jsonschema:"Whether to close sessions left with zero tabs. Server default is true."`
}

type CamofoxYouTubeTranscriptInput struct {
	URL       string   `json:"url" jsonschema:"YouTube watch, short, embed, or youtu.be URL."`
	Languages []string `json:"languages,omitempty" jsonschema:"Preferred caption language codes. Defaults to en."`
}

type CamofoxStatusOutput struct {
	OK               bool   `json:"ok,omitempty"`
	Enabled          bool   `json:"enabled,omitempty"`
	Running          bool   `json:"running,omitempty"`
	Engine           string `json:"engine,omitempty"`
	BrowserConnected bool   `json:"browserConnected,omitempty"`
	BrowserRunning   bool   `json:"browserRunning,omitempty"`
}

type CamofoxMemoryOutput struct {
	RSSMB       int `json:"rssMb,omitempty"`
	HeapUsedMB  int `json:"heapUsedMb,omitempty"`
	NativeMemMB int `json:"nativeMemMb,omitempty"`
}

type CamofoxHealthOutput struct {
	OK                  bool                `json:"ok,omitempty"`
	Engine              string              `json:"engine,omitempty"`
	BrowserConnected    bool                `json:"browserConnected,omitempty"`
	BrowserRunning      bool                `json:"browserRunning,omitempty"`
	ActiveTabs          int                 `json:"activeTabs,omitempty"`
	ActiveSessions      int                 `json:"activeSessions,omitempty"`
	ConsecutiveFailures int                 `json:"consecutiveFailures,omitempty"`
	Recovering          bool                `json:"recovering,omitempty"`
	Reason              string              `json:"reason,omitempty"`
	Memory              CamofoxMemoryOutput `json:"memory,omitempty"`
	MachineID           string              `json:"machineId,omitempty"`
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
	URL        string             `json:"url,omitempty"`
	Snapshot   string             `json:"snapshot,omitempty"`
	RefsCount  int                `json:"refsCount,omitempty"`
	Truncated  bool               `json:"truncated,omitempty"`
	TotalChars int                `json:"totalChars,omitempty"`
	HasMore    bool               `json:"hasMore,omitempty"`
	NextOffset int                `json:"nextOffset,omitempty"`
	Screenshot *CamofoxScreenshot `json:"screenshot,omitempty"`
}

type CamofoxOKOutput struct {
	OK bool `json:"ok,omitempty"`
}

type CamofoxHistoryOutput struct {
	OK  bool   `json:"ok,omitempty"`
	URL string `json:"url,omitempty"`
}

type CamofoxLink struct {
	URL  string `json:"url,omitempty"`
	Text string `json:"text,omitempty"`
}

type CamofoxPagination struct {
	Total   int  `json:"total,omitempty"`
	Offset  int  `json:"offset,omitempty"`
	Limit   int  `json:"limit,omitempty"`
	HasMore bool `json:"hasMore,omitempty"`
}

type CamofoxLinksOutput struct {
	Links      []CamofoxLink     `json:"links,omitempty"`
	Pagination CamofoxPagination `json:"pagination,omitempty"`
}

type CamofoxDownload struct {
	ID                string `json:"id,omitempty"`
	URL               string `json:"url,omitempty"`
	SuggestedFilename string `json:"suggestedFilename,omitempty"`
	MIMEType          string `json:"mimeType,omitempty"`
	Bytes             int64  `json:"bytes,omitempty"`
	CreatedAt         string `json:"createdAt,omitempty"`
	Failure           any    `json:"failure,omitempty"`
	DataSkipped       string `json:"dataSkipped,omitempty"`
	DataBase64        string `json:"dataBase64,omitempty"`
	ReadError         string `json:"readError,omitempty"`
}

type CamofoxDownloadsOutput struct {
	TabID     string            `json:"tabId,omitempty"`
	Downloads []CamofoxDownload `json:"downloads,omitempty"`
}

type CamofoxImage struct {
	Src         string `json:"src,omitempty"`
	Alt         string `json:"alt,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
	Bytes       int64  `json:"bytes,omitempty"`
	DataURL     string `json:"dataUrl,omitempty"`
	DataSkipped string `json:"dataSkipped,omitempty"`
	FetchError  string `json:"fetchError,omitempty"`
}

type CamofoxImagesOutput struct {
	TabID  string         `json:"tabId,omitempty"`
	Images []CamofoxImage `json:"images,omitempty"`
}

type CamofoxScreenshotOutput struct {
	Screenshot CamofoxScreenshot `json:"screenshot,omitempty"`
}

type CamofoxScreenshot struct {
	Data     string `json:"data,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
}

type CamofoxViewportOutput struct {
	OK     bool `json:"ok,omitempty"`
	Width  int  `json:"width,omitempty"`
	Height int  `json:"height,omitempty"`
}

type CamofoxUploadOutput struct {
	OK            bool     `json:"ok,omitempty"`
	Attached      []string `json:"attached,omitempty"`
	Via           string   `json:"via,omitempty"`
	RefsAvailable bool     `json:"refsAvailable,omitempty"`
}

type CamofoxMetricsOutput struct {
	ContentType string `json:"contentType,omitempty"`
	Text        string `json:"text"`
}

type CamofoxStatsOutput struct {
	TabID          string   `json:"tabId,omitempty"`
	SessionKey     string   `json:"sessionKey,omitempty"`
	ListItemID     string   `json:"listItemId,omitempty"`
	URL            string   `json:"url,omitempty"`
	VisitedURLs    []string `json:"visitedUrls,omitempty"`
	DownloadsCount int      `json:"downloadsCount,omitempty"`
	ToolCalls      int      `json:"toolCalls,omitempty"`
	RefsCount      int      `json:"refsCount,omitempty"`
}

type CamofoxEvaluateOutput struct {
	OK     bool `json:"ok,omitempty"`
	Result any  `json:"result,omitempty"`
}

type CamofoxExtractOutput struct {
	OK   bool           `json:"ok,omitempty"`
	Data map[string]any `json:"data,omitempty"`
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

type BrowserStatusOutput struct {
	Status CamofoxStatusOutput `json:"status"`
	Health CamofoxHealthOutput `json:"health"`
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
	Action         string `json:"action" jsonschema:"Interaction action: wait_ready, wait_for, click, type, press, scroll, hover, scroll_into_view, or viewport."`
	TabID          string `json:"tabId" jsonschema:"Browser tab identifier."`
	Ref            string `json:"ref,omitempty" jsonschema:"Accessibility snapshot element ref."`
	Selector       string `json:"selector,omitempty" jsonschema:"CSS selector fallback."`
	Text           string `json:"text,omitempty" jsonschema:"Text for type, or text to wait for with wait_for."`
	Submit         bool   `json:"submit,omitempty" jsonschema:"Press Enter after typing."`
	PressEnter     bool   `json:"pressEnter,omitempty" jsonschema:"jo-inc alias for submit; press Enter after typing."`
	Mode           string `json:"mode,omitempty" jsonschema:"Typing mode for type: fill or keyboard. Defaults to fill."`
	Delay          int    `json:"delay,omitempty" jsonschema:"Per-character delay in milliseconds for keyboard typing."`
	Key            string `json:"key,omitempty" jsonschema:"Keyboard key for press."`
	Direction      string `json:"direction,omitempty" jsonschema:"Scroll direction: up, down, left, or right."`
	Amount         int    `json:"amount,omitempty" jsonschema:"Scroll distance in pixels."`
	Timeout        int    `json:"timeout,omitempty" jsonschema:"Readiness timeout in milliseconds for wait_ready."`
	WaitForNetwork *bool  `json:"waitForNetwork,omitempty" jsonschema:"Whether wait_ready waits for network quiet. Server default is true."`
	DismissConsent bool   `json:"dismissConsent,omitempty" jsonschema:"Attempt to dismiss common consent dialogs during wait_ready."`
	TimeMS         int    `json:"timeMs,omitempty" jsonschema:"Delay in milliseconds for wait_for."`
	LoadState      string `json:"loadState,omitempty" jsonschema:"Playwright load state for wait_for: load, domcontentloaded, networkidle, or commit."`
	DoubleClick    bool   `json:"doubleClick,omitempty"`
	Width          int    `json:"width,omitempty" jsonschema:"Viewport width for viewport, 100 to 4000."`
	Height         int    `json:"height,omitempty" jsonschema:"Viewport height for viewport, 100 to 4000."`
}

type BrowserActOutput struct {
	Action string        `json:"action"`
	Result CamofoxObject `json:"result"`
}

type BrowserCloseInput struct {
	Scope      string `json:"scope" jsonschema:"Close scope: tab, group, or session."`
	TabID      string `json:"tabId,omitempty" jsonschema:"Required when scope is tab."`
	ListItemID string `json:"listItemId,omitempty" jsonschema:"Required when scope is group."`
}

type BrowserCloseOutput struct {
	Scope string `json:"scope"`
	OK    bool   `json:"ok,omitempty"`
}

type BrowserReadInput struct {
	Action             string                `json:"action" jsonschema:"Read action: status, openapi, tabs, snapshot, screenshot, links, images, downloads, stats, extract, traces, trace_download, metrics, pressure_preview, storage_export, vnc_status, or youtube_transcript."`
	TabID              string                `json:"tabId,omitempty"`
	Format             string                `json:"format,omitempty"`
	Offset             int                   `json:"offset,omitempty"`
	IncludeScreenshot  string                `json:"includeScreenshot,omitempty"`
	FullPage           bool                  `json:"fullPage,omitempty"`
	Limit              int                   `json:"limit,omitempty"`
	IncludeData        bool                  `json:"includeData,omitempty"`
	MaxBytes           int64                 `json:"maxBytes,omitempty"`
	Schema             *CamofoxExtractSchema `json:"schema,omitempty"`
	Filename           string                `json:"filename,omitempty"`
	MinIdleMS          *int                  `json:"minIdleMs,omitempty"`
	MaxTabsToClose     *int                  `json:"maxTabsToClose,omitempty"`
	MinTabsPerSession  *int                  `json:"minTabsPerSession,omitempty"`
	CloseEmptySessions *bool                 `json:"closeEmptySessions,omitempty"`
	URL                string                `json:"url,omitempty"`
	Languages          []string              `json:"languages,omitempty"`
}

type BrowserActionInput struct {
	CWDInput
	Action         string          `json:"action" jsonschema:"Browser action: start, tab_create, goto, back, forward, refresh, wait_ready, wait_for, click, type, press, scroll, hover, scroll_into_view, viewport, upload, evaluate, or import_cookies."`
	SessionKey     string          `json:"sessionKey,omitempty"`
	ListItemID     string          `json:"listItemId,omitempty"`
	URL            string          `json:"url,omitempty"`
	Trace          bool            `json:"trace,omitempty"`
	TabID          string          `json:"tabId,omitempty"`
	Macro          string          `json:"macro,omitempty"`
	Query          string          `json:"query,omitempty"`
	Ref            string          `json:"ref,omitempty"`
	Selector       string          `json:"selector,omitempty"`
	Text           string          `json:"text,omitempty"`
	Submit         bool            `json:"submit,omitempty"`
	PressEnter     bool            `json:"pressEnter,omitempty"`
	Mode           string          `json:"mode,omitempty"`
	Delay          int             `json:"delay,omitempty"`
	Key            string          `json:"key,omitempty"`
	Direction      string          `json:"direction,omitempty"`
	Amount         int             `json:"amount,omitempty"`
	Timeout        int             `json:"timeout,omitempty"`
	WaitForNetwork *bool           `json:"waitForNetwork,omitempty"`
	DismissConsent bool            `json:"dismissConsent,omitempty"`
	TimeMS         int             `json:"timeMs,omitempty"`
	LoadState      string          `json:"loadState,omitempty"`
	DoubleClick    bool            `json:"doubleClick,omitempty"`
	Width          int             `json:"width,omitempty"`
	Height         int             `json:"height,omitempty"`
	Paths          []string        `json:"paths,omitempty"`
	Expression     string          `json:"expression,omitempty"`
	Cookies        []CamofoxCookie `json:"cookies,omitempty"`
}

type BrowserAdminInput struct {
	CWDInput
	Action             string `json:"action" jsonschema:"Destructive browser action: stop, downloads_consume, close, trace_delete, pressure_cleanup, or storage_reset."`
	TabID              string `json:"tabId,omitempty"`
	IncludeData        bool   `json:"includeData,omitempty"`
	MaxBytes           int64  `json:"maxBytes,omitempty"`
	Scope              string `json:"scope,omitempty"`
	ListItemID         string `json:"listItemId,omitempty"`
	Filename           string `json:"filename,omitempty"`
	MinIdleMS          *int   `json:"minIdleMs,omitempty"`
	MaxTabsToClose     *int   `json:"maxTabsToClose,omitempty"`
	MinTabsPerSession  *int   `json:"minTabsPerSession,omitempty"`
	CloseEmptySessions *bool  `json:"closeEmptySessions,omitempty"`
}

type BrowserToolOutput struct {
	Action string `json:"action"`
	Result any    `json:"result"`
}

func (r *Registry) registerCamofox(server *mcp.Server) {
	if r.Camofox == nil {
		return
	}
	readSpec := mcp.ToolSpec{Name: "browser_read", Title: "Read browser state", Description: "Use this to read browser status, tabs, page snapshots and media, extracted data, downloads, traces, metrics, storage, VNC status, or YouTube transcripts. Select the operation with action.", ReadOnly: true, OpenWorld: true, InputSchemaTransform: browserReadInputSchema, OutputSchemaTransform: stripNullableSchema}
	mcp.AddContentTool(server, readSpec, r.browserRead)
	actionSpec := mcp.ToolSpec{Name: "browser_action", Title: "Operate browser", Description: "Use this to start the browser, create or navigate tabs, interact with pages, upload files, evaluate JavaScript, or import cookies. Select the operation with action.", OpenWorld: true, InputSchemaTransform: browserActionInputSchema, OutputSchemaTransform: stripNullableSchema}
	mcp.AddTool(server, actionSpec, r.browserAction)
	adminSpec := mcp.ToolSpec{Name: "browser_admin", Title: "Administer browser", Description: "Use this to perform destructive browser operations: stop the browser, consume downloads, close resources, delete traces, clean idle tabs, or reset storage. Select the operation with action.", Destructive: true, OpenWorld: true, InputSchemaTransform: browserAdminInputSchema, OutputSchemaTransform: stripNullableSchema}
	mcp.AddTool(server, adminSpec, r.browserAdmin)

	// jo-inc's deprecated /tabs/open, /navigate, and /snapshot aliases are behaviorally
	// covered by browser_action and browser_read. The deprecated
	// /act route is used only for capabilities that have no canonical route (hover,
	// scroll-into-view, and text/time/load-state waits).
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

func browserReadInputSchema(schema *jsonschema.Schema) {
	stripNullableSchema(schema)
	enumInputSchema("action", "status", "openapi", "tabs", "snapshot", "screenshot", "links", "images", "downloads", "stats", "extract", "traces", "trace_download", "metrics", "pressure_preview", "storage_export", "vnc_status", "youtube_transcript")(schema)
	snapshotInputSchema(schema)
	linksInputSchema(schema)
	imagesInputSchema(schema)
	downloadsInputSchema(schema)
	pressureInputSchema(schema)
	extractInputSchema(schema)
	for _, action := range []string{"snapshot", "screenshot", "links", "images", "downloads", "stats", "extract"} {
		appendConditional(schema, action, &jsonschema.Schema{Required: []string{"tabId"}})
	}
	appendConditional(schema, "extract", &jsonschema.Schema{Required: []string{"schema"}})
	appendConditional(schema, "trace_download", &jsonschema.Schema{Required: []string{"filename"}})
	appendConditional(schema, "youtube_transcript", &jsonschema.Schema{Required: []string{"url"}})
}

func browserActionInputSchema(schema *jsonschema.Schema) {
	stripNullableSchema(schema)
	browserActInputSchema(schema)
	enumInputSchema("action", "start", "tab_create", "goto", "back", "forward", "refresh", "wait_ready", "wait_for", "click", "type", "press", "scroll", "hover", "scroll_into_view", "viewport", "upload", "evaluate", "import_cookies")(schema)
	uploadInputSchema(schema)
	cookiesInputSchema(schema)
	for _, action := range []string{"goto", "back", "forward", "refresh", "wait_ready", "wait_for", "click", "type", "press", "scroll", "hover", "scroll_into_view", "viewport", "upload", "evaluate"} {
		appendConditional(schema, action, &jsonschema.Schema{Required: []string{"tabId"}})
	}
	appendConditional(schema, "upload", &jsonschema.Schema{Required: []string{"paths"}})
	appendConditional(schema, "evaluate", &jsonschema.Schema{Required: []string{"expression"}})
	appendConditional(schema, "import_cookies", &jsonschema.Schema{Required: []string{"cookies"}})
}

func browserAdminInputSchema(schema *jsonschema.Schema) {
	stripNullableSchema(schema)
	enumInputSchema("action", "stop", "downloads_consume", "close", "trace_delete", "pressure_cleanup", "storage_reset")(schema)
	enumInputSchema("scope", "tab", "group", "session")(schema)
	downloadsInputSchema(schema)
	pressureInputSchema(schema)
	appendConditional(schema, "downloads_consume", &jsonschema.Schema{Required: []string{"tabId"}})
	appendConditional(schema, "close", &jsonschema.Schema{Required: []string{"scope"}})
	appendConditional(schema, "trace_delete", &jsonschema.Schema{Required: []string{"filename"}})
}

func browserActInputSchema(schema *jsonschema.Schema) {
	enumInputSchema("action", "wait_ready", "wait_for", "click", "type", "press", "scroll", "hover", "scroll_into_view", "viewport")(schema)
	enumInputSchema("direction", "up", "down", "left", "right")(schema)
	enumInputSchema("mode", "fill", "keyboard")(schema)
	enumInputSchema("loadState", "load", "domcontentloaded", "networkidle", "commit")(schema)
	setNumberBoundsRecursive(schema, "delay", 0, 0)
	setNumberBoundsRecursive(schema, "amount", 0, 0)
	setNumberBoundsRecursive(schema, "timeout", 0, 0)
	setNumberBoundsRecursive(schema, "timeMs", 0, 0)
	setNumberBoundsRecursive(schema, "width", 100, 4000)
	setNumberBoundsRecursive(schema, "height", 100, 4000)
	refOrSelector := func() *jsonschema.Schema {
		return &jsonschema.Schema{AnyOf: []*jsonschema.Schema{{Required: []string{"ref"}}, {Required: []string{"selector"}}}}
	}
	appendConditional(schema, "click", refOrSelector())
	appendConditional(schema, "hover", refOrSelector())
	appendConditional(schema, "scroll_into_view", &jsonschema.Schema{Required: []string{"ref"}})
	appendConditional(schema, "press", &jsonschema.Schema{Required: []string{"key"}})
	appendConditional(schema, "viewport", &jsonschema.Schema{Required: []string{"width", "height"}})
	appendConditional(schema, "wait_for", &jsonschema.Schema{AnyOf: []*jsonschema.Schema{{Required: []string{"timeMs"}}, {Required: []string{"text"}}, {Required: []string{"loadState"}}}})
	typeSchema := &jsonschema.Schema{Required: []string{"text"}}
	keyboard := any("keyboard")
	typeSchema.AllOf = append(typeSchema.AllOf, &jsonschema.Schema{
		If:   &jsonschema.Schema{Not: &jsonschema.Schema{Required: []string{"mode"}, Properties: map[string]*jsonschema.Schema{"mode": {Const: &keyboard}}}},
		Then: refOrSelector(),
	})
	appendConditional(schema, "type", typeSchema)
}

func linksInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "limit", 0, 0)
	setNumberBoundsRecursive(schema, "offset", 0, 0)
}

func imagesInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "limit", 0, 20)
	setNumberBoundsRecursive(schema, "maxBytes", 0, 0)
}

func downloadsInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "maxBytes", 0, 0)
}

func uploadInputSchema(schema *jsonschema.Schema) {
	setMinItemsRecursive(schema, "paths", 1)
	setNumberBoundsRecursive(schema, "timeout", 0, 0)
}

func pressureInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "minIdleMs", 0, 0)
	setNumberBoundsRecursive(schema, "maxTabsToClose", 0, 0)
	setNumberBoundsRecursive(schema, "minTabsPerSession", 0, 0)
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

func (r *Registry) browserRead(ctx context.Context, in BrowserReadInput) (*sdkmcp.CallToolResult, BrowserToolOutput, error) {
	output := func(value any, err error) (*sdkmcp.CallToolResult, BrowserToolOutput, error) {
		return nil, BrowserToolOutput{Action: in.Action, Result: value}, err
	}
	tab := CamofoxTabInput{TabID: in.TabID}
	switch in.Action {
	case "status":
		value, err := r.Camofox.browserStatus(ctx, NoInput{})
		return output(value, err)
	case "openapi":
		value, err := r.Camofox.openAPI(ctx, NoInput{})
		return output(value, err)
	case "tabs":
		value, err := r.Camofox.listTabs(ctx, NoInput{})
		return output(value, err)
	case "snapshot":
		content, value, err := r.Camofox.snapshot(ctx, CamofoxSnapshotInput{CamofoxTabInput: tab, Format: in.Format, Offset: in.Offset, IncludeScreenshot: in.IncludeScreenshot})
		return content, BrowserToolOutput{Action: in.Action, Result: value}, err
	case "screenshot":
		content, value, err := r.Camofox.screenshot(ctx, CamofoxScreenshotInput{CamofoxTabInput: tab, FullPage: in.FullPage})
		return content, BrowserToolOutput{Action: in.Action, Result: value}, err
	case "links":
		value, err := r.Camofox.links(ctx, CamofoxLinksInput{CamofoxTabInput: tab, Limit: in.Limit, Offset: in.Offset})
		return output(value, err)
	case "images":
		value, err := r.Camofox.images(ctx, CamofoxImagesInput{CamofoxTabInput: tab, IncludeData: in.IncludeData, MaxBytes: in.MaxBytes, Limit: in.Limit})
		return output(value, err)
	case "downloads":
		value, err := r.Camofox.downloads(ctx, CamofoxDownloadsInput{CamofoxTabInput: tab, IncludeData: in.IncludeData, MaxBytes: in.MaxBytes})
		return output(value, err)
	case "stats":
		value, err := r.Camofox.stats(ctx, tab)
		return output(value, err)
	case "extract":
		if in.Schema == nil {
			return output(nil, fmt.Errorf("schema is required for action=extract"))
		}
		value, err := r.Camofox.extract(ctx, CamofoxExtractInput{CamofoxTabInput: tab, Schema: *in.Schema})
		return output(value, err)
	case "traces":
		value, err := r.Camofox.listTraces(ctx, NoInput{})
		return output(value, err)
	case "trace_download":
		value, err := r.Camofox.downloadTrace(ctx, CamofoxTraceInput{Filename: in.Filename})
		return output(value, err)
	case "metrics":
		value, err := r.Camofox.metrics(ctx, NoInput{})
		return output(value, err)
	case "pressure_preview":
		value, err := r.Camofox.pressurePreview(ctx, CamofoxPressureInput{MinIdleMS: in.MinIdleMS, MaxTabsToClose: in.MaxTabsToClose, MinTabsPerSession: in.MinTabsPerSession, CloseEmptySessions: in.CloseEmptySessions})
		return output(value, err)
	case "storage_export":
		value, err := r.Camofox.exportStorageState(ctx, NoInput{})
		return output(value, err)
	case "vnc_status":
		value, err := r.Camofox.vncStatus(ctx, NoInput{})
		return output(value, err)
	case "youtube_transcript":
		value, err := r.Camofox.youtubeTranscript(ctx, CamofoxYouTubeTranscriptInput{URL: in.URL, Languages: in.Languages})
		return output(value, err)
	default:
		return output(nil, fmt.Errorf("unsupported browser_read action %q", in.Action))
	}
}

func (r *Registry) browserAction(ctx context.Context, in BrowserActionInput) (BrowserToolOutput, error) {
	if err := r.requireBuildMode(ctx, in.CWD, "browser_action action="+in.Action); err != nil {
		return BrowserToolOutput{}, err
	}
	output := func(value any, err error) (BrowserToolOutput, error) {
		return BrowserToolOutput{Action: in.Action, Result: value}, err
	}
	tab := CamofoxTabInput{TabID: in.TabID}
	switch in.Action {
	case "start":
		value, err := r.Camofox.start(ctx, NoInput{})
		return output(value, err)
	case "tab_create":
		value, err := r.Camofox.createTab(ctx, CamofoxCreateTabInput{SessionKey: in.SessionKey, ListItemID: in.ListItemID, URL: in.URL, Trace: in.Trace})
		return output(value, err)
	case "goto", "back", "forward", "refresh":
		value, err := r.Camofox.browserNavigate(ctx, BrowserNavigateInput{Action: in.Action, TabID: in.TabID, URL: in.URL, Macro: in.Macro, Query: in.Query, SessionKey: in.SessionKey, ListItemID: in.ListItemID})
		return output(value, err)
	case "wait_ready", "wait_for", "click", "type", "press", "scroll", "hover", "scroll_into_view", "viewport":
		value, err := r.Camofox.browserAct(ctx, BrowserActInput{
			Action: in.Action, TabID: in.TabID, Ref: in.Ref, Selector: in.Selector, Text: in.Text,
			Submit: in.Submit, PressEnter: in.PressEnter, Mode: in.Mode, Delay: in.Delay,
			Key: in.Key, Direction: in.Direction, Amount: in.Amount, Timeout: in.Timeout,
			WaitForNetwork: in.WaitForNetwork, DismissConsent: in.DismissConsent, TimeMS: in.TimeMS,
			LoadState: in.LoadState, DoubleClick: in.DoubleClick, Width: in.Width, Height: in.Height,
		})
		return output(value, err)
	case "upload":
		value, err := r.Camofox.upload(ctx, CamofoxUploadInput{CamofoxTabInput: tab, Paths: in.Paths, Ref: in.Ref, Selector: in.Selector, Timeout: in.Timeout})
		return output(value, err)
	case "evaluate":
		value, err := r.Camofox.evaluate(ctx, CamofoxEvaluateInput{CamofoxTabInput: tab, Expression: in.Expression})
		return output(value, err)
	case "import_cookies":
		value, err := r.Camofox.importCookies(ctx, CamofoxImportCookiesInput{Cookies: in.Cookies})
		return output(value, err)
	default:
		return output(nil, fmt.Errorf("unsupported browser_action action %q", in.Action))
	}
}

func (r *Registry) browserAdmin(ctx context.Context, in BrowserAdminInput) (BrowserToolOutput, error) {
	if err := r.requireBuildMode(ctx, in.CWD, "browser_admin action="+in.Action); err != nil {
		return BrowserToolOutput{}, err
	}
	output := func(value any, err error) (BrowserToolOutput, error) {
		return BrowserToolOutput{Action: in.Action, Result: value}, err
	}
	switch in.Action {
	case "stop":
		value, err := r.Camofox.stop(ctx, NoInput{})
		return output(value, err)
	case "downloads_consume":
		value, err := r.Camofox.downloads(ctx, CamofoxDownloadsInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, IncludeData: in.IncludeData, Consume: true, MaxBytes: in.MaxBytes})
		return output(value, err)
	case "close":
		value, err := r.Camofox.browserClose(ctx, BrowserCloseInput{Scope: in.Scope, TabID: in.TabID, ListItemID: in.ListItemID})
		return output(value, err)
	case "trace_delete":
		value, err := r.Camofox.deleteTrace(ctx, CamofoxTraceInput{Filename: in.Filename})
		return output(value, err)
	case "pressure_cleanup":
		value, err := r.Camofox.pressureCleanup(ctx, CamofoxPressureInput{MinIdleMS: in.MinIdleMS, MaxTabsToClose: in.MaxTabsToClose, MinTabsPerSession: in.MinTabsPerSession, CloseEmptySessions: in.CloseEmptySessions})
		return output(value, err)
	case "storage_reset":
		value, err := r.Camofox.resetStorageState(ctx, NoInput{})
		return output(value, err)
	default:
		return output(nil, fmt.Errorf("unsupported browser_admin action %q", in.Action))
	}
}

func (c *CamofoxClient) browserStatus(ctx context.Context, _ NoInput) (BrowserStatusOutput, error) {
	status, err := c.status(ctx, NoInput{})
	if err != nil {
		return BrowserStatusOutput{}, err
	}
	health, err := c.health(ctx, NoInput{})
	if err != nil {
		return BrowserStatusOutput{}, err
	}
	return BrowserStatusOutput{Status: status, Health: health}, nil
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
	case "wait_ready":
		var out CamofoxObject
		out, err = c.waitReady(ctx, CamofoxWaitInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Timeout: in.Timeout, WaitForNetwork: in.WaitForNetwork, DismissConsent: in.DismissConsent})
		result = out
	case "wait_for":
		if in.TimeMS < 0 {
			return BrowserActOutput{}, fmt.Errorf("timeMs cannot be negative")
		}
		if in.TimeMS == 0 && strings.TrimSpace(in.Text) == "" && strings.TrimSpace(in.LoadState) == "" {
			return BrowserActOutput{}, fmt.Errorf("wait_for requires timeMs, text, or loadState")
		}
		if in.LoadState != "" && in.LoadState != "load" && in.LoadState != "domcontentloaded" && in.LoadState != "networkidle" && in.LoadState != "commit" {
			return BrowserActOutput{}, fmt.Errorf("loadState must be load, domcontentloaded, networkidle, or commit")
		}
		result, err = c.legacyAct(ctx, in.TabID, "wait", CamofoxObject{"timeMs": in.TimeMS, "text": in.Text, "loadState": in.LoadState})
	case "click":
		if in.DoubleClick {
			result, err = c.legacyAct(ctx, in.TabID, "click", CamofoxObject{"ref": in.Ref, "selector": in.Selector, "doubleClick": true})
		} else {
			result, err = c.click(ctx, CamofoxClickInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Ref: in.Ref, Selector: in.Selector})
		}
	case "type":
		result, err = c.typeText(ctx, CamofoxTypeInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Ref: in.Ref, Selector: in.Selector, Text: in.Text, Mode: in.Mode, Delay: in.Delay, Submit: in.Submit, PressEnter: in.PressEnter})
	case "press":
		var out CamofoxOKOutput
		out, err = c.press(ctx, CamofoxPressInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Key: in.Key})
		result = structObject(out)
	case "scroll":
		var out CamofoxOKOutput
		out, err = c.scroll(ctx, CamofoxScrollInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Direction: in.Direction, Amount: in.Amount})
		result = structObject(out)
	case "hover":
		if strings.TrimSpace(in.Ref) == "" && strings.TrimSpace(in.Selector) == "" {
			return BrowserActOutput{}, fmt.Errorf("hover requires ref or selector")
		}
		result, err = c.legacyAct(ctx, in.TabID, "hover", CamofoxObject{"ref": in.Ref, "selector": in.Selector})
	case "scroll_into_view":
		if strings.TrimSpace(in.Ref) == "" {
			return BrowserActOutput{}, fmt.Errorf("scroll_into_view requires ref")
		}
		result, err = c.legacyAct(ctx, in.TabID, "scrollIntoView", CamofoxObject{"ref": in.Ref})
	case "viewport":
		var out CamofoxViewportOutput
		out, err = c.viewport(ctx, CamofoxViewportInput{CamofoxTabInput: CamofoxTabInput{TabID: in.TabID}, Width: in.Width, Height: in.Height})
		result = structObject(out)
	default:
		return BrowserActOutput{}, fmt.Errorf("action must be wait_ready, wait_for, click, type, press, scroll, hover, scroll_into_view, or viewport")
	}
	return BrowserActOutput{Action: in.Action, Result: result}, err
}

func (c *CamofoxClient) browserClose(ctx context.Context, in BrowserCloseInput) (BrowserCloseOutput, error) {
	switch in.Scope {
	case "tab":
		out, err := c.closeTab(ctx, CamofoxTabInput{TabID: in.TabID})
		return BrowserCloseOutput{Scope: in.Scope, OK: out.OK}, err
	case "group":
		out, err := c.closeGroup(ctx, CamofoxGroupInput{ListItemID: in.ListItemID})
		return BrowserCloseOutput{Scope: in.Scope, OK: out.OK}, err
	case "session":
		out, err := c.destroySession(ctx, NoInput{})
		return BrowserCloseOutput{Scope: in.Scope, OK: out.OK}, err
	default:
		return BrowserCloseOutput{}, fmt.Errorf("scope must be tab, group, or session")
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
	if c.adminKey == "" {
		return CamofoxStopOutput{}, fmt.Errorf("CODEFORGE_CAMOFOX_ADMIN_KEY is required for jo-inc CamoFox /stop")
	}
	headers := http.Header{"X-Admin-Key": {c.adminKey}}
	out, err := c.jsonRequestWithHeaders(ctx, http.MethodPost, "/stop", nil, nil, headers)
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
func (c *CamofoxClient) waitReady(ctx context.Context, in CamofoxWaitInput) (CamofoxObject, error) {
	if in.Timeout < 0 {
		return nil, fmt.Errorf("timeout cannot be negative")
	}
	body := CamofoxObject{"userId": c.userID}
	if in.Timeout != 0 {
		body["timeout"] = in.Timeout
	}
	if in.WaitForNetwork != nil {
		body["waitForNetwork"] = *in.WaitForNetwork
	}
	if in.DismissConsent {
		body["dismissConsent"] = true
	}
	return c.tabJSON(ctx, http.MethodPost, in.TabID, "/wait", body)
}
func (c *CamofoxClient) click(ctx context.Context, in CamofoxClickInput) (CamofoxObject, error) {
	if strings.TrimSpace(in.Ref) == "" && strings.TrimSpace(in.Selector) == "" {
		return nil, fmt.Errorf("ref or selector is required")
	}
	return c.tabJSON(ctx, http.MethodPost, in.TabID, "/click", CamofoxObject{"userId": c.userID, "ref": in.Ref, "selector": in.Selector})
}
func (c *CamofoxClient) typeText(ctx context.Context, in CamofoxTypeInput) (CamofoxObject, error) {
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = "fill"
	}
	if mode != "fill" && mode != "keyboard" {
		return nil, fmt.Errorf("mode must be fill or keyboard")
	}
	if mode == "fill" && strings.TrimSpace(in.Ref) == "" && strings.TrimSpace(in.Selector) == "" {
		return nil, fmt.Errorf("ref or selector is required for mode=fill")
	}
	if in.Delay < 0 {
		return nil, fmt.Errorf("delay cannot be negative")
	}
	body := CamofoxObject{"userId": c.userID, "ref": in.Ref, "selector": in.Selector, "text": in.Text, "mode": mode, "submit": in.Submit, "pressEnter": in.PressEnter}
	if in.Delay != 0 {
		body["delay"] = in.Delay
	}
	return c.tabJSON(ctx, http.MethodPost, in.TabID, "/type", body)
}
func (c *CamofoxClient) press(ctx context.Context, in CamofoxPressInput) (CamofoxOKOutput, error) {
	if strings.TrimSpace(in.Key) == "" {
		return CamofoxOKOutput{}, fmt.Errorf("key is required")
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/press", CamofoxObject{"userId": c.userID, "key": in.Key})
	return objectAs[CamofoxOKOutput](out, err)
}
func (c *CamofoxClient) scroll(ctx context.Context, in CamofoxScrollInput) (CamofoxOKOutput, error) {
	direction := strings.TrimSpace(in.Direction)
	if direction == "" {
		direction = "down"
	}
	if direction != "up" && direction != "down" && direction != "left" && direction != "right" {
		return CamofoxOKOutput{}, fmt.Errorf("direction must be up, down, left, or right")
	}
	if in.Amount < 0 {
		return CamofoxOKOutput{}, fmt.Errorf("amount cannot be negative")
	}
	body := CamofoxObject{"userId": c.userID, "direction": direction}
	if in.Amount != 0 {
		body["amount"] = in.Amount
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/scroll", body)
	return objectAs[CamofoxOKOutput](out, err)
}
func (c *CamofoxClient) viewport(ctx context.Context, in CamofoxViewportInput) (CamofoxViewportOutput, error) {
	if in.Width < 100 || in.Width > 4000 || in.Height < 100 || in.Height > 4000 {
		return CamofoxViewportOutput{}, fmt.Errorf("width and height must be between 100 and 4000")
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/viewport", CamofoxObject{"userId": c.userID, "width": in.Width, "height": in.Height})
	return objectAs[CamofoxViewportOutput](out, err)
}
func (c *CamofoxClient) upload(ctx context.Context, in CamofoxUploadInput) (CamofoxUploadOutput, error) {
	if err := validateTabID(in.TabID); err != nil {
		return CamofoxUploadOutput{}, err
	}
	if len(in.Paths) == 0 {
		return CamofoxUploadOutput{}, fmt.Errorf("paths is required")
	}
	for i, path := range in.Paths {
		if !strings.HasPrefix(strings.TrimSpace(path), "/") {
			return CamofoxUploadOutput{}, fmt.Errorf("paths[%d] must be an absolute path inside the CamoFox container", i)
		}
	}
	if in.Timeout < 0 {
		return CamofoxUploadOutput{}, fmt.Errorf("timeout cannot be negative")
	}
	body := CamofoxObject{"userId": c.userID, "path": in.Paths, "ref": in.Ref, "selector": in.Selector}
	if in.Timeout != 0 {
		body["timeout"] = in.Timeout
	}
	out, err := c.tabJSON(ctx, http.MethodPost, in.TabID, "/upload", body)
	return objectAs[CamofoxUploadOutput](out, err)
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
func (c *CamofoxClient) links(ctx context.Context, in CamofoxLinksInput) (CamofoxLinksOutput, error) {
	if in.Limit < 0 || in.Offset < 0 {
		return CamofoxLinksOutput{}, fmt.Errorf("limit and offset cannot be negative")
	}
	q := url.Values{}
	if in.Limit > 0 {
		q.Set("limit", fmt.Sprint(in.Limit))
	}
	if in.Offset > 0 {
		q.Set("offset", fmt.Sprint(in.Offset))
	}
	out, err := c.tabGETWithQuery(ctx, in.TabID, "/links", q)
	return objectAs[CamofoxLinksOutput](out, err)
}
func (c *CamofoxClient) downloads(ctx context.Context, in CamofoxDownloadsInput) (CamofoxDownloadsOutput, error) {
	if in.MaxBytes < 0 {
		return CamofoxDownloadsOutput{}, fmt.Errorf("maxBytes cannot be negative")
	}
	q := url.Values{}
	if in.IncludeData {
		q.Set("includeData", "true")
	}
	if in.Consume {
		q.Set("consume", "true")
	}
	if in.MaxBytes > 0 {
		q.Set("maxBytes", fmt.Sprint(in.MaxBytes))
	}
	out, err := c.tabGETWithQuery(ctx, in.TabID, "/downloads", q)
	return objectAs[CamofoxDownloadsOutput](out, err)
}
func (c *CamofoxClient) images(ctx context.Context, in CamofoxImagesInput) (CamofoxImagesOutput, error) {
	if in.MaxBytes < 0 || in.Limit < 0 {
		return CamofoxImagesOutput{}, fmt.Errorf("maxBytes and limit cannot be negative")
	}
	q := url.Values{}
	if in.IncludeData {
		q.Set("includeData", "true")
	}
	if in.MaxBytes > 0 {
		q.Set("maxBytes", fmt.Sprint(in.MaxBytes))
	}
	if in.Limit > 0 {
		q.Set("limit", fmt.Sprint(in.Limit))
	}
	out, err := c.tabGETWithQuery(ctx, in.TabID, "/images", q)
	return objectAs[CamofoxImagesOutput](out, err)
}
func (c *CamofoxClient) stats(ctx context.Context, in CamofoxTabInput) (CamofoxStatsOutput, error) {
	out, err := c.tabGET(ctx, in.TabID, "/stats")
	return objectAs[CamofoxStatsOutput](out, err)
}
func (c *CamofoxClient) screenshot(ctx context.Context, in CamofoxScreenshotInput) (*sdkmcp.CallToolResult, CamofoxScreenshotOutput, error) {
	if err := validateTabID(in.TabID); err != nil {
		return nil, CamofoxScreenshotOutput{}, err
	}
	q := url.Values{"userId": {c.userID}}
	if in.FullPage {
		q.Set("fullPage", "true")
	}
	resp, err := c.request(ctx, http.MethodGet, c.tabPath(in.TabID, "/screenshot"), q, nil)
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
func (c *CamofoxClient) closeGroup(ctx context.Context, in CamofoxGroupInput) (CamofoxOKOutput, error) {
	if strings.TrimSpace(in.ListItemID) == "" {
		return CamofoxOKOutput{}, fmt.Errorf("listItemId is required")
	}
	out, err := c.jsonRequest(ctx, http.MethodDelete, "/tabs/group/"+url.PathEscape(in.ListItemID), url.Values{"userId": {c.userID}}, nil)
	return objectAs[CamofoxOKOutput](out, err)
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
	var headers http.Header
	if c.apiKey != "" {
		headers = http.Header{"Authorization": {"Bearer " + c.apiKey}}
	}
	out, err := c.jsonRequestWithHeaders(ctx, http.MethodPost, c.sessionPath("/cookies"), nil, CamofoxObject{"cookies": in.Cookies}, headers)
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
func (c *CamofoxClient) destroySession(ctx context.Context, _ NoInput) (CamofoxOKOutput, error) {
	out, err := c.jsonRequest(ctx, http.MethodDelete, c.sessionPath(""), nil, nil)
	return objectAs[CamofoxOKOutput](out, err)
}

func (c *CamofoxClient) legacyAct(ctx context.Context, tabID, kind string, params CamofoxObject) (CamofoxObject, error) {
	if err := validateTabID(tabID); err != nil {
		return nil, err
	}
	body := CamofoxObject{"userId": c.userID, "targetId": tabID, "kind": kind}
	for key, value := range params {
		body[key] = value
	}
	return c.jsonRequest(ctx, http.MethodPost, "/act", nil, body)
}

func (c *CamofoxClient) metrics(ctx context.Context, _ NoInput) (CamofoxMetricsOutput, error) {
	resp, err := c.request(ctx, http.MethodGet, "/metrics", nil, nil)
	if err != nil {
		return CamofoxMetricsOutput{}, err
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body)
	if err != nil {
		return CamofoxMetricsOutput{}, fmt.Errorf("read CamoFox metrics: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CamofoxMetricsOutput{}, camofoxHTTPError(resp, raw)
	}
	return CamofoxMetricsOutput{ContentType: strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]), Text: string(raw)}, nil
}

func (c *CamofoxClient) pressurePreview(ctx context.Context, in CamofoxPressureInput) (CamofoxObject, error) {
	return c.pressure(ctx, in, true)
}

func (c *CamofoxClient) pressureCleanup(ctx context.Context, in CamofoxPressureInput) (CamofoxObject, error) {
	return c.pressure(ctx, in, false)
}

func (c *CamofoxClient) pressure(ctx context.Context, in CamofoxPressureInput, dryRun bool) (CamofoxObject, error) {
	body := CamofoxObject{"dryRun": dryRun}
	for name, value := range map[string]*int{
		"minIdleMs": in.MinIdleMS, "maxTabsToClose": in.MaxTabsToClose, "minTabsPerSession": in.MinTabsPerSession,
	} {
		if value == nil {
			continue
		}
		if *value < 0 {
			return nil, fmt.Errorf("%s cannot be negative", name)
		}
		body[name] = *value
	}
	if in.CloseEmptySessions != nil {
		body["closeEmptySessions"] = *in.CloseEmptySessions
	}
	return c.jsonRequest(ctx, http.MethodPost, "/pressure/cleanup", nil, body)
}

func (c *CamofoxClient) exportStorageState(ctx context.Context, _ NoInput) (CamofoxObject, error) {
	return c.jsonRequest(ctx, http.MethodGet, c.sessionPath("/storage_state"), nil, nil)
}

func (c *CamofoxClient) resetStorageState(ctx context.Context, _ NoInput) (CamofoxObject, error) {
	return c.jsonRequest(ctx, http.MethodDelete, c.sessionPath("/storage_state"), nil, nil)
}

func (c *CamofoxClient) vncStatus(ctx context.Context, _ NoInput) (CamofoxObject, error) {
	return c.jsonRequest(ctx, http.MethodGet, "/vnc/status", nil, nil)
}

func (c *CamofoxClient) youtubeTranscript(ctx context.Context, in CamofoxYouTubeTranscriptInput) (CamofoxObject, error) {
	if strings.TrimSpace(in.URL) == "" {
		return nil, fmt.Errorf("url is required")
	}
	body := CamofoxObject{"url": in.URL}
	if len(in.Languages) > 0 {
		body["languages"] = in.Languages
	}
	return c.jsonRequest(ctx, http.MethodPost, "/youtube/transcript", nil, body)
}

func (c *CamofoxClient) openAPI(ctx context.Context, _ NoInput) (CamofoxObject, error) {
	return c.jsonRequest(ctx, http.MethodGet, "/openapi.json", nil, nil)
}

func (c *CamofoxClient) tabJSON(ctx context.Context, method, tabID, suffix string, body any) (CamofoxObject, error) {
	if err := validateTabID(tabID); err != nil {
		return nil, err
	}
	return c.jsonRequest(ctx, method, c.tabPath(tabID, suffix), nil, body)
}
func (c *CamofoxClient) tabGET(ctx context.Context, tabID, suffix string) (CamofoxObject, error) {
	return c.tabGETWithQuery(ctx, tabID, suffix, nil)
}

func (c *CamofoxClient) tabGETWithQuery(ctx context.Context, tabID, suffix string, query url.Values) (CamofoxObject, error) {
	if err := validateTabID(tabID); err != nil {
		return nil, err
	}
	if query == nil {
		query = url.Values{}
	}
	query.Set("userId", c.userID)
	return c.jsonRequest(ctx, http.MethodGet, c.tabPath(tabID, suffix), query, nil)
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
	return c.jsonRequestWithHeaders(ctx, method, path, query, body, nil)
}

func (c *CamofoxClient) jsonRequestWithHeaders(ctx context.Context, method, path string, query url.Values, body any, headers http.Header) (CamofoxObject, error) {
	resp, err := c.requestWithHeaders(ctx, method, path, query, body, headers)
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
	return c.requestWithHeaders(ctx, method, path, query, body, nil)
}

func (c *CamofoxClient) requestWithHeaders(ctx context.Context, method, path string, query url.Values, body any, headers http.Header) (*http.Response, error) {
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
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	if req.Header.Get("Authorization") == "" {
		if token := c.bearerToken(); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call CamoFox at %s: %w", c.baseURL.Redacted(), err)
	}
	return resp, nil
}

func (c *CamofoxClient) bearerToken() string {
	if c.accessKey != "" {
		return c.accessKey
	}
	return c.apiKey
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
