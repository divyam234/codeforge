package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/gif"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/divyam234/codeforge/internal/lsp"
	"github.com/divyam234/codeforge/internal/mcp"
	proc "github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/storage"
	"github.com/divyam234/codeforge/internal/workspace"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

type Registry struct {
	Root             string
	RipgrepPath      string
	MaxFileBytes     int64
	MaxSearchResults int
	MaxTreeEntries   int
	AllowDelete      bool
	Store            *storage.Store
	Processes        *proc.Manager
	ForegroundYield  time.Duration
	Camofox          *CamofoxClient
	MCPServer        *mcp.Server

	mu            sync.Mutex
	operationMu   sync.Mutex
	todoCache     map[string]*todoState
	workflowCache map[string]*workflowState
	virtuals      map[string]virtualCapability
}

type todoScope struct {
	ID   string
	Root string
}

type todoState struct {
	todos   []TodoPhase
	status  string
	created time.Time
	updated time.Time
}

type workflowState struct {
	mode       string
	status     string
	planID     string
	title      string
	markdown   string
	created    time.Time
	updated    time.Time
	approvedAt time.Time
	builtAt    time.Time
}

type todoValidationError struct {
	code        string
	message     string
	field       string
	hint        string
	suggestions []TodoInput
}

func (e todoValidationError) Error() string { return e.message }

func asTodoValidationError(err error) (todoValidationError, bool) {
	var validation todoValidationError
	if errors.As(err, &validation) {
		return validation, true
	}
	return todoValidationError{}, false
}

type NoInput struct{}

type CWDInput struct {
	CWD string `json:"cwd,omitempty" jsonschema:"Working directory. Relative paths resolve from the configured workspace root; absolute paths must stay inside it."`
}

type WorkspaceOutput struct {
	WorkspaceRoot      string   `json:"workspace_root"`
	CWD                string   `json:"cwd"`
	CommandPolicy      string   `json:"command_policy,omitempty"`
	AllowedCommands    []string `json:"allowed_commands,omitempty"`
	EnvironmentPolicy  string   `json:"environment_policy,omitempty"`
	AllowedEnvironment []string `json:"allowed_environment,omitempty"`
	StateDB            string   `json:"state_db,omitempty"`
	DeleteEnabled      bool     `json:"delete_enabled,omitempty"`
	EditingWorkflow    string   `json:"editing_workflow,omitempty"`
	CommandWorkflow    string   `json:"command_workflow,omitempty"`
	WorkflowMode       string   `json:"workflow_mode,omitempty"`
	WorkflowStatus     string   `json:"workflow_status,omitempty"`
	ActivePlanID       string   `json:"active_plan_id,omitempty"`
	IsGitRepo          bool     `json:"is_git_repo"`
	RepoRoot           string   `json:"repo_root,omitempty"`
	GitBranch          string   `json:"git_branch,omitempty"`
	GitHead            string   `json:"git_head,omitempty"`
	GitDirty           bool     `json:"git_dirty,omitempty"`
	GitChangedFiles    []string `json:"git_changed_files,omitempty"`
}

type DoctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type DoctorOutput struct {
	CWD                string              `json:"cwd"`
	WorkspaceRoot      string              `json:"workspace_root"`
	EnvironmentPolicy  string              `json:"environment_policy"`
	MCPSDKVersion      string              `json:"mcp_sdk_version"`
	MCPProtocolVersion string              `json:"mcp_protocol_version"`
	Checks             []DoctorCheck       `json:"checks"`
	MCPContract        *mcp.SelfTestResult `json:"mcp_contract,omitempty"`
}

type InstructionsOutput struct {
	CWD          string            `json:"cwd"`
	Instructions []InstructionFile `json:"instructions"`
	Warnings     []string          `json:"warnings,omitempty"`
}

type InstructionFile struct {
	Path    string `json:"path"`
	Scope   string `json:"scope"`
	Content string `json:"content"`
	Bytes   int    `json:"bytes"`
}

type ReadInput struct {
	CWDInput
	Path          string         `json:"path" jsonschema:"File/directory path, HTTP URL, or cf:// virtual capability URI."`
	StartLine     int            `json:"start_line,omitempty" jsonschema:"Optional first line, one-based. Use line bounds only for files expected to exceed 500 lines; otherwise omit both bounds to read the entire file once."`
	EndLine       int            `json:"end_line,omitempty" jsonschema:"Optional last line, inclusive. Use line bounds only for files expected to exceed 500 lines; otherwise omit both bounds to read the entire file once."`
	Mode          string         `json:"mode,omitempty" jsonschema:"File read mode: hashline or plain. Defaults to hashline."`
	Depth         int            `json:"depth,omitempty" jsonschema:"Directory recursion depth from 0 to 20. Defaults to 2 for directories."`
	MaxEntries    int            `json:"max_entries,omitempty" jsonschema:"Maximum directory entries to return."`
	IncludeHidden bool           `json:"include_hidden,omitempty" jsonschema:"Include hidden files except ignored dependency and VCS directories."`
	Query         string         `json:"query,omitempty" jsonschema:"SQLite query when reading a .db/.sqlite file."`
	Arguments     map[string]any `json:"arguments,omitempty" jsonschema:"Arguments for executing a read-only cf:// capability. Omit to read that capability's docs/schema."`
}

type ReadOutput struct {
	CWD              string                     `json:"cwd"`
	Path             string                     `json:"path"`
	Type             string                     `json:"type"`
	File             *workspace.ReadResult      `json:"file,omitempty"`
	Entries          []workspace.TreeEntry      `json:"entries,omitempty"`
	Content          string                     `json:"content,omitempty"`
	Tables           []string                   `json:"tables,omitempty"`
	Rows             []map[string]any           `json:"rows,omitempty"`
	Capabilities     []VirtualCapabilitySummary `json:"capabilities,omitempty"`
	Capability       *VirtualCapabilityInfo     `json:"capability,omitempty"`
	CapabilityResult *VirtualCapabilityResult   `json:"capability_result,omitempty"`
	Truncated        bool                       `json:"truncated,omitempty"`
}

type PublishImageInput struct {
	CWDInput
	Path string `json:"path" jsonschema:"Image path relative to cwd, or an absolute local path. Supported formats: PNG, JPEG, WebP, and non-animated GIF."`
}

type PublishImageOutput struct {
	CWD      string `json:"cwd"`
	Path     string `json:"path"`
	MIMEType string `json:"mime_type"`
	Bytes    int    `json:"bytes"`
}

type WriteInput struct {
	CWDInput
	Path             string `json:"path"`
	Content          string `json:"content"`
	ExpectedSnapshot string `json:"expected_snapshot,omitempty"`
	CreateOnly       bool   `json:"create_only,omitempty"`
	OperationID      string `json:"operation_id,omitempty" jsonschema:"Optional retry identity. Reusing the same ID with identical input replays the prior successful result for up to 24 hours."`
}

type WriteOutput struct {
	CWD              string                   `json:"cwd"`
	Type             string                   `json:"type"`
	Result           workspace.WriteResult    `json:"result,omitempty"`
	Archive          map[string]any           `json:"archive,omitempty"`
	SQLite           map[string]any           `json:"sqlite,omitempty"`
	CapabilityResult *VirtualCapabilityResult `json:"capability_result,omitempty"`
	OperationID      string                   `json:"operation_id,omitempty"`
	Replayed         bool                     `json:"replayed,omitempty"`
}

type AstGrepInput struct {
	CWDInput
	Pattern string   `json:"pat" jsonschema:"AST pattern."`
	Paths   []string `json:"paths" jsonschema:"Files, directories, or globs to search."`
	Skip    int      `json:"skip,omitempty"`
}

type AstGrepOutput struct {
	CWD    string `json:"cwd"`
	Output string `json:"output"`
}

type AstEditOp struct {
	Pattern string `json:"pat"`
	Out     string `json:"out"`
}

type AstEditInput struct {
	CWDInput
	Ops         []AstEditOp `json:"ops"`
	Paths       []string    `json:"paths"`
	Apply       bool        `json:"apply,omitempty" jsonschema:"Apply changes. Defaults to false for preview."`
	OperationID string      `json:"operation_id,omitempty" jsonschema:"Optional retry identity used only when apply=true."`
}

type AstEditOutput struct {
	CWD         string `json:"cwd"`
	Applied     bool   `json:"applied"`
	Output      string `json:"output"`
	OperationID string `json:"operation_id,omitempty"`
	Replayed    bool   `json:"replayed,omitempty"`
}

type TodoInput struct {
	CWDInput
	Op          string     `json:"op" jsonschema:"Todo operation: set, init, view, start, done, drop, rm, append, archive."`
	Todos       []TodoSet  `json:"todos,omitempty" jsonschema:"Full replacement todo list for op=set."`
	List        []TodoSeed `json:"list,omitempty"`
	Phase       string     `json:"phase,omitempty"`
	Task        string     `json:"task,omitempty"`
	Items       []string   `json:"items,omitempty"`
	OperationID string     `json:"operation_id,omitempty" jsonschema:"Optional retry identity for mutating operations."`
}

type TodoSet struct {
	Content  string `json:"content" jsonschema:"Brief description of the task."`
	Status   string `json:"status" jsonschema:"Task status: pending, in_progress, completed, cancelled, or abandoned."`
	Priority string `json:"priority,omitempty" jsonschema:"Priority: high, medium, or low."`
	Phase    string `json:"phase,omitempty" jsonschema:"Optional phase/group. Defaults to Todos."`
}

type TodoSeed struct {
	Phase string   `json:"phase"`
	Items []string `json:"items"`
}

type TodoPhase struct {
	Phase string     `json:"phase"`
	Items []TodoItem `json:"items,omitempty"`
}

type TodoItem struct {
	Text     string `json:"text"`
	Status   string `json:"status"`
	Priority string `json:"priority,omitempty"`
}

type TodoOutput struct {
	Op             string      `json:"op"`
	Status         string      `json:"status"`
	Applied        bool        `json:"applied"`
	Phases         []TodoPhase `json:"phases"`
	Todos          []TodoSet   `json:"todos,omitempty"`
	CompletedTasks []string    `json:"completed_tasks,omitempty"`
	Warnings       []string    `json:"warnings,omitempty"`
	Error          *TodoError  `json:"error,omitempty"`
	SuggestedCalls []TodoInput `json:"suggested_calls,omitempty"`
	CreatedAt      string      `json:"created_at,omitempty"`
	UpdatedAt      string      `json:"updated_at,omitempty"`
	AgeSeconds     int64       `json:"age_seconds,omitempty"`
	Stale          bool        `json:"stale"`
	Summary        string      `json:"summary"`
	OperationID    string      `json:"operation_id,omitempty"`
	Replayed       bool        `json:"replayed,omitempty"`
}

type TodoError struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	Field       string `json:"field,omitempty"`
	Hint        string `json:"hint,omitempty"`
	Recoverable bool   `json:"recoverable"`
}

type EditInput struct {
	CWDInput
	Path        string               `json:"path" jsonschema:"Existing UTF-8 text file relative to cwd."`
	Snapshot    string               `json:"snapshot" jsonschema:"Exact snapshot returned by the latest hashline read of this file."`
	Edits       []workspace.HashEdit `json:"edits" jsonschema:"One or more non-overlapping edits against the same snapshot; they are applied atomically."`
	OperationID string               `json:"operation_id,omitempty" jsonschema:"Optional retry identity. Reusing the same ID with identical input replays the prior successful result for up to 24 hours."`
}

type EditOutput struct {
	CWD         string               `json:"cwd"`
	Result      workspace.EditResult `json:"result"`
	OperationID string               `json:"operation_id,omitempty"`
	Replayed    bool                 `json:"replayed,omitempty"`
}

type FindInput struct {
	CWDInput
	Pattern        string   `json:"pattern" jsonschema:"Glob pattern such as **/*.go."`
	Path           string   `json:"path,omitempty" jsonschema:"Starting directory relative to cwd, or an absolute path for read-only inspection."`
	ExcludeGlobs   []string `json:"exclude_globs,omitempty" jsonschema:"Glob patterns to exclude from results."`
	IncludeHidden  bool     `json:"include_hidden,omitempty" jsonschema:"Include hidden paths except permanent VCS and dependency exclusions."`
	IncludeIgnored bool     `json:"include_ignored,omitempty" jsonschema:"Include paths excluded by ignore files when the ripgrep backend is available."`
	MaxResults     int      `json:"max_results,omitempty" jsonschema:"Maximum paths to return; results report whether more were available."`
}

type FindOutput struct {
	CWD       string   `json:"cwd"`
	Paths     []string `json:"paths"`
	Truncated bool     `json:"truncated"`
	Backend   string   `json:"backend"`
	Warnings  []string `json:"warnings,omitempty"`
}

type SearchInput struct {
	CWDInput
	Query          string   `json:"query" jsonschema:"Literal text by default, or a regular expression when regex is true."`
	Path           string   `json:"path,omitempty" jsonschema:"Starting path relative to cwd, or an absolute path for read-only inspection."`
	Glob           string   `json:"glob,omitempty" jsonschema:"Optional include glob such as **/*.go."`
	ExcludeGlobs   []string `json:"exclude_globs,omitempty" jsonschema:"Glob patterns to exclude from search."`
	Regex          bool     `json:"regex,omitempty" jsonschema:"Interpret query as a regular expression instead of literal text."`
	CaseSensitive  bool     `json:"case_sensitive,omitempty" jsonschema:"Match case exactly. Defaults to case-insensitive search."`
	Word           bool     `json:"word,omitempty" jsonschema:"Require the match to be bounded as a whole word."`
	IncludeHidden  bool     `json:"include_hidden,omitempty" jsonschema:"Include hidden paths except permanent VCS and dependency exclusions."`
	IncludeIgnored bool     `json:"include_ignored,omitempty" jsonschema:"Include files excluded by ignore files when the ripgrep backend is available."`
	MaxResults     int      `json:"max_results,omitempty" jsonschema:"Maximum matching lines to return; results report whether more were available."`
}

type SearchOutput struct {
	CWD       string                  `json:"cwd"`
	Matches   []workspace.SearchMatch `json:"matches"`
	Truncated bool                    `json:"truncated"`
	Backend   string                  `json:"backend"`
	Warnings  []string                `json:"warnings,omitempty"`
}

type BashInput struct {
	CWDInput
	Command        string            `json:"command,omitempty" jsonschema:"Shell command. Prefer argv unless shell syntax is required."`
	Argv           []string          `json:"argv,omitempty" jsonschema:"Executable followed by arguments."`
	Environment    map[string]string `json:"environment,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	YieldTimeMS    int               `json:"yield_time_ms,omitempty" jsonschema:"How long to wait synchronously before promoting to a background job; maximum 30000."`
}

type JobInput struct {
	CWDInput
	Action         string               `json:"action" jsonschema:"Job action routed from job_status or job_control."`
	ID             string               `json:"id,omitempty" jsonschema:"Retained process session ID or stable name."`
	Name           string               `json:"name,omitempty"`
	Cursor         int64                `json:"cursor,omitempty"`
	Command        string               `json:"command,omitempty"`
	Argv           []string             `json:"argv,omitempty"`
	Environment    map[string]string    `json:"environment,omitempty"`
	TimeoutSeconds int                  `json:"timeout_seconds,omitempty"`
	Ready          *proc.ReadyCondition `json:"ready,omitempty"`
	Restart        string               `json:"restart,omitempty"`
	For            string               `json:"for,omitempty"`
	Pattern        string               `json:"pattern,omitempty"`
	Input          string               `json:"input,omitempty"`
	CloseAfter     bool                 `json:"close_after,omitempty"`
	Signal         string               `json:"signal,omitempty"`
}

type JobOutput struct {
	Action    string                `json:"action"`
	Started   *proc.StartResult     `json:"started,omitempty"`
	Poll      *proc.PollResult      `json:"poll,omitempty"`
	Wait      *proc.WaitResult      `json:"wait,omitempty"`
	Processes []proc.ProcessSummary `json:"processes,omitempty"`
	Count     int                   `json:"count,omitempty"`
	Written   int                   `json:"written,omitempty"`
	Signal    string                `json:"signal,omitempty"`
	Done      bool                  `json:"done,omitempty"`
}

type PlanInput struct {
	CWDInput
	Op          string   `json:"op,omitempty" jsonschema:"Workflow operation: draft, start, revise, status, approve, build, or reset. Defaults to draft for compatibility."`
	PlanID      string   `json:"plan_id,omitempty" jsonschema:"Plan id returned by start/status; required when changing a non-active plan."`
	Task        string   `json:"task,omitempty" jsonschema:"User request or desired outcome to plan for; required for op=draft or op=start."`
	Markdown    string   `json:"markdown,omitempty" jsonschema:"Full revised plan markdown for op=revise or explicit content for op=start."`
	Evidence    []string `json:"evidence,omitempty" jsonschema:"Files, commands, diagnostics, docs, or explicit user constraints already inspected."`
	Constraints []string `json:"constraints,omitempty" jsonschema:"Safety limits, compatibility needs, repo conventions, test requirements, or tool-call budget."`
	MaxChars    int      `json:"max_chars,omitempty" jsonschema:"Maximum markdown characters to return. Defaults to 8000."`
	OperationID string   `json:"operation_id,omitempty" jsonschema:"Optional retry identity for persisted plan mutations."`
}

type PlanOutput struct {
	CWD         string   `json:"cwd"`
	Op          string   `json:"op,omitempty"`
	Mode        string   `json:"mode"`
	Status      string   `json:"status"`
	PlanID      string   `json:"plan_id,omitempty"`
	Title       string   `json:"title,omitempty"`
	Markdown    string   `json:"markdown"`
	Chars       int      `json:"chars"`
	Sections    []string `json:"sections"`
	ApprovedAt  string   `json:"approved_at,omitempty"`
	BuiltAt     string   `json:"built_at,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	OperationID string   `json:"operation_id,omitempty"`
	Replayed    bool     `json:"replayed,omitempty"`
}

type LSPInput struct {
	CWDInput
	Action  string `json:"action" jsonschema:"LSP action: status, capabilities, diagnostics, definition, references, hover, symbols, rename, rename_file, code_actions, type_definition, implementation, reload, or request."`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Symbol  string `json:"symbol,omitempty"`
	Query   string `json:"query,omitempty"`
	NewName string `json:"new_name,omitempty"`
	Apply   bool   `json:"apply,omitempty"`
	Timeout int    `json:"timeout,omitempty" jsonschema:"Timeout in milliseconds."`
	Payload string `json:"payload,omitempty"`
}

func (r *Registry) Register(server *mcp.Server) {
	r.MCPServer = server
	r.virtuals = make(map[string]virtualCapability)

	workspaceSpec := readTool("workspace", "Inspect workspace", "Use this when you need the resolved cwd, workspace boundary, Git state, command/environment policy, or workflow mode. Do not use this to load repository instructions or ordinary source files.")
	mcp.AddTool(server, workspaceSpec, r.workspaceInfo)
	mcp.AddTool(server, readTool("instructions", "Load repository instructions", "Use this to load applicable AGENTS.md files for a cwd in broad-to-specific scope order. Call it when starting substantial work or after changing cwd; do not use this to read ordinary documentation."), r.instructions)

	readSpec := openWorldReadTool("read", "Read path, URL, or virtual capability", "Use this for exact files, directories, archives, databases, notebooks, PDFs, HTTP URLs, and cf:// capability discovery. For text files expected to be 500 lines or fewer, omit start_line and end_line and read the entire file once instead of rereading; read cf:// to list virtual capabilities, cf://<name> for docs/schema, and pass arguments to execute read-only virtual capabilities.")
	readSpec.InputSchemaTransform = readInputSchema
	mcp.AddTool(server, readSpec, r.read)
	mcp.AddContentTool(server, readTool("publish_image", "Show a local image", "Use this to make a PNG, JPEG, WebP, or non-animated GIF available for model inspection. The path may be relative to cwd or an absolute local path."), r.publishImage)

	writeSpec := destructiveLocalTool("write", "Create content or execute virtual mutations", "Use this to create or replace a complete file, archive entry, or SQLite row, or execute a mutating cf:// capability by writing a JSON args object to its URI. Use operation_id for retry-safe direct content mutations.")
	writeSpec.InputSchemaTransform = writeInputSchema
	writeSpec.InvokingStatus, writeSpec.InvokedStatus = "Writing content", "Content written"
	mcp.AddTool(server, writeSpec, r.write)
	editSpec := destructiveLocalTool("edit", "Apply anchored file edits", "Use this for atomic hashline-anchored changes to an existing UTF-8 file. Reuse the exact snapshot and line hashes from read, batch known non-overlapping changes, set allow_large_range for replacements over 100 lines, and expect stale inputs are rejected.")
	editSpec.InputSchemaTransform = editInputSchema
	editSpec.InvokingStatus, editSpec.InvokedStatus = "Applying edits", "Edits applied"
	mcp.AddTool(server, editSpec, r.edit)

	findSpec := readTool("find", "Find paths by glob", "Use this when you know a filename or glob pattern but not the exact location. It uses ripgrep when available, respects ignore files, reports truncation, and should be narrowed instead of paging broad results.")
	findSpec.InputSchemaTransform = findInputSchema
	mcp.AddTool(server, findSpec, r.find)
	searchSpec := readTool("search", "Search text content", "Use this to locate literal or regular-expression matches and receive paths, line numbers, and line hashes. It uses ripgrep when available; narrow the path, glob, or query instead of paging broad results, and use cf://ast_grep for structural syntax.")
	searchSpec.InputSchemaTransform = searchInputSchema
	mcp.AddTool(server, searchSpec, r.search)

	bashSpec := destructiveLocalTool("bash", "Run a foreground command", "Use this for normal Git, formatter, generator, migration, test, build, and diagnostic commands in cwd. Exactly one of argv or command is required and argv is preferred. Do not use Python, shell redirection, sed, or similar commands for ad hoc file edits; use write, edit, or cf://ast_rewrite instead. If promoted to background, continue with job_status.")
	bashSpec.InputSchemaTransform = bashInputSchema
	bashSpec.InvokingStatus, bashSpec.InvokedStatus = "Running command", "Command finished"
	mcp.AddTool(server, bashSpec, r.bash)
	jobStatusSpec := readTool("job_status", "Inspect or wait on retained processes", "Use this to list retained processes, poll one by session ID or stable name, or wait for readiness, exit, or an output regex without changing process state. Use job_control for lifecycle mutations and bash for ordinary finite commands.")
	jobStatusSpec.InputSchemaTransform = jobStatusInputSchema
	mcp.AddTool(server, jobStatusSpec, r.jobStatus)
	jobControlSpec := destructiveLocalTool("job_control", "Control retained processes", "Use this only for long-lived retained processes: start with an optional stable name, readiness checks, and restart policy; write stdin; signal the process tree; restart; cancel; or forget completed state. Use job_status for poll/list/wait and bash for ordinary finite commands.")
	jobControlSpec.InputSchemaTransform = jobControlInputSchema
	jobControlSpec.InvokingStatus, jobControlSpec.InvokedStatus = "Managing retained process", "Retained process updated"
	mcp.AddTool(server, jobControlSpec, r.jobControl)

	doctorSpec := readTool("doctor", "Inspect harness health", "Use this to diagnose CodeForge, development-tool availability, runtime health, state storage, browser connectivity, and the MCP tool/skill contract in one structured call.")
	addVirtualCapability(r, doctorSpec, r.doctor)
	astGrepSpec := readTool("ast_grep", "Search code syntax", "Use this when the request depends on code structure rather than plain text, such as locating calls regardless of formatting. It requires ast-grep; use search for ordinary text and find for filenames.")
	astGrepSpec.InputSchemaTransform = astGrepInputSchema
	addVirtualCapability(r, astGrepSpec, r.astGrep)
	astPreviewSpec := readTool("ast_preview", "Preview structural rewrite", "Use this to preview one or more repeated ast-grep rewrites without modifying files. Review the returned rewrite output before executing cf://ast_rewrite, and use edit instead for small anchored changes.")
	astPreviewSpec.InputSchemaTransform = astPreviewInputSchema
	addVirtualCapability(r, astPreviewSpec, r.astPreview)
	astRewriteSpec := destructiveLocalTool("ast_rewrite", "Apply structural rewrite", "Use this to apply repeated ast-grep rewrites after reviewing cf://ast_preview. Provide operation_id when retries are possible, and use edit instead when the change is small and can be anchored precisely.")
	astRewriteSpec.InputSchemaTransform = astRewriteInputSchema
	addVirtualCapability(r, astRewriteSpec, r.astRewrite)
	planDraftSpec := readTool("plan_draft", "Draft a plan", "Use this to produce a read-only implementation plan from inspected evidence and constraints without changing persisted workflow mode. Use cf://plan_control only when the plan should become an active execution gate.")
	planDraftSpec.InputSchemaTransform = planDraftInputSchema
	addVirtualCapability(r, planDraftSpec, r.planDraft)
	planStatusSpec := readTool("plan_status", "Inspect plan status", "Use this to inspect the current persisted plan/build workflow state, active plan identifier, and plan text without changing anything. Use cf://plan_control for workflow transitions.")
	planStatusSpec.InputSchemaTransform = planStatusInputSchema
	addVirtualCapability(r, planStatusSpec, r.planStatus)
	planControlSpec := destructiveLocalTool("plan_control", "Change plan workflow", "Use this to mutate persisted workflow state with action=start, revise, approve, build, or reset. Supply operation_id when a client retry is possible; use cf://plan_status for inspection and cf://plan_draft for a non-persisted draft.")
	planControlSpec.InputSchemaTransform = planControlInputSchema
	addVirtualCapability(r, planControlSpec, r.planControl)
	todoViewSpec := readTool("todo_view", "Inspect execution tasks", "Use this to read persisted multi-step execution tasks for the current repository without changing their status or contents. Use cf://todo_update only when task state must be mutated.")
	addVirtualCapability(r, todoViewSpec, r.todoView)
	todoUpdateSpec := destructiveLocalTool("todo_update", "Update execution tasks", "Use this to mutate persisted execution tasks with action=set, init, start, done, drop, rm, append, or archive. Supply operation_id for retry-safe updates, and use cf://todo_view for read-only inspection.")
	todoUpdateSpec.InputSchemaTransform = todoUpdateInputSchema
	addVirtualCapability(r, todoUpdateSpec, r.todoUpdate)
	lspSpec := readTool("lsp_inspect", "Inspect language tooling", "Use this for detected language tooling, advertised capabilities, and compiler-backed diagnostics. This capability is intentionally read-only; unsupported semantic mutations such as rename are not exposed.")
	lspSpec.InputSchemaTransform = lspInspectInputSchema
	addVirtualCapability(r, lspSpec, r.lspInspect)

	r.registerCamofoxVirtual()
}

func (r *Registry) workspaceInfo(ctx context.Context, input CWDInput) (WorkspaceOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return WorkspaceOutput{}, err
	}
	value := WorkspaceOutput{
		WorkspaceRoot:     r.root(),
		CWD:               ws.Root,
		CommandPolicy:     r.Processes.Policy(),
		EnvironmentPolicy: r.Processes.EnvironmentPolicy(),
		StateDB:           r.stateDB(),
		DeleteEnabled:     ws.AllowDelete,
		EditingWorkflow:   "reuse hashline snapshots and batch anchored changes with edit; use write for complete files; do not use ad hoc commands for file edits",
		CommandWorkflow:   "bash for normal commands; job_control action=start only for long-lived retained processes, optionally with stable names/readiness/restart policy; job_status can poll/list/wait",
	}
	if r.Processes.Policy() == "allowlist" {
		value.AllowedCommands = r.Processes.AllowedCommands()
	}
	if r.Processes.EnvironmentPolicy() == "allowlist" {
		value.AllowedEnvironment = r.Processes.AllowedEnvironment()
	}
	if repoRoot, branch, head, changed, ok := gitWorkspaceState(ctx, ws.Root); ok {
		value.IsGitRepo = true
		value.RepoRoot = repoRoot
		value.GitBranch = branch
		value.GitHead = head
		value.GitChangedFiles = changed
		value.GitDirty = len(changed) > 0
	}
	if scope, err := r.workflowScope(ctx, input.CWD); err == nil {
		if workflow, err := r.loadWorkflowState(ctx, scope.ID); err == nil {
			value.WorkflowMode = workflow.mode
			value.WorkflowStatus = workflow.status
			value.ActivePlanID = workflow.planID
		}
	}
	return value, nil
}

func (r *Registry) doctor(ctx context.Context, input CWDInput) (DoctorOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return DoctorOutput{}, err
	}
	out := DoctorOutput{
		CWD: ws.Root, WorkspaceRoot: r.root(), EnvironmentPolicy: r.Processes.EnvironmentPolicy(),
		MCPSDKVersion: mcp.SDKVersion(), MCPProtocolVersion: mcp.LatestProtocolVersion,
	}
	out.Checks = append(out.Checks, doctorExecutables(ctx)...)
	if shell := r.Processes.Shell(); shell != "" {
		check := DoctorCheck{Name: "shell", Path: shell, Status: "ok"}
		if _, err := os.Stat(shell); err != nil {
			check.Status = "error"
			check.Detail = err.Error()
		}
		out.Checks = append(out.Checks, check)
	}
	if info, err := os.Stat(ws.Root); err != nil {
		out.Checks = append(out.Checks, DoctorCheck{Name: "workspace_permissions", Status: "error", Detail: err.Error()})
	} else {
		status := "ok"
		if info.Mode().Perm()&0o222 == 0 {
			status = "warning"
		}
		out.Checks = append(out.Checks, DoctorCheck{Name: "workspace_permissions", Status: status, Detail: info.Mode().Perm().String()})
	}
	if r.Store != nil {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := r.Store.Ping(checkCtx)
		cancel()
		check := DoctorCheck{Name: "state_db", Path: r.Store.Path(), Status: "ok"}
		if err != nil {
			check.Status = "error"
			check.Detail = err.Error()
		}
		out.Checks = append(out.Checks, check)
	}
	if r.Camofox != nil {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		health, err := r.Camofox.health(checkCtx, NoInput{})
		cancel()
		check := DoctorCheck{Name: "camofox", Status: "ok"}
		if err != nil {
			check.Status = "unavailable"
			check.Detail = err.Error()
		} else {
			check.Detail = fmt.Sprintf("engine=%s browser_connected=%t active_tabs=%d", health.Engine, health.BrowserConnected, health.ActiveTabs)
			if !health.OK {
				check.Status = "warning"
			}
		}
		out.Checks = append(out.Checks, check)
	}
	if r.MCPServer != nil {
		selfTest := r.MCPServer.SelfTest()
		out.MCPContract = &selfTest
		status := "ok"
		if !selfTest.OK {
			status = "error"
		}
		out.Checks = append(out.Checks, DoctorCheck{Name: "mcp_contract", Status: status, Detail: fmt.Sprintf("tools=%d skills=%d", selfTest.ToolCount, selfTest.SkillCount)})
	}
	return out, nil
}

func doctorExecutables(ctx context.Context) []DoctorCheck {
	specs := []struct {
		name string
		args []string
	}{
		{"git", []string{"--version"}}, {"rg", []string{"--version"}}, {"ast-grep", []string{"--version"}},
		{"gopls", []string{"version"}}, {"pdftotext", []string{"-v"}}, {"go", []string{"version"}},
		{"node", []string{"--version"}}, {"python3", []string{"--version"}},
	}
	checks := make([]DoctorCheck, len(specs))
	var wg sync.WaitGroup
	for i, spec := range specs {
		i, spec := i, spec
		wg.Add(1)
		go func() {
			defer wg.Done()
			checks[i] = doctorExecutable(ctx, spec.name, spec.args...)
		}()
	}
	wg.Wait()
	return checks
}

func doctorExecutable(ctx context.Context, name string, args ...string) DoctorCheck {
	path, err := exec.LookPath(name)
	if err != nil {
		return DoctorCheck{Name: name, Status: "missing", Detail: err.Error()}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(checkCtx, path, args...)
	output, err := cmd.CombinedOutput()
	version := strings.TrimSpace(string(output))
	if line, _, ok := strings.Cut(version, "\n"); ok {
		version = strings.TrimSpace(line)
	}
	check := DoctorCheck{Name: name, Path: path, Version: version, Status: "ok"}
	if err != nil {
		check.Status = "error"
		check.Detail = err.Error()
	}
	return check
}

func (r *Registry) instructions(ctx context.Context, input CWDInput) (InstructionsOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return InstructionsOutput{}, err
	}
	files, warnings, err := r.instructionFiles(ctx, ws.Root)
	return InstructionsOutput{CWD: ws.Root, Instructions: files, Warnings: warnings}, err
}

func (r *Registry) stateDB() string {
	if r.Store == nil {
		return ""
	}
	return r.Store.Path()
}

func (r *Registry) read(ctx context.Context, input ReadInput) (ReadOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return ReadOutput{}, err
	}
	if output, handled, err := r.readVirtual(ctx, ws.Root, input); handled {
		return output, err
	}
	if input.Arguments != nil {
		return ReadOutput{}, errors.New("arguments is only valid with cf:// capability paths")
	}
	if isHTTP(input.Path) {
		content, err := readURL(input.Path)
		return ReadOutput{CWD: ws.Root, Path: input.Path, Type: "url", Content: content}, err
	}
	if mapped, ok := r.internalPath(input.Path); ok {
		input.Path = mapped
	}
	if archivePath, entry, ok := splitArchiveTarget(input.Path); ok {
		content, err := readZipEntry(ws, archivePath, entry)
		return ReadOutput{CWD: ws.Root, Path: input.Path, Type: "archive", Content: content}, err
	}
	if isZipPath(input.Path) {
		entries, err := listZipEntries(ws, input.Path)
		return ReadOutput{CWD: ws.Root, Path: input.Path, Type: "archive", Content: strings.Join(entries, "\n")}, err
	}
	if dbPath, selector, ok := splitSQLiteTarget(input.Path); ok || input.Query != "" || isSQLitePath(input.Path) {
		if !ok {
			dbPath = input.Path
		}
		tables, rows, err := readSQLite(ws, dbPath, selector, input.Query)
		return ReadOutput{CWD: ws.Root, Path: input.Path, Type: "sqlite", Tables: tables, Rows: rows}, err
	}
	abs, outsideWorkspace, err := r.resolveReadPath(ws, input.Path)
	if err != nil {
		return ReadOutput{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return ReadOutput{}, err
	}
	if info.IsDir() {
		if input.Depth == 0 {
			input.Depth = 2
		}
		if outsideWorkspace {
			entries, truncated, err := treeAbsolute(abs, input.Depth, input.MaxEntries, input.IncludeHidden, r.MaxFileBytes, r.MaxSearchResults, r.MaxTreeEntries)
			return ReadOutput{CWD: ws.Root, Path: filepath.ToSlash(input.Path), Type: "directory", Entries: entries, Truncated: truncated}, err
		}
		entries, truncated, err := ws.Tree(input.Path, input.Depth, input.MaxEntries, input.IncludeHidden)
		return ReadOutput{CWD: ws.Root, Path: filepath.ToSlash(input.Path), Type: "directory", Entries: entries, Truncated: truncated}, err
	}
	if strings.HasSuffix(strings.ToLower(input.Path), ".ipynb") {
		content, err := readNotebook(abs)
		return ReadOutput{CWD: ws.Root, Path: filepath.ToSlash(input.Path), Type: "notebook", Content: content}, err
	}
	if strings.HasSuffix(strings.ToLower(input.Path), ".pdf") {
		content, err := readPDF(abs)
		return ReadOutput{CWD: ws.Root, Path: filepath.ToSlash(input.Path), Type: "pdf", Content: content}, err
	}
	if outsideWorkspace {
		file, err := readAbsoluteFile(abs, input.StartLine, input.EndLine, input.Mode, r.MaxFileBytes)
		if err != nil {
			return ReadOutput{}, err
		}
		file.Path = filepath.ToSlash(input.Path)
		return ReadOutput{CWD: ws.Root, Path: filepath.ToSlash(input.Path), Type: "file", File: &file, Truncated: file.Truncated}, nil
	}
	file, err := ws.ReadFile(input.Path, input.StartLine, input.EndLine, input.Mode)
	if err != nil {
		return ReadOutput{}, err
	}
	return ReadOutput{CWD: ws.Root, Path: file.Path, Type: "file", File: &file, Truncated: file.Truncated}, nil
}

func (r *Registry) publishImage(_ context.Context, input PublishImageInput) (*sdkmcp.CallToolResult, PublishImageOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return nil, PublishImageOutput{}, err
	}
	abs, _, err := r.resolveReadPath(ws, input.Path)
	if err != nil {
		return nil, PublishImageOutput{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, PublishImageOutput{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, PublishImageOutput{}, errors.New("image path must be a regular file")
	}
	if info.Size() > r.MaxFileBytes {
		return nil, PublishImageOutput{}, fmt.Errorf("image size %d exceeds maximum %d bytes", info.Size(), r.MaxFileBytes)
	}
	file, err := os.Open(abs)
	if err != nil {
		return nil, PublishImageOutput{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, r.MaxFileBytes+1))
	if err != nil {
		return nil, PublishImageOutput{}, fmt.Errorf("read image: %w", err)
	}
	if int64(len(data)) > r.MaxFileBytes {
		return nil, PublishImageOutput{}, fmt.Errorf("image exceeds maximum %d bytes", r.MaxFileBytes)
	}
	mimeType := http.DetectContentType(data)
	switch mimeType {
	case "image/png", "image/jpeg", "image/webp":
	case "image/gif":
		decoded, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return nil, PublishImageOutput{}, fmt.Errorf("decode GIF: %w", err)
		}
		if len(decoded.Image) != 1 {
			return nil, PublishImageOutput{}, errors.New("animated GIF images are not supported")
		}
	default:
		return nil, PublishImageOutput{}, fmt.Errorf("unsupported image type %q; use PNG, JPEG, WebP, or non-animated GIF", mimeType)
	}
	path := filepath.ToSlash(input.Path)
	output := PublishImageOutput{CWD: ws.Root, Path: path, MIMEType: mimeType, Bytes: len(data)}
	return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
		&sdkmcp.ImageContent{Data: data, MIMEType: mimeType},
	}}, output, nil
}

func (r *Registry) write(ctx context.Context, input WriteInput) (WriteOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return WriteOutput{}, err
	}
	if output, handled, err := r.writeVirtual(ctx, ws.Root, input); handled {
		return output, err
	}
	if err := r.requireBuildMode(ctx, input.CWD, "write"); err != nil {
		return WriteOutput{}, err
	}
	output, replayed, err := withOperationReplay(ctx, r, input.CWD, "write", input.OperationID, input, func() (WriteOutput, error) {
		return r.writeOnce(ctx, input)
	})
	output.OperationID = input.OperationID
	output.Replayed = replayed
	return output, err
}

func (r *Registry) writeOnce(_ context.Context, input WriteInput) (WriteOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return WriteOutput{}, err
	}
	if mapped, ok := r.internalPath(input.Path); ok {
		input.Path = mapped
	}
	if archivePath, entry, ok := splitArchiveTarget(input.Path); ok {
		if err := writeZipEntry(ws, archivePath, entry, input.Content); err != nil {
			return WriteOutput{}, err
		}
		return WriteOutput{CWD: ws.Root, Type: "archive", Archive: map[string]any{"path": input.Path, "bytes": len(input.Content)}}, nil
	}
	if dbPath, selector, ok := splitSQLiteTarget(input.Path); ok {
		rows, err := writeSQLite(ws, dbPath, selector, input.Content)
		return WriteOutput{CWD: ws.Root, Type: "sqlite", SQLite: map[string]any{"path": input.Path, "rows_affected": rows}}, err
	}
	result, err := ws.WriteFile(input.Path, input.Content, input.ExpectedSnapshot, input.CreateOnly)
	return WriteOutput{CWD: ws.Root, Type: "file", Result: result}, err
}

func (r *Registry) edit(ctx context.Context, input EditInput) (EditOutput, error) {
	if err := r.requireBuildMode(ctx, input.CWD, "edit"); err != nil {
		return EditOutput{}, err
	}
	output, replayed, err := withOperationReplay(ctx, r, input.CWD, "edit", input.OperationID, input, func() (EditOutput, error) {
		ws, err := r.workspace(input.CWD)
		if err != nil {
			return EditOutput{}, err
		}
		result, err := ws.EditFile(input.Path, input.Snapshot, input.Edits)
		return EditOutput{CWD: ws.Root, Result: result}, err
	})
	output.OperationID = input.OperationID
	output.Replayed = replayed
	return output, err
}

func (r *Registry) find(ctx context.Context, input FindInput) (FindOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return FindOutput{}, err
	}
	if strings.TrimSpace(input.Pattern) == "" {
		return FindOutput{}, errors.New("pattern is required")
	}
	if r.RipgrepPath != "" {
		paths, truncated, err := r.findRipgrep(ctx, ws, input)
		return FindOutput{CWD: ws.Root, Paths: paths, Truncated: truncated, Backend: "ripgrep"}, err
	}
	warnings := []string{"ripgrep unavailable; native find does not apply ignore files"}
	if filepath.IsAbs(input.Path) {
		reader, path, err := r.absoluteReader(ws, input.Path)
		if err != nil {
			return FindOutput{}, err
		}
		paths, truncated, err := reader.Find(input.Pattern, path, input.ExcludeGlobs, input.IncludeHidden, input.MaxResults)
		return FindOutput{CWD: ws.Root, Paths: paths, Truncated: truncated, Backend: "native", Warnings: warnings}, err
	}
	paths, truncated, err := ws.Find(input.Pattern, input.Path, input.ExcludeGlobs, input.IncludeHidden, input.MaxResults)
	return FindOutput{CWD: ws.Root, Paths: paths, Truncated: truncated, Backend: "native", Warnings: warnings}, err
}

func (r *Registry) search(ctx context.Context, input SearchInput) (SearchOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return SearchOutput{}, err
	}
	if input.Query == "" {
		return SearchOutput{}, errors.New("query is required")
	}
	if mapped, ok := r.internalPath(input.Path); ok {
		input.Path = mapped
	}
	if archivePath, entry, ok := splitArchiveTarget(input.Path); ok {
		content, err := readZipEntry(ws, archivePath, entry)
		if err != nil {
			return SearchOutput{}, err
		}
		matches, truncated, err := searchString(input.Path, content, input.Query, input.Regex, input.CaseSensitive, input.Word, boundedSearchLimit(input.MaxResults, r.MaxSearchResults))
		return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated, Backend: "archive"}, err
	}
	if isZipPath(input.Path) {
		matches, truncated, err := searchZip(ws, input.Path, input.Query, input.Regex, input.CaseSensitive, input.Word, input.MaxResults)
		return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated, Backend: "archive"}, err
	}
	if r.RipgrepPath != "" {
		matches, truncated, err := r.searchRipgrep(ctx, ws, input)
		return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated, Backend: "ripgrep"}, err
	}
	warnings := []string{"ripgrep unavailable; native search does not apply ignore files"}
	if filepath.IsAbs(input.Path) {
		reader, path, err := r.absoluteReader(ws, input.Path)
		if err != nil {
			return SearchOutput{}, err
		}
		matches, truncated, err := reader.Search(input.Query, path, input.Glob, input.ExcludeGlobs, input.Regex, input.CaseSensitive, input.Word, input.IncludeHidden, input.MaxResults)
		return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated, Backend: "native", Warnings: warnings}, err
	}
	matches, truncated, err := ws.Search(input.Query, input.Path, input.Glob, input.ExcludeGlobs, input.Regex, input.CaseSensitive, input.Word, input.IncludeHidden, input.MaxResults)
	return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated, Backend: "native", Warnings: warnings}, err
}

func (r *Registry) astGrep(_ context.Context, input AstGrepInput) (AstGrepOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return AstGrepOutput{}, err
	}
	if strings.TrimSpace(input.Pattern) == "" {
		return AstGrepOutput{}, errors.New("pat is required")
	}
	if len(input.Paths) == 0 {
		input.Paths = []string{"."}
	}
	args := []string{"run", "--pattern", input.Pattern}
	for _, p := range input.Paths {
		args = append(args, filepath.ToSlash(p))
	}
	output, err := runAstGrep(ws.Root, args...)
	return AstGrepOutput{CWD: ws.Root, Output: output}, err
}

func (r *Registry) astEdit(ctx context.Context, input AstEditInput) (AstEditOutput, error) {
	if !input.Apply {
		return r.astEditOnce(ctx, input)
	}
	output, replayed, err := withOperationReplay(ctx, r, input.CWD, "ast_rewrite", input.OperationID, input, func() (AstEditOutput, error) {
		return r.astEditOnce(ctx, input)
	})
	output.OperationID = input.OperationID
	output.Replayed = replayed
	return output, err
}

func (r *Registry) astEditOnce(ctx context.Context, input AstEditInput) (AstEditOutput, error) {
	if input.Apply {
		if err := r.requireBuildMode(ctx, input.CWD, "ast_rewrite"); err != nil {
			return AstEditOutput{}, err
		}
	}
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return AstEditOutput{}, err
	}
	if len(input.Ops) == 0 {
		return AstEditOutput{}, errors.New("ops is required")
	}
	if len(input.Paths) == 0 {
		input.Paths = []string{"."}
	}
	var combined strings.Builder
	for i, op := range input.Ops {
		_ = mcp.ReportProgress(ctx, "Running structural rewrite", float64(i), float64(len(input.Ops)))
		if strings.TrimSpace(op.Pattern) == "" {
			return AstEditOutput{}, errors.New("op pat is required")
		}
		args := []string{"run", "--pattern", op.Pattern, "--rewrite", op.Out}
		if input.Apply {
			args = append(args, "--update-all")
		}
		args = append(args, input.Paths...)
		out, err := runAstGrep(ws.Root, args...)
		if err != nil {
			return AstEditOutput{}, err
		}
		combined.WriteString(out)
		if !strings.HasSuffix(out, "\n") {
			combined.WriteByte('\n')
		}
	}
	_ = mcp.ReportProgress(ctx, "Structural rewrite complete", float64(len(input.Ops)), float64(len(input.Ops)))
	return AstEditOutput{CWD: ws.Root, Applied: input.Apply, Output: combined.String()}, nil
}

func (r *Registry) plan(ctx context.Context, input PlanInput) (PlanOutput, error) {
	op := strings.ToLower(strings.TrimSpace(input.Op))
	if op == "" {
		op = "draft"
	}
	input.Op = op
	if op == "draft" || op == "status" {
		return r.planOnce(ctx, input)
	}
	output, replayed, err := withOperationReplay(ctx, r, input.CWD, "plan_control", input.OperationID, input, func() (PlanOutput, error) {
		return r.planOnce(ctx, input)
	})
	output.OperationID = input.OperationID
	output.Replayed = replayed
	return output, err
}

func (r *Registry) planOnce(ctx context.Context, input PlanInput) (PlanOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return PlanOutput{}, err
	}
	scope, err := r.workflowScope(ctx, input.CWD)
	if err != nil {
		return PlanOutput{}, err
	}
	op := strings.ToLower(strings.TrimSpace(input.Op))
	if op == "" {
		op = "draft"
	}
	state, err := r.loadWorkflowState(ctx, scope.ID)
	if err != nil {
		return PlanOutput{}, err
	}
	if op == "draft" {
		cloned := *state
		state = &cloned
	}
	warnings := []string{}
	if (op == "draft" || op == "start") && len(input.Evidence) == 0 {
		warnings = append(warnings, "no evidence supplied; inspect files, commands, diagnostics, docs, or user constraints before executing")
	}
	saved := false
	switch op {
	case "draft":
		if strings.TrimSpace(input.Task) == "" {
			return PlanOutput{}, errors.New("task is required")
		}
		state.title = strings.TrimSpace(input.Task)
		state.markdown = planMarkdown(input)
	case "start":
		if strings.TrimSpace(input.Task) == "" {
			return PlanOutput{}, errors.New("task is required")
		}
		now := time.Now().UTC()
		state.mode = "plan"
		state.status = "draft"
		state.planID = newPlanID(input.Task, now)
		state.title = strings.TrimSpace(input.Task)
		state.markdown = strings.TrimSpace(input.Markdown)
		if state.markdown == "" {
			state.markdown = planMarkdown(input)
		}
		state.created = now
		state.updated = now
		state.approvedAt = time.Time{}
		state.builtAt = time.Time{}
		saved = true
	case "revise":
		if err := validateActivePlan(input.PlanID, state); err != nil {
			return PlanOutput{}, err
		}
		if strings.TrimSpace(input.Markdown) == "" {
			return PlanOutput{}, errors.New("markdown is required for plan_control action=revise")
		}
		state.markdown = strings.TrimSpace(input.Markdown)
		state.status = "draft"
		state.mode = "plan"
		state.updated = time.Now().UTC()
		state.approvedAt = time.Time{}
		state.builtAt = time.Time{}
		saved = true
	case "approve":
		if err := validateActivePlan(input.PlanID, state); err != nil {
			return PlanOutput{}, err
		}
		state.mode = "plan"
		state.status = "approved"
		state.approvedAt = time.Now().UTC()
		state.updated = state.approvedAt
		saved = true
	case "build":
		if err := validateActivePlan(input.PlanID, state); err != nil {
			return PlanOutput{}, err
		}
		if state.status != "approved" && state.status != "building" {
			return PlanOutput{}, errors.New("plan must be approved before build mode")
		}
		state.mode = "build"
		state.status = "building"
		state.builtAt = time.Now().UTC()
		state.updated = state.builtAt
		saved = true
	case "status":
	case "reset":
		state = defaultWorkflowState()
		state.updated = time.Now().UTC()
		saved = true
	default:
		return PlanOutput{}, errors.New("plan action must be draft, start, revise, status, approve, build, or reset")
	}
	if saved {
		if err := r.saveWorkflowState(ctx, scope.ID, state); err != nil {
			return PlanOutput{}, err
		}
	}
	markdown, truncated := limitMarkdown(state.markdown, maxOrDefault(input.MaxChars, 8000))
	if truncated {
		warnings = append(warnings, "plan truncated to max_chars")
	}
	sections := []string{"Goal", "Evidence", "Constraints", "Approach", "Validation", "Risks", "Open Questions", "Ready State"}
	out := PlanOutput{CWD: ws.Root, Op: op, Mode: state.mode, Status: state.status, PlanID: state.planID, Title: state.title, Markdown: markdown, Chars: len(markdown), Sections: sections, Warnings: warnings}
	if !state.approvedAt.IsZero() {
		out.ApprovedAt = state.approvedAt.Format(time.RFC3339)
	}
	if !state.builtAt.IsZero() {
		out.BuiltAt = state.builtAt.Format(time.RFC3339)
	}
	return out, nil
}

func (r *Registry) todo(ctx context.Context, input TodoInput) (TodoOutput, error) {
	op := strings.ToLower(strings.TrimSpace(input.Op))
	if op == "" {
		op = "view"
	}
	input.Op = op
	if op == "view" {
		return r.todoOnce(ctx, input)
	}
	output, replayed, err := withOperationReplay(ctx, r, input.CWD, "todo_update", input.OperationID, input, func() (TodoOutput, error) {
		return r.todoOnce(ctx, input)
	})
	output.OperationID = input.OperationID
	output.Replayed = replayed
	return output, err
}

func (r *Registry) todoOnce(ctx context.Context, input TodoInput) (TodoOutput, error) {
	op := strings.ToLower(strings.TrimSpace(input.Op))
	if op == "" {
		op = "view"
	}
	if op != "view" {
		if err := r.requireBuildMode(ctx, input.CWD, "todo_update action="+op); err != nil {
			return TodoOutput{}, err
		}
	}
	scope, err := r.todoScope(ctx, input.CWD)
	if err != nil {
		return TodoOutput{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.loadTodoStateLocked(ctx, scope.ID)
	if err != nil {
		return TodoOutput{}, err
	}
	previous := cloneTodos(state.todos)
	next := cloneTodos(previous)
	var completed []string
	var warnings []string
	switch op {
	case "set":
		next, warnings, err = normalizeTodoSet(input.Todos)
	case "init":
		next, warnings, err = normalizeTodoList(input.List)
	case "view":
	case "append":
		next, err = todoAppend(next, input.Phase, input.Items)
	case "start":
		err = todoSet(next, input.Phase, input.Task, "in_progress", false)
	case "done":
		completed, err = todoDone(next, input.Phase, input.Task)
	case "drop":
		err = todoSet(next, input.Phase, input.Task, "abandoned", input.Task == "")
	case "rm":
		next, err = todoRemove(next, input.Phase, input.Task)
	case "archive":
		next = nil
	default:
		err = todoValidationError{code: "invalid_op", message: "todo action must be set, init, view, start, done, drop, rm, append, or archive", field: "action", hint: "Use todo_view for inspection or todo_update with a supported action."}
	}
	if err != nil {
		if validation, ok := asTodoValidationError(err); ok {
			return r.todoOutput(input.Op, previous, completed, warnings, state, false, &validation), nil
		}
		return TodoOutput{}, err
	}
	if op != "view" {
		state.todos = next
		now := time.Now().UTC()
		if state.created.IsZero() || op == "init" || op == "set" {
			state.created = now
		}
		state.updated = now
		if op == "archive" {
			state.status = "archived"
		} else if op == "rm" && len(next) == 0 {
			state.status = "cleared"
		} else {
			state.status = "active"
		}
		if err := r.saveTodoStateLocked(ctx, scope.ID, state); err != nil {
			return TodoOutput{}, err
		}
	}
	return r.todoOutput(input.Op, cloneTodos(state.todos), completed, warnings, state, true, nil), nil
}

func (r *Registry) todoOutput(op string, phases []TodoPhase, completed []string, warnings []string, state *todoState, applied bool, validation *todoValidationError) TodoOutput {
	status := state.status
	if status == "" {
		status = "active"
	}
	updated := state.updated
	age := int64(0)
	if !updated.IsZero() {
		age = int64(time.Since(updated).Seconds())
	}
	out := TodoOutput{Op: op, Status: status, Applied: applied, Phases: phases, Todos: flattenTodos(phases), CompletedTasks: completed, Warnings: warnings, AgeSeconds: age, Stale: age > int64((7 * 24 * time.Hour).Seconds()), Summary: formatTodos(phases)}
	if validation != nil {
		out.Status = "rejected"
		out.Error = &TodoError{Code: validation.code, Message: validation.message, Field: validation.field, Hint: validation.hint, Recoverable: true}
		out.SuggestedCalls = validation.suggestions
	}
	if !state.created.IsZero() {
		out.CreatedAt = state.created.Format(time.RFC3339)
	}
	if !updated.IsZero() {
		out.UpdatedAt = updated.Format(time.RFC3339)
	}
	return out
}

func (r *Registry) loadTodoStateLocked(ctx context.Context, scopeID string) (*todoState, error) {
	if r.todoCache == nil {
		r.todoCache = make(map[string]*todoState)
	}
	if state, ok := r.todoCache[scopeID]; ok {
		return state, nil
	}
	state := &todoState{status: "active"}
	if r.Store == nil {
		r.todoCache[scopeID] = state
		return state, nil
	}
	record, ok, err := r.Store.TodoJSON(ctx, scopeID)
	if err != nil {
		return nil, err
	}
	if ok && strings.TrimSpace(record.Data) != "" && record.Status == "active" {
		var phases []TodoPhase
		if err := json.Unmarshal([]byte(record.Data), &phases); err != nil {
			return nil, err
		}
		state.todos = phases
		state.status = record.Status
		state.created = record.CreatedAt
		state.updated = record.UpdatedAt
	} else if ok {
		state.status = record.Status
		state.created = record.CreatedAt
		state.updated = record.UpdatedAt
	}
	r.todoCache[scopeID] = state
	return state, nil
}

func (r *Registry) saveTodoStateLocked(ctx context.Context, scopeID string, state *todoState) error {
	if r.Store == nil {
		return nil
	}
	data, err := json.Marshal(state.todos)
	if err != nil {
		return err
	}
	return r.Store.SaveTodoJSON(ctx, scopeID, string(data), state.status)
}

func (r *Registry) todoScope(ctx context.Context, cwd string) (todoScope, error) {
	ws, err := r.workspace(cwd)
	if err != nil {
		return todoScope{}, err
	}
	scopeRoot := ws.Root
	if repoRoot, ok := gitRepoRoot(ctx, ws.Root); ok {
		scopeRoot = repoRoot
	}
	canonical, err := filepath.EvalSymlinks(scopeRoot)
	if err != nil {
		return todoScope{}, fmt.Errorf("resolve todo scope: %w", err)
	}
	if r.Store != nil {
		record, err := r.Store.TouchWorkspace(ctx, canonical)
		if err != nil {
			return todoScope{}, err
		}
		return todoScope{ID: record.ID, Root: record.CanonicalPath}, nil
	}
	return todoScope{ID: idForPath(canonical), Root: canonical}, nil
}

func (r *Registry) workflowScope(ctx context.Context, cwd string) (todoScope, error) {
	return r.todoScope(ctx, cwd)
}

func defaultWorkflowState() *workflowState {
	return &workflowState{mode: "build", status: "idle"}
}

func (r *Registry) loadWorkflowState(ctx context.Context, scopeID string) (*workflowState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.workflowCache == nil {
		r.workflowCache = make(map[string]*workflowState)
	}
	if state, ok := r.workflowCache[scopeID]; ok {
		return state, nil
	}
	state := defaultWorkflowState()
	if r.Store != nil {
		record, ok, err := r.Store.Workflow(ctx, scopeID)
		if err != nil {
			return nil, err
		}
		if ok {
			state = &workflowState{mode: record.Mode, status: record.Status, planID: record.PlanID, title: record.Title, markdown: record.Markdown, created: record.CreatedAt, updated: record.UpdatedAt, approvedAt: record.ApprovedAt, builtAt: record.BuiltAt}
		}
	}
	r.workflowCache[scopeID] = state
	return state, nil
}

func (r *Registry) saveWorkflowState(ctx context.Context, scopeID string, state *workflowState) error {
	if state.mode == "" {
		state.mode = "build"
	}
	if state.status == "" {
		state.status = "idle"
	}
	r.mu.Lock()
	if r.workflowCache == nil {
		r.workflowCache = make(map[string]*workflowState)
	}
	r.workflowCache[scopeID] = state
	r.mu.Unlock()
	if r.Store == nil {
		return nil
	}
	return r.Store.SaveWorkflow(ctx, storage.WorkflowRecord{WorkspaceID: scopeID, Mode: state.mode, Status: state.status, PlanID: state.planID, Title: state.title, Markdown: state.markdown, CreatedAt: state.created, UpdatedAt: state.updated, ApprovedAt: state.approvedAt, BuiltAt: state.builtAt})
}

func (r *Registry) requireBuildMode(ctx context.Context, cwd, tool string) error {
	scope, err := r.workflowScope(ctx, cwd)
	if err != nil {
		return err
	}
	state, err := r.loadWorkflowState(ctx, scope.ID)
	if err != nil {
		return err
	}
	if state.mode == "plan" {
		return fmt.Errorf("%s is blocked in plan mode; call plan_control action=approve then plan_control action=build before mutating files, todos, jobs, or commands", tool)
	}
	return nil
}

func validateActivePlan(planID string, state *workflowState) error {
	if strings.TrimSpace(state.planID) == "" {
		return errors.New("no active plan; call plan_control action=start first")
	}
	if strings.TrimSpace(planID) != "" && planID != state.planID {
		return fmt.Errorf("plan_id %q is not active", planID)
	}
	return nil
}

func newPlanID(task string, now time.Time) string {
	slug := strings.ToLower(strings.TrimSpace(task))
	slug = regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(slug, "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" {
		slug = "plan"
	}
	return fmt.Sprintf("%s-%s", now.UTC().Format("20060102150405"), slug)
}

func planMarkdown(input PlanInput) string {
	var b strings.Builder
	b.WriteString("# Plan\n\n")
	writeSection(&b, "Goal", []string{strings.TrimSpace(input.Task)})
	writeSection(&b, "Evidence", defaultList(input.Evidence, "Unknown: no inspected evidence supplied yet."))
	writeSection(&b, "Constraints", defaultList(input.Constraints, "Unknown: inspect repo conventions, compatibility needs, validation requirements, and tool-call budget."))
	writeSection(&b, "Approach", []string{
		"Inspect the smallest relevant files, callers, tests, diagnostics, and tool availability.",
		"Implement the smallest correct change that satisfies the request and preserves repository conventions.",
		"Update or add tests/docs only where they directly prove or explain the change.",
	})
	writeSection(&b, "Validation", []string{
		"Run the narrowest relevant check first.",
		"Run broader tests, build, lint, or diagnostics when the changed surface warrants it.",
		"If a check is unavailable, record the exact limitation and fallback evidence.",
	})
	writeSection(&b, "Risks", []string{"Unknown until implementation diff and validation results are reviewed."})
	writeSection(&b, "Open Questions", []string{"None known. Ask only if a decision blocks correctness or materially changes the approach."})
	writeSection(&b, "Ready State", []string{"ready if the evidence is sufficient; otherwise inspect before executing."})
	return b.String()
}

func gitRepoRoot(ctx context.Context, cwd string) (string, bool) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, bin, "rev-parse", "--show-toplevel")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", false
	}
	return root, true
}

func gitWorkspaceState(ctx context.Context, cwd string) (root, branch, head string, changed []string, ok bool) {
	root, ok = gitRepoRoot(ctx, cwd)
	if !ok {
		return "", "", "", nil, false
	}
	branch, _ = gitOutput(ctx, root, "symbolic-ref", "--short", "-q", "HEAD")
	head, _ = gitOutput(ctx, root, "rev-parse", "--verify", "HEAD")
	changed = gitChangedFiles(ctx, root)
	return root, branch, head, changed, true
}

func gitOutput(ctx context.Context, cwd string, args ...string) (string, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, bin, args...)
	cmd.Dir = cwd
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func gitChangedFiles(ctx context.Context, cwd string) []string {
	bin, err := exec.LookPath("git")
	if err != nil {
		return nil
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, bin, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	parts := bytes.Split(out, []byte{0})
	changed := make([]string, 0, len(parts))
	for i := 0; i < len(parts); i++ {
		record := parts[i]
		if len(record) < 4 {
			continue
		}
		status := string(record[:2])
		changed = append(changed, string(record[3:]))
		if strings.ContainsAny(status, "RC") && i+1 < len(parts) {
			i++
		}
	}
	sort.Strings(changed)
	return changed
}

func idForPath(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:8])
}

func (r *Registry) lsp(ctx context.Context, input LSPInput) (lsp.Result, error) {
	if input.Apply || strings.EqualFold(input.Action, "rename") || strings.EqualFold(input.Action, "rename_file") {
		if err := r.requireBuildMode(ctx, input.CWD, "lsp "+input.Action); err != nil {
			return lsp.Result{}, err
		}
	}
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return lsp.Result{}, err
	}
	if input.File != "" {
		if _, err := ws.Resolve(input.File, true); err != nil {
			return lsp.Result{}, err
		}
	}
	return lsp.Run(lsp.Request{
		Action: input.Action, CWD: ws.Root, File: input.File, Line: input.Line, Symbol: input.Symbol,
		Query: input.Query, NewName: input.NewName, Apply: input.Apply, Timeout: input.Timeout, Payload: input.Payload,
	})
}

func (r *Registry) bash(ctx context.Context, input BashInput) (proc.RunResult, error) {
	if err := r.requireBuildMode(ctx, input.CWD, "bash"); err != nil {
		return proc.RunResult{}, err
	}
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return proc.RunResult{}, err
	}
	yield := r.ForegroundYield
	if input.YieldTimeMS > 0 {
		yield = time.Duration(input.YieldTimeMS) * time.Millisecond
	}
	return r.Processes.Run(proc.StartRequest{
		Command: input.Command, Argv: input.Argv, Environment: input.Environment,
		TimeoutSeconds: input.TimeoutSeconds, BaseDir: ws.Root,
	}, yield)
}

func (r *Registry) job(ctx context.Context, input JobInput) (JobOutput, error) {
	action := strings.ToLower(strings.TrimSpace(input.Action))
	switch action {
	case "start":
		if err := r.requireBuildMode(ctx, input.CWD, "job_control action=start"); err != nil {
			return JobOutput{}, err
		}
		ws, err := r.workspace(input.CWD)
		if err != nil {
			return JobOutput{}, err
		}
		started, err := r.Processes.Start(proc.StartRequest{
			Name: input.Name, Command: input.Command, Argv: input.Argv, Environment: input.Environment,
			TimeoutSeconds: input.TimeoutSeconds, Ready: input.Ready, Restart: input.Restart, BaseDir: ws.Root,
		})
		return JobOutput{Action: "start", Started: &started}, err
	case "poll":
		poll, err := r.Processes.Poll(input.ID, input.Cursor)
		return JobOutput{Action: "poll", Poll: &poll}, err
	case "list":
		processes := r.Processes.List()
		return JobOutput{Action: "list", Processes: processes, Count: len(processes)}, nil
	case "wait":
		timeout := time.Duration(input.TimeoutSeconds) * time.Second
		wait, err := r.Processes.Wait(ctx, input.ID, input.For, input.Pattern, input.Cursor, timeout)
		return JobOutput{Action: "wait", Wait: &wait}, err
	case "write":
		if err := r.requireBuildMode(ctx, input.CWD, "job_control action=write"); err != nil {
			return JobOutput{}, err
		}
		if err := r.Processes.WriteStdin(input.ID, input.Input, input.CloseAfter); err != nil {
			return JobOutput{}, err
		}
		return JobOutput{Action: "write", Written: len(input.Input), Done: true}, nil
	case "signal":
		if err := r.requireBuildMode(ctx, input.CWD, "job_control action=signal"); err != nil {
			return JobOutput{}, err
		}
		if err := r.Processes.Signal(input.ID, input.Signal); err != nil {
			return JobOutput{}, err
		}
		return JobOutput{Action: "signal", Signal: strings.ToUpper(strings.TrimSpace(input.Signal)), Done: true}, nil
	case "restart":
		if err := r.requireBuildMode(ctx, input.CWD, "job_control action=restart"); err != nil {
			return JobOutput{}, err
		}
		started, err := r.Processes.Restart(input.ID)
		return JobOutput{Action: "restart", Started: &started}, err
	case "cancel":
		if err := r.requireBuildMode(ctx, input.CWD, "job_control action=cancel"); err != nil {
			return JobOutput{}, err
		}
		if err := r.Processes.Cancel(input.ID); err != nil {
			return JobOutput{}, err
		}
		return JobOutput{Action: "cancel", Done: true}, nil
	case "forget":
		if err := r.requireBuildMode(ctx, input.CWD, "job_control action=forget"); err != nil {
			return JobOutput{}, err
		}
		if err := r.Processes.Forget(input.ID); err != nil {
			return JobOutput{}, err
		}
		return JobOutput{Action: "forget", Done: true}, nil
	default:
		return JobOutput{}, errors.New("job action must match the job_status or job_control public contract")
	}
}

func (r *Registry) workspace(cwd string) (*workspace.Workspace, error) {
	root := r.root()
	if root == "" {
		return nil, errors.New("workspace root is not configured")
	}
	base := root
	if strings.TrimSpace(cwd) != "" {
		if strings.ContainsRune(cwd, '\x00') {
			return nil, errors.New("cwd contains NUL")
		}
		if filepath.IsAbs(cwd) {
			base = filepath.Clean(cwd)
		} else {
			base = filepath.Join(root, filepath.Clean(cwd))
		}
	}
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return nil, fmt.Errorf("resolve cwd: %w", err)
	}
	if !isWithin(root, resolved) {
		return nil, errors.New("cwd escapes workspace root")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("cwd is not a directory")
	}
	return &workspace.Workspace{
		Root: resolved, MaxFileBytes: r.MaxFileBytes, MaxSearchResults: r.MaxSearchResults,
		MaxTreeEntries: r.MaxTreeEntries, AllowDelete: r.AllowDelete,
	}, nil
}

func (r *Registry) root() string {
	root := strings.TrimSpace(r.Root)
	if root == "" {
		return ""
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return abs
	}
	return resolved
}

func (r *Registry) resolveReadPath(ws *workspace.Workspace, path string) (string, bool, error) {
	if strings.ContainsRune(path, '\x00') {
		return "", false, errors.New("path contains NUL")
	}
	if !filepath.IsAbs(path) {
		abs, err := ws.Resolve(path, true)
		return abs, false, err
	}
	clean := filepath.Clean(path)
	info, err := os.Lstat(clean)
	if err != nil {
		return "", true, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(clean)
		if err != nil {
			return "", true, fmt.Errorf("resolve symlinks: %w", err)
		}
		return resolved, true, nil
	}
	return clean, true, nil
}

func readAbsoluteFile(abs string, startLine, endLine int, mode string, maxFileBytes int64) (workspace.ReadResult, error) {
	reader := &workspace.Workspace{Root: filepath.Dir(abs), MaxFileBytes: maxFileBytes}
	return reader.ReadFile(filepath.Base(abs), startLine, endLine, mode)
}

func treeAbsolute(abs string, depth, maxEntries int, includeHidden bool, maxFileBytes int64, maxSearchResults, maxTreeEntries int) ([]workspace.TreeEntry, bool, error) {
	reader := &workspace.Workspace{Root: abs, MaxFileBytes: maxFileBytes, MaxSearchResults: maxSearchResults, MaxTreeEntries: maxTreeEntries}
	return reader.Tree(".", depth, maxEntries, includeHidden)
}

func (r *Registry) absoluteReader(ws *workspace.Workspace, path string) (*workspace.Workspace, string, error) {
	abs, _, err := r.resolveReadPath(ws, path)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, "", err
	}
	reader := &workspace.Workspace{MaxFileBytes: r.MaxFileBytes, MaxSearchResults: r.MaxSearchResults, MaxTreeEntries: r.MaxTreeEntries}
	if info.IsDir() {
		reader.Root = abs
		return reader, ".", nil
	}
	reader.Root = filepath.Dir(abs)
	return reader, filepath.Base(abs), nil
}

func (r *Registry) instructionFiles(ctx context.Context, cwd string) ([]InstructionFile, []string, error) {
	root := r.root()
	repoRoot := r.scopeRoot(ctx, cwd)
	dirs := uniqueDirs(append([]string{root}, ancestorDirs(repoRoot, cwd)...))
	instructions := make([]InstructionFile, 0, len(dirs))
	var warnings []string
	for _, dir := range dirs {
		path := filepath.Join(dir, "AGENTS.md")
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("read %s: %v", filepath.ToSlash(path), err))
			continue
		}
		if info.IsDir() {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("resolve %s: %v", filepath.ToSlash(path), err))
			continue
		}
		if !isWithin(root, resolved) {
			warnings = append(warnings, fmt.Sprintf("skipped %s: resolves outside workspace root", filepath.ToSlash(path)))
			continue
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("read %s: %v", filepath.ToSlash(path), err))
			continue
		}
		instructions = append(instructions, InstructionFile{Path: filepath.ToSlash(mustRel(root, path)), Scope: instructionScope(root, repoRoot, dir), Content: string(data), Bytes: len(data)})
	}
	return instructions, warnings, nil
}

func (r *Registry) scopeRoot(ctx context.Context, cwd string) string {
	root := r.root()
	if repoRoot, ok := gitRepoRoot(ctx, cwd); ok {
		repoRoot, err := filepath.EvalSymlinks(repoRoot)
		if err == nil && isWithin(root, repoRoot) {
			return repoRoot
		}
	}
	return cwd
}

func ancestorDirs(from, to string) []string {
	from = filepath.Clean(from)
	to = filepath.Clean(to)
	if !isWithin(from, to) {
		return []string{to}
	}
	rel, err := filepath.Rel(from, to)
	if err != nil || rel == "." {
		return []string{from}
	}
	dirs := []string{from}
	current := from
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		current = filepath.Join(current, part)
		dirs = append(dirs, current)
	}
	return dirs
}

func uniqueDirs(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, dir := range in {
		dir = filepath.Clean(dir)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
	}
	return out
}

func instructionScope(workspaceRoot, repoRoot, dir string) string {
	switch dir {
	case workspaceRoot:
		return "workspace"
	case repoRoot:
		return "repo"
	default:
		return "directory"
	}
}

func mustRel(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return rel
}

func isWithin(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isHTTP(path string) bool {
	return strings.HasPrefix(strings.ToLower(path), "http://") || strings.HasPrefix(strings.ToLower(path), "https://")
}

func readURL(target string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("url returned status %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (r *Registry) internalPath(path string) (string, bool) {
	if strings.HasPrefix(path, "workspace://") {
		return strings.TrimPrefix(path, "workspace://"), true
	}
	if path == "state://db" && r.Store != nil {
		root := r.root()
		rel, err := filepath.Rel(root, r.Store.Path())
		if err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

func splitArchiveTarget(path string) (string, string, bool) {
	lower := strings.ToLower(path)
	for _, ext := range []string{".zip"} {
		idx := strings.Index(lower, ext+":")
		if idx < 0 {
			continue
		}
		archive := path[:idx+len(ext)]
		entry := strings.TrimPrefix(path[idx+len(ext):], ":")
		return archive, strings.TrimLeft(filepath.ToSlash(entry), "/"), entry != ""
	}
	return "", "", false
}

func isZipPath(path string) bool { return strings.HasSuffix(strings.ToLower(path), ".zip") }

func listZipEntries(ws *workspace.Workspace, archivePath string) ([]string, error) {
	abs, err := ws.Resolve(archivePath, true)
	if err != nil {
		return nil, err
	}
	r, err := zip.OpenReader(abs)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	entries := make([]string, 0, len(r.File))
	for _, file := range r.File {
		entries = append(entries, file.Name)
	}
	sort.Strings(entries)
	return entries, nil
}

func readZipEntry(ws *workspace.Workspace, archivePath, entry string) (string, error) {
	abs, err := ws.Resolve(archivePath, true)
	if err != nil {
		return "", err
	}
	r, err := zip.OpenReader(abs)
	if err != nil {
		return "", err
	}
	defer r.Close()
	for _, file := range r.File {
		if file.Name != entry {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, ws.MaxFileBytes+1))
		if err != nil {
			return "", err
		}
		if int64(len(data)) > ws.MaxFileBytes {
			return "", errors.New("archive entry exceeds maximum readable size")
		}
		return string(data), nil
	}
	return "", fmt.Errorf("archive entry %q not found", entry)
}

func writeZipEntry(ws *workspace.Workspace, archivePath, entry, content string) error {
	abs, err := ws.Resolve(archivePath, false)
	if err != nil {
		return err
	}
	if int64(len(content)) > ws.MaxFileBytes {
		return errors.New("content exceeds maximum file size")
	}
	entries := map[string][]byte{}
	if existing, err := zip.OpenReader(abs); err == nil {
		for _, file := range existing.File {
			rc, err := file.Open()
			if err != nil {
				_ = existing.Close()
				return err
			}
			data, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				_ = existing.Close()
				return err
			}
			entries[file.Name] = data
		}
		_ = existing.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries[entry] = []byte(content)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w, err := zw.Create(name)
		if err != nil {
			_ = zw.Close()
			return err
		}
		if _, err := w.Write(entries[name]); err != nil {
			_ = zw.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(abs, buf.Bytes(), 0o644)
}

func searchZip(ws *workspace.Workspace, archivePath, query string, regex, caseSensitive, word bool, maxResults int) ([]workspace.SearchMatch, bool, error) {
	abs, err := ws.Resolve(archivePath, true)
	if err != nil {
		return nil, false, err
	}
	r, err := zip.OpenReader(abs)
	if err != nil {
		return nil, false, err
	}
	defer r.Close()
	var matches []workspace.SearchMatch
	limit := maxResults
	if limit <= 0 || limit > ws.MaxSearchResults {
		limit = ws.MaxSearchResults
	}
	for _, file := range r.File {
		rc, err := file.Open()
		if err != nil {
			return nil, false, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, ws.MaxFileBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, false, err
		}
		if int64(len(data)) > ws.MaxFileBytes {
			continue
		}
		entryMatches, _, err := searchString(archivePath+":"+file.Name, string(data), query, regex, caseSensitive, word, limit+1-len(matches))
		if err != nil {
			return nil, false, err
		}
		matches = append(matches, entryMatches...)
		if len(matches) > limit {
			return matches[:limit], true, nil
		}
	}
	return matches, false, nil
}

func searchString(path, content, query string, regexMode, caseSensitive, word bool, maxResults int) ([]workspace.SearchMatch, bool, error) {
	if strings.TrimSpace(query) == "" {
		return nil, false, errors.New("query is required")
	}
	if maxResults <= 0 {
		maxResults = 100
	}
	pattern := query
	if !regexMode {
		pattern = regexp.QuoteMeta(query)
	}
	if !caseSensitive {
		pattern = "(?i)" + pattern
	}
	if word {
		pattern = `\b(?:` + pattern + `)\b`
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, false, err
	}
	if !utf8.ValidString(content) || strings.ContainsRune(content, '\x00') {
		return nil, false, nil
	}
	var matches []workspace.SearchMatch
	for i, line := range strings.Split(content, "\n") {
		line = strings.TrimSuffix(line, "\r")
		loc := re.FindStringIndex(line)
		if loc == nil {
			continue
		}
		matches = append(matches, workspace.SearchMatch{Path: path, Line: i + 1, Column: loc[0] + 1, LineHash: workspace.LineHash(line), Preview: trimSearchPreview(line, 500)})
		if len(matches) > maxResults {
			return matches[:maxResults], true, nil
		}
	}
	return matches, false, nil
}

func readNotebook(abs string) (string, error) {
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	var nb struct {
		Cells []struct {
			CellType string   `json:"cell_type"`
			Source   []string `json:"source"`
		} `json:"cells"`
	}
	if err := json.Unmarshal(data, &nb); err != nil {
		return "", err
	}
	var out strings.Builder
	for i, cell := range nb.Cells {
		fmt.Fprintf(&out, "# Cell %d (%s)\n", i+1, cell.CellType)
		out.WriteString(strings.Join(cell.Source, ""))
		if !strings.HasSuffix(out.String(), "\n") {
			out.WriteByte('\n')
		}
	}
	return strings.TrimSpace(out.String()), nil
}

func readPDF(abs string) (string, error) {
	bin, err := exec.LookPath("pdftotext")
	if err != nil {
		return "", errors.New("pdftotext is required to read PDF files")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, abs, "-")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), err
	}
	return string(out), nil
}

func isSQLitePath(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".db") || strings.HasSuffix(lower, ".sqlite") || strings.HasSuffix(lower, ".sqlite3")
}

func splitSQLiteTarget(path string) (string, string, bool) {
	lower := strings.ToLower(path)
	for _, ext := range []string{".sqlite3", ".sqlite", ".db"} {
		idx := strings.Index(lower, ext+":")
		if idx < 0 {
			continue
		}
		return path[:idx+len(ext)], strings.TrimPrefix(path[idx+len(ext):], ":"), true
	}
	return "", "", false
}

func readSQLite(ws *workspace.Workspace, dbPath, selector, query string) ([]string, []map[string]any, error) {
	abs, err := ws.Resolve(dbPath, true)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("sqlite", abs)
	if err != nil {
		return nil, nil, err
	}
	defer db.Close()
	if strings.TrimSpace(query) != "" {
		rows, err := querySQLite(db, query, 100)
		return nil, rows, err
	}
	if strings.TrimSpace(selector) == "" {
		rows, err := querySQLite(db, `SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`, 200)
		if err != nil {
			return nil, nil, err
		}
		tables := make([]string, 0, len(rows))
		for _, row := range rows {
			if name, ok := row["name"].(string); ok {
				tables = append(tables, name)
			}
		}
		return tables, nil, nil
	}
	parts := strings.Split(selector, ":")
	table := parts[0]
	if !safeIdent(table) {
		return nil, nil, errors.New("invalid sqlite table name")
	}
	sqlQuery := fmt.Sprintf("SELECT * FROM %s LIMIT 100", quoteIdent(table))
	if len(parts) > 1 && strings.TrimSpace(parts[1]) != "" {
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return nil, nil, errors.New("sqlite row selector must be numeric rowid")
		}
		sqlQuery = fmt.Sprintf("SELECT * FROM %s WHERE rowid = %d LIMIT 1", quoteIdent(table), id)
	}
	rows, err := querySQLite(db, sqlQuery, 100)
	return nil, rows, err
}

func writeSQLite(ws *workspace.Workspace, dbPath, selector, content string) (int64, error) {
	abs, err := ws.Resolve(dbPath, false)
	if err != nil {
		return 0, err
	}
	parts := strings.Split(selector, ":")
	if len(parts) < 1 || strings.TrimSpace(parts[0]) == "" {
		return 0, errors.New("sqlite write path must include table")
	}
	table := parts[0]
	if !safeIdent(table) {
		return 0, errors.New("invalid sqlite table name")
	}
	var values map[string]any
	if err := json.Unmarshal([]byte(content), &values); err != nil {
		return 0, errors.New("sqlite write content must be a JSON object")
	}
	if len(values) == 0 {
		return 0, errors.New("sqlite write content cannot be empty")
	}
	db, err := sql.Open("sqlite", abs)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	columns := make([]string, 0, len(values))
	args := make([]any, 0, len(values))
	for key, value := range values {
		if !safeIdent(key) {
			return 0, fmt.Errorf("invalid sqlite column name %q", key)
		}
		columns = append(columns, key)
		args = append(args, value)
	}
	sort.Strings(columns)
	args = args[:0]
	for _, key := range columns {
		args = append(args, values[key])
	}
	if len(parts) > 1 && strings.TrimSpace(parts[1]) != "" {
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, errors.New("sqlite row selector must be numeric rowid")
		}
		sets := make([]string, 0, len(columns))
		for _, col := range columns {
			sets = append(sets, quoteIdent(col)+" = ?")
		}
		args = append(args, id)
		res, err := db.Exec(fmt.Sprintf("UPDATE %s SET %s WHERE rowid = ?", quoteIdent(table), strings.Join(sets, ", ")), args...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(columns)), ",")
	quoted := make([]string, len(columns))
	for i, col := range columns {
		quoted[i] = quoteIdent(col)
	}
	res, err := db.Exec(fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", quoteIdent(table), strings.Join(quoted, ", "), placeholders), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func querySQLite(db *sql.DB, query string, limit int) ([]map[string]any, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "select") {
		return nil, errors.New("only SELECT queries are supported")
	}
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var result []map[string]any
	for rows.Next() {
		if len(result) >= limit {
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := map[string]any{}
		for i, col := range cols {
			switch v := vals[i].(type) {
			case []byte:
				row[col] = string(v)
			default:
				row[col] = v
			}
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func safeIdent(value string) bool {
	if value == "" {
		return false
	}
	for i, r := range value {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || (i > 0 && r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func quoteIdent(value string) string { return `"` + strings.ReplaceAll(value, `"`, `""`) + `"` }

func writeSection(b *strings.Builder, title string, items []string) {
	b.WriteString("## ")
	b.WriteString(title)
	b.WriteString("\n")
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		for i, line := range strings.Split(item, "\n") {
			line = strings.TrimRight(line, " \t")
			if i == 0 {
				b.WriteString("- ")
			} else {
				b.WriteString("  ")
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	b.WriteByte('\n')
}

func defaultList(values []string, fallback string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	if len(out) == 0 {
		return []string{fallback}
	}
	return out
}

func maxOrDefault(value, fallback int) int {
	if value <= 0 {
		return fallback
	}
	if value < 200 {
		return 200
	}
	return value
}

func limitMarkdown(value string, maxChars int) (string, bool) {
	if len(value) <= maxChars {
		return value, false
	}
	suffix := "\n... truncated ...\n"
	if maxChars <= len(suffix) {
		return value[:maxChars], true
	}
	return value[:maxChars-len(suffix)] + suffix, true
}

func runAstGrep(cwd string, args ...string) (string, error) {
	bin, err := exec.LookPath("ast-grep")
	if err != nil {
		return "", errors.New("ast-grep executable is required for ast_grep, ast_preview, and ast_rewrite")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("ast-grep failed: %w: %s", err, string(out))
	}
	return string(out), nil
}

func cloneTodos(in []TodoPhase) []TodoPhase {
	out := make([]TodoPhase, len(in))
	for i, phase := range in {
		out[i].Phase = phase.Phase
		out[i].Items = append([]TodoItem(nil), phase.Items...)
	}
	return out
}

func normalizeTodoSet(in []TodoSet) ([]TodoPhase, []string, error) {
	if len(in) == 0 {
		return nil, nil, todoValidationError{code: "missing_todos", message: "todo_update action=set requires todos", field: "todos", hint: "Call todo_update with action=set and todos containing content/status/priority entries."}
	}
	phaseIndex := map[string]int{}
	seenTasks := map[string]bool{}
	var phases []TodoPhase
	var warnings []string
	for i, item := range in {
		text := strings.TrimSpace(item.Content)
		if text == "" {
			return nil, warnings, todoValidationError{code: "empty_item", message: "todo content is required", field: fmt.Sprintf("todos[%d].content", i), hint: "Remove empty todos or replace them with concrete tasks."}
		}
		status, statusWarning, err := normalizeTodoStatus(item.Status, fmt.Sprintf("todos[%d].status", i))
		if err != nil {
			return nil, warnings, err
		}
		if statusWarning != "" {
			warnings = append(warnings, statusWarning)
		}
		priority, priorityWarning, err := normalizeTodoPriority(item.Priority, fmt.Sprintf("todos[%d].priority", i))
		if err != nil {
			return nil, warnings, err
		}
		if priorityWarning != "" {
			warnings = append(warnings, priorityWarning)
		}
		phase := strings.TrimSpace(item.Phase)
		if phase == "" {
			phase = "Todos"
		}
		key := strings.ToLower(phase)
		idx, ok := phaseIndex[key]
		if !ok {
			phaseIndex[key] = len(phases)
			phases = append(phases, TodoPhase{Phase: phase})
			idx = len(phases) - 1
		}
		taskKey := strings.ToLower(phase) + "\x00" + strings.ToLower(text)
		if seenTasks[taskKey] {
			warnings = append(warnings, fmt.Sprintf("removed duplicate task %q from phase %q", text, phase))
			continue
		}
		seenTasks[taskKey] = true
		phases[idx].Items = append(phases[idx].Items, TodoItem{Text: text, Status: status, Priority: priority})
	}
	return phases, warnings, nil
}

func normalizeTodoStatus(status, field string) (string, string, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		return "pending", "defaulted empty todo status to pending", nil
	}
	switch status {
	case "pending", "in_progress", "completed", "cancelled", "abandoned":
		return status, "", nil
	case "done":
		return "completed", "normalized todo status done to completed", nil
	case "todo":
		return "pending", "normalized todo status todo to pending", nil
	case "canceled":
		return "cancelled", "normalized todo status canceled to cancelled", nil
	default:
		return "", "", todoValidationError{code: "invalid_status", message: fmt.Sprintf("invalid todo status %q", status), field: field, hint: "Use pending, in_progress, completed, cancelled, or abandoned."}
	}
}

func normalizeTodoPriority(priority, field string) (string, string, error) {
	priority = strings.ToLower(strings.TrimSpace(priority))
	if priority == "" {
		return "medium", "defaulted empty todo priority to medium", nil
	}
	switch priority {
	case "high", "medium", "low":
		return priority, "", nil
	default:
		return "", "", todoValidationError{code: "invalid_priority", message: fmt.Sprintf("invalid todo priority %q", priority), field: field, hint: "Use high, medium, or low."}
	}
}

func flattenTodos(phases []TodoPhase) []TodoSet {
	out := []TodoSet{}
	for _, phase := range phases {
		for _, item := range phase.Items {
			priority := item.Priority
			if priority == "" {
				priority = "medium"
			}
			out = append(out, TodoSet{Content: item.Text, Status: item.Status, Priority: priority, Phase: phase.Phase})
		}
	}
	return out
}

func normalizeTodoList(in []TodoSeed) ([]TodoPhase, []string, error) {
	if len(in) == 0 {
		return nil, nil, todoValidationError{code: "missing_list", message: "todo_update action=init requires list", field: "list", hint: "Call todo_update with action=init and list containing phase/items entries."}
	}
	out := make([]TodoPhase, 0, len(in))
	phaseIndex := map[string]int{}
	var warnings []string
	for i, phase := range in {
		name := strings.TrimSpace(phase.Phase)
		if name == "" {
			if len(in) == 1 {
				name = "Todos"
				warnings = append(warnings, "defaulted empty phase name to \"Todos\"")
			} else {
				return nil, warnings, todoValidationError{code: "missing_phase", message: "todo phase name is required", field: fmt.Sprintf("list[%d].phase", i), hint: "Provide a phase name, or use a single unnamed list item to default to Todos."}
			}
		}
		key := strings.ToLower(name)
		idx, exists := phaseIndex[key]
		if exists {
			warnings = append(warnings, fmt.Sprintf("merged duplicate phase %q", name))
		} else {
			phaseIndex[key] = len(out)
			out = append(out, TodoPhase{Phase: name})
			idx = len(out) - 1
		}
		seenItems := map[string]bool{}
		for _, existing := range out[idx].Items {
			seenItems[strings.ToLower(existing.Text)] = true
		}
		for j, item := range phase.Items {
			text := strings.TrimSpace(item)
			if text == "" {
				return nil, warnings, todoValidationError{code: "empty_item", message: "todo item text is required", field: fmt.Sprintf("list[%d].items[%d]", i, j), hint: "Remove empty todo items or replace them with concrete tasks."}
			}
			itemKey := strings.ToLower(text)
			if seenItems[itemKey] {
				warnings = append(warnings, fmt.Sprintf("removed duplicate task %q from phase %q", text, name))
				continue
			}
			seenItems[itemKey] = true
			out[idx].Items = append(out[idx].Items, TodoItem{Text: text, Status: "pending", Priority: "medium"})
		}
	}
	return out, warnings, nil
}

func todoAppend(phases []TodoPhase, phase string, items []string) ([]TodoPhase, error) {
	phase = strings.TrimSpace(phase)
	if phase == "" {
		phase = "Todos"
	}
	if len(items) == 0 {
		return nil, todoValidationError{code: "missing_items", message: "todo_update action=append requires items", field: "items", hint: "Call todo_update with action=append and one or more items."}
	}
	idx := findPhase(phases, phase)
	if idx < 0 {
		phases = append(phases, TodoPhase{Phase: phase})
		idx = len(phases) - 1
	}
	for _, item := range items {
		text := strings.TrimSpace(item)
		if text == "" {
			return nil, todoValidationError{code: "empty_item", message: "todo append item cannot be empty", field: "items", hint: "Remove empty items or replace them with concrete tasks."}
		}
		phases[idx].Items = append(phases[idx].Items, TodoItem{Text: text, Status: "pending", Priority: "medium"})
	}
	return phases, nil
}

func todoSet(phases []TodoPhase, phase, task, status string, wholePhase bool) error {
	pi, ti, err := findTodo(phases, phase, task, wholePhase)
	if err != nil {
		return err
	}
	if wholePhase {
		for i := range phases[pi].Items {
			phases[pi].Items[i].Status = status
		}
		return nil
	}
	phases[pi].Items[ti].Status = status
	return nil
}

func todoDone(phases []TodoPhase, phase, task string) ([]string, error) {
	pi, ti, err := findTodo(phases, phase, task, task == "")
	if err != nil {
		return nil, err
	}
	var completed []string
	if task == "" {
		for i := range phases[pi].Items {
			if phases[pi].Items[i].Status != "completed" {
				completed = append(completed, phases[pi].Items[i].Text)
			}
			phases[pi].Items[i].Status = "completed"
		}
		return completed, nil
	}
	if phases[pi].Items[ti].Status != "completed" {
		completed = append(completed, phases[pi].Items[ti].Text)
	}
	phases[pi].Items[ti].Status = "completed"
	return completed, nil
}

func todoRemove(phases []TodoPhase, phase, task string) ([]TodoPhase, error) {
	if strings.TrimSpace(phase) == "" && strings.TrimSpace(task) == "" {
		return nil, nil
	}
	pi, ti, err := findTodo(phases, phase, task, task == "")
	if err != nil {
		return nil, err
	}
	if task == "" {
		return append(phases[:pi], phases[pi+1:]...), nil
	}
	phases[pi].Items = append(phases[pi].Items[:ti], phases[pi].Items[ti+1:]...)
	return phases, nil
}

func findPhase(phases []TodoPhase, phase string) int {
	needle := strings.ToLower(strings.TrimSpace(phase))
	for i, item := range phases {
		if strings.ToLower(item.Phase) == needle {
			return i
		}
	}
	return -1
}

func findTodo(phases []TodoPhase, phase, task string, wholePhase bool) (int, int, error) {
	pi := 0
	if strings.TrimSpace(phase) != "" {
		pi = findPhase(phases, phase)
		if pi < 0 {
			return 0, 0, todoValidationError{code: "missing_phase", message: fmt.Sprintf("todo phase %q not found", phase), field: "phase", hint: "Use todo_view to inspect phases, or todo_update action=append to create the phase."}
		}
	} else if len(phases) == 0 {
		return 0, 0, todoValidationError{code: "empty_todo", message: "todo list is empty", hint: "Call todo_update action=init before starting, completing, dropping, or removing tasks."}
	}
	if wholePhase {
		return pi, -1, nil
	}
	needle := strings.ToLower(strings.TrimSpace(task))
	if needle == "" {
		return 0, 0, todoValidationError{code: "missing_task", message: "todo task is required", field: "task", hint: "Provide a task substring, or provide only phase for whole-phase operations that support it."}
	}
	matches := []int{}
	for i, item := range phases[pi].Items {
		if strings.Contains(strings.ToLower(item.Text), needle) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 1 {
		return pi, matches[0], nil
	}
	if len(matches) > 1 {
		return 0, 0, todoValidationError{code: "ambiguous_task", message: fmt.Sprintf("todo task %q matched multiple tasks", task), field: "task", hint: "Provide the phase and a longer task substring."}
	}
	return 0, 0, todoValidationError{code: "missing_task", message: fmt.Sprintf("todo task %q not found", task), field: "task", hint: "Use todo_view to inspect tasks, or todo_update action=append to add the task."}
}

func formatTodos(phases []TodoPhase) string {
	if len(phases) == 0 {
		return "No todos."
	}
	var out strings.Builder
	for _, phase := range phases {
		fmt.Fprintf(&out, "%s\n", phase.Phase)
		for _, item := range phase.Items {
			mark := " "
			if item.Status == "completed" {
				mark = "x"
			} else if item.Status == "in_progress" {
				mark = ">"
			} else if item.Status == "abandoned" {
				mark = "-"
			}
			fmt.Fprintf(&out, "- [%s] %s\n", mark, item.Text)
		}
	}
	return strings.TrimSpace(out.String())
}

func readTool(name, title, description string) mcp.ToolSpec {
	return mcp.ToolSpec{Name: name, Title: title, Description: description, ReadOnly: true, Idempotent: true, OpenWorld: false}
}

func openWorldReadTool(name, title, description string) mcp.ToolSpec {
	return mcp.ToolSpec{Name: name, Title: title, Description: description, ReadOnly: true, Idempotent: true, OpenWorld: true}
}

func destructiveLocalTool(name, title, description string) mcp.ToolSpec {
	return mcp.ToolSpec{Name: name, Title: title, Description: description, ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: false}
}

func destructiveOpenWorldTool(name, title, description string) mcp.ToolSpec {
	return mcp.ToolSpec{Name: name, Title: title, Description: description, ReadOnly: false, Destructive: false, Idempotent: false, OpenWorld: true}
}

func truncate(value string, max int) string {
	result, _ := truncateFlag(value, max)
	return result
}

func truncateFlag(value string, max int) (string, bool) {
	if len(value) <= max {
		return value, false
	}
	return value[:max] + fmt.Sprintf("\n... truncated %d bytes", len(value)-max), true
}
