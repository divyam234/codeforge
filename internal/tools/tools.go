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

	"github.com/divyam234/codeforge/internal/lsp"
	"github.com/divyam234/codeforge/internal/mcp"
	proc "github.com/divyam234/codeforge/internal/process"
	"github.com/divyam234/codeforge/internal/storage"
	"github.com/divyam234/codeforge/internal/workspace"
	_ "modernc.org/sqlite"
)

type Registry struct {
	Root             string
	MaxFileBytes     int64
	MaxSearchResults int
	MaxTreeEntries   int
	AllowDelete      bool
	Store            *storage.Store
	Processes        *proc.Manager
	ForegroundYield  time.Duration

	mu            sync.Mutex
	todoCache     map[string]*todoState
	workflowCache map[string]*workflowState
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

type WorkspaceInput struct {
	CWDInput
	Action string `json:"action,omitempty" jsonschema:"Workspace action: info, bootstrap, instructions, skills, or skill. Defaults to info."`
	Name   string `json:"name,omitempty" jsonschema:"Skill name for action=skill."`
}

type WorkspaceOutput struct {
	WorkspaceRoot   string            `json:"workspace_root"`
	CWD             string            `json:"cwd"`
	CommandPolicy   string            `json:"command_policy,omitempty"`
	AllowedCommands []string          `json:"allowed_commands,omitempty"`
	StateDB         string            `json:"state_db,omitempty"`
	DeleteEnabled   bool              `json:"delete_enabled,omitempty"`
	EditingWorkflow string            `json:"editing_workflow,omitempty"`
	CommandWorkflow string            `json:"command_workflow,omitempty"`
	WorkflowMode    string            `json:"workflow_mode,omitempty"`
	WorkflowStatus  string            `json:"workflow_status,omitempty"`
	ActivePlanID    string            `json:"active_plan_id,omitempty"`
	Instructions    []InstructionFile `json:"instructions,omitempty"`
	Skills          []SkillSummary    `json:"skills,omitempty"`
	Skill           *SkillDetail      `json:"skill,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
}

type InstructionFile struct {
	Path    string `json:"path"`
	Scope   string `json:"scope"`
	Content string `json:"content"`
	Bytes   int    `json:"bytes"`
}

type SkillSummary struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Triggers    []string `json:"triggers,omitempty"`
	Source      string   `json:"source"`
	Path        string   `json:"path"`
	Overrides   string   `json:"overrides,omitempty"`
}

type SkillDetail struct {
	SkillSummary
	Content string `json:"content"`
	Bytes   int    `json:"bytes"`
}

type ReadInput struct {
	CWDInput
	Path          string `json:"path" jsonschema:"File or directory path relative to cwd. Directories return a bounded tree."`
	StartLine     int    `json:"start_line,omitempty" jsonschema:"First line, one-based, for file reads."`
	EndLine       int    `json:"end_line,omitempty" jsonschema:"Last line, inclusive, for file reads."`
	Mode          string `json:"mode,omitempty" jsonschema:"File read mode: hashline or plain. Defaults to hashline."`
	Depth         int    `json:"depth,omitempty" jsonschema:"Directory recursion depth from 0 to 20. Defaults to 2 for directories."`
	MaxEntries    int    `json:"max_entries,omitempty" jsonschema:"Maximum directory entries to return."`
	IncludeHidden bool   `json:"include_hidden,omitempty" jsonschema:"Include hidden files except ignored dependency and VCS directories."`
	Query         string `json:"query,omitempty" jsonschema:"SQLite query when reading a .db/.sqlite file."`
}

type ReadOutput struct {
	CWD       string                `json:"cwd"`
	Path      string                `json:"path"`
	Type      string                `json:"type"`
	File      *workspace.ReadResult `json:"file,omitempty"`
	Entries   []workspace.TreeEntry `json:"entries,omitempty"`
	Content   string                `json:"content,omitempty"`
	Tables    []string              `json:"tables,omitempty"`
	Rows      []map[string]any      `json:"rows,omitempty"`
	Truncated bool                  `json:"truncated,omitempty"`
}

type WriteInput struct {
	CWDInput
	Path             string `json:"path"`
	Content          string `json:"content"`
	ExpectedSnapshot string `json:"expected_snapshot,omitempty"`
	CreateOnly       bool   `json:"create_only,omitempty"`
}

type WriteOutput struct {
	CWD     string                `json:"cwd"`
	Type    string                `json:"type"`
	Result  workspace.WriteResult `json:"result,omitempty"`
	Archive map[string]any        `json:"archive,omitempty"`
	SQLite  map[string]any        `json:"sqlite,omitempty"`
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
	Ops   []AstEditOp `json:"ops"`
	Paths []string    `json:"paths"`
	Apply bool        `json:"apply,omitempty" jsonschema:"Apply changes. Defaults to false for preview."`
}

type AstEditOutput struct {
	CWD     string `json:"cwd"`
	Applied bool   `json:"applied"`
	Output  string `json:"output"`
}

type TodoInput struct {
	CWDInput
	Op    string     `json:"op" jsonschema:"Todo operation: set, init, view, start, done, drop, rm, append, archive."`
	Todos []TodoSet  `json:"todos,omitempty" jsonschema:"Full replacement todo list for op=set."`
	List  []TodoSeed `json:"list,omitempty"`
	Phase string     `json:"phase,omitempty"`
	Task  string     `json:"task,omitempty"`
	Items []string   `json:"items,omitempty"`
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
	Path     string               `json:"path"`
	Snapshot string               `json:"snapshot"`
	Edits    []workspace.HashEdit `json:"edits"`
}

type EditOutput struct {
	CWD    string               `json:"cwd"`
	Result workspace.EditResult `json:"result"`
}

type FindInput struct {
	CWDInput
	Pattern       string `json:"pattern" jsonschema:"Glob pattern such as **/*.go."`
	Path          string `json:"path,omitempty" jsonschema:"Starting directory relative to cwd, or an absolute path for read-only inspection."`
	IncludeHidden bool   `json:"include_hidden,omitempty"`
	MaxResults    int    `json:"max_results,omitempty"`
}

type FindOutput struct {
	CWD       string   `json:"cwd"`
	Paths     []string `json:"paths"`
	Truncated bool     `json:"truncated"`
}

type SearchInput struct {
	CWDInput
	Query         string `json:"query"`
	Path          string `json:"path,omitempty" jsonschema:"Starting path relative to cwd, or an absolute path for read-only inspection."`
	Glob          string `json:"glob,omitempty"`
	Regex         bool   `json:"regex,omitempty"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	IncludeHidden bool   `json:"include_hidden,omitempty"`
	MaxResults    int    `json:"max_results,omitempty"`
}

type SearchOutput struct {
	CWD       string                  `json:"cwd"`
	Matches   []workspace.SearchMatch `json:"matches"`
	Truncated bool                    `json:"truncated"`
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
	Action         string            `json:"action" jsonschema:"Job action: start, poll, list, write, cancel, or forget."`
	ID             string            `json:"id,omitempty" jsonschema:"Job/session ID returned by bash or job start."`
	Cursor         int64             `json:"cursor,omitempty"`
	Command        string            `json:"command,omitempty"`
	Argv           []string          `json:"argv,omitempty"`
	Environment    map[string]string `json:"environment,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	Input          string            `json:"input,omitempty"`
	CloseAfter     bool              `json:"close_after,omitempty"`
}

type JobOutput struct {
	Action    string                `json:"action"`
	Started   *proc.StartResult     `json:"started,omitempty"`
	Poll      *proc.PollResult      `json:"poll,omitempty"`
	Processes []proc.ProcessSummary `json:"processes,omitempty"`
	Count     int                   `json:"count,omitempty"`
	Written   int                   `json:"written,omitempty"`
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
}

type PlanOutput struct {
	CWD        string   `json:"cwd"`
	Op         string   `json:"op,omitempty"`
	Mode       string   `json:"mode"`
	Status     string   `json:"status"`
	PlanID     string   `json:"plan_id,omitempty"`
	Title      string   `json:"title,omitempty"`
	Markdown   string   `json:"markdown"`
	Chars      int      `json:"chars"`
	Sections   []string `json:"sections"`
	ApprovedAt string   `json:"approved_at,omitempty"`
	BuiltAt    string   `json:"built_at,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}

type HandoffInput struct {
	CWDInput
	Task               string `json:"task" jsonschema:"Task to hand off for review or coordination."`
	Question           string `json:"question,omitempty" jsonschema:"Specific reviewer ask, such as find risks or check validation gaps."`
	MaxChars           int    `json:"max_chars,omitempty" jsonschema:"Maximum markdown characters to return. Defaults to 12000."`
	IncludeDiff        bool   `json:"include_diff,omitempty" jsonschema:"Include git diff stat in addition to status."`
	IncludeTodo        bool   `json:"include_todo,omitempty" jsonschema:"Include current todo state. Defaults to true."`
	IncludeDiagnostics bool   `json:"include_diagnostics,omitempty" jsonschema:"Include CLI-backed LSP diagnostics when available."`
}

type HandoffOutput struct {
	CWD      string   `json:"cwd"`
	Packet   string   `json:"packet"`
	Chars    int      `json:"chars"`
	Included []string `json:"included"`
	Omitted  []string `json:"omitted,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

type ReviewInput struct {
	CWDInput
	Validation []string `json:"validation,omitempty" jsonschema:"Validation commands and observed results to include in the final review."`
	MaxChars   int      `json:"max_chars,omitempty" jsonschema:"Maximum markdown characters to return. Defaults to 10000."`
}

type ReviewOutput struct {
	CWD       string   `json:"cwd"`
	Markdown  string   `json:"markdown"`
	Chars     int      `json:"chars"`
	Warnings  []string `json:"warnings,omitempty"`
	GitStatus string   `json:"git_status,omitempty"`
	DiffStat  string   `json:"diff_stat,omitempty"`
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
	mcp.AddTool(server, readTool("workspace", "Inspect workspace", "Use this when you need the resolved cwd, workflow mode, repository instructions, or available skills. For substantial work call action=bootstrap once; do not use this to read ordinary source files."), r.workspaceInfo)
	mcp.AddTool(server, openWorldReadTool("read", "Read path or URL", "Use this when you know the exact file, directory, archive, database, notebook, PDF, or HTTP URL to inspect. Use mode=hashline before edit; do not use this to search unknown paths or content."), r.read)
	mcp.AddTool(server, destructiveLocalTool("write", "Create or replace content", "Use this to create a new file or intentionally replace a complete file, archive entry, or SQLite row. For a small existing-file change use read(mode=hashline) followed by edit instead; provide expected_snapshot when replacing content."), r.write)
	mcp.AddTool(server, destructiveLocalTool("edit", "Apply anchored file edits", "Use this for precise changes to an existing text file after read(mode=hashline). Supply the exact snapshot and line hashes from that read; do not guess anchors or use this for new files."), r.edit)
	mcp.AddTool(server, readTool("find", "Find paths by glob", "Use this when you know a filename or glob pattern but not the exact path, such as **/*.go. It searches names only; use search for text content and read when the exact path is known."), r.find)
	mcp.AddTool(server, readTool("search", "Search text content", "Use this to locate literal text or regular-expression matches across files and receive paths, line numbers, and line hashes. Do not use it for filename-only lookup or structural syntax matching."), r.search)
	mcp.AddTool(server, readTool("ast_grep", "Search code syntax", "Use this when the request depends on code structure rather than text, such as finding function calls regardless of formatting. Requires ast-grep; use search for plain text and find for paths."), r.astGrep)
	mcp.AddTool(server, destructiveLocalTool("ast_edit", "Rewrite code syntax", "Use this to preview or apply repeated structural code rewrites with ast-grep. Preview with apply=false first; do not use for a small anchored edit or when ast-grep is unavailable."), r.astEdit)
	mcp.AddTool(server, destructiveLocalTool("plan", "Control plan and build mode", "Use this for risky work that needs a persisted plan or an explicit read-only planning gate. Follow start, revise if needed, approve, then build; use status to inspect state and do not call for small direct work."), r.plan)
	mcp.AddTool(server, readTool("handoff", "Create reviewer handoff", "Use this when another ChatGPT conversation, agent, or reviewer needs a bounded packet of task and repository state. Include a specific reviewer question; do not use it as the final validation review."), r.handoff)
	mcp.AddTool(server, readTool("review", "Review completion evidence", "Use this near the end of substantial work to summarize repository changes, todos, validation evidence, and warnings. Do not call before relevant validation commands have finished."), r.review)
	mcp.AddTool(server, destructiveLocalTool("todo", "Track execution tasks", "Use this to view or update persisted multi-step work for the current repository. Prefer op=set for an explicit full state; inspect applied and error.hint before assuming a mutation succeeded."), r.todo)
	mcp.AddTool(server, destructiveLocalTool("lsp", "Inspect language tooling", "Use this for detected tooling, capabilities, and compiler-backed diagnostics. Do not request semantic actions unless capabilities reports them as available; rename and apply operations may modify files."), r.lsp)
	mcp.AddTool(server, destructiveLocalTool("bash", "Run a foreground command", "Use this for normal Git, formatter, test, build, and diagnostic commands in cwd. Prefer argv; if the result is promoted to background, continue with job action=poll instead of starting the command again."), r.bash)
	mcp.AddTool(server, destructiveLocalTool("job", "Manage retained processes", "Use this only for retained background work: start a known long-lived process, poll using next_cursor, write stdin, cancel, list, or forget. Do not use action=start for ordinary commands that bash can complete inline."), r.job)
}

func (r *Registry) workspaceInfo(ctx context.Context, input WorkspaceInput) (WorkspaceOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return WorkspaceOutput{}, err
	}
	action := strings.ToLower(strings.TrimSpace(input.Action))
	if action == "" {
		action = "info"
	}
	value := WorkspaceOutput{
		WorkspaceRoot: r.root(),
		CWD:           ws.Root,
	}
	if scope, err := r.workflowScope(ctx, input.CWD); err == nil {
		if workflow, err := r.loadWorkflowState(ctx, scope.ID); err == nil {
			value.WorkflowMode = workflow.mode
			value.WorkflowStatus = workflow.status
			value.ActivePlanID = workflow.planID
		}
	}
	switch action {
	case "info":
		value.CommandPolicy = r.Processes.Policy()
		value.StateDB = r.stateDB()
		value.DeleteEnabled = ws.AllowDelete
		value.EditingWorkflow = "read(mode=hashline) -> edit(snapshot + line hashes); use write for new files or full rewrites"
		value.CommandWorkflow = "bash for normal commands; job start only for servers, watchers, interactive programs, or known long jobs"
		if r.Processes.Policy() == "allowlist" {
			value.AllowedCommands = r.Processes.AllowedCommands()
		}
	case "bootstrap":
		value.Instructions, value.Warnings, err = r.instructionFiles(ctx, ws.Root)
		if err != nil {
			return WorkspaceOutput{}, err
		}
		var skillWarnings []string
		value.Skills, skillWarnings, err = r.discoverSkills(ctx, ws.Root)
		value.Warnings = append(value.Warnings, skillWarnings...)
		if err != nil {
			return WorkspaceOutput{}, err
		}
	case "instructions":
		value.Instructions, value.Warnings, err = r.instructionFiles(ctx, ws.Root)
		if err != nil {
			return WorkspaceOutput{}, err
		}
	case "skills":
		value.Skills, value.Warnings, err = r.discoverSkills(ctx, ws.Root)
		if err != nil {
			return WorkspaceOutput{}, err
		}
	case "skill":
		value.Skill, value.Warnings, err = r.loadSkill(ctx, ws.Root, input.Name)
		if err != nil {
			return WorkspaceOutput{}, err
		}
	default:
		return WorkspaceOutput{}, errors.New("workspace action must be info, bootstrap, instructions, skills, or skill")
	}
	return value, nil
}

func (r *Registry) stateDB() string {
	if r.Store == nil {
		return ""
	}
	return r.Store.Path()
}

func (r *Registry) read(_ context.Context, input ReadInput) (ReadOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return ReadOutput{}, err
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

func (r *Registry) write(ctx context.Context, input WriteInput) (WriteOutput, error) {
	if err := r.requireBuildMode(ctx, input.CWD, "write"); err != nil {
		return WriteOutput{}, err
	}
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
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return EditOutput{}, err
	}
	result, err := ws.EditFile(input.Path, input.Snapshot, input.Edits)
	return EditOutput{CWD: ws.Root, Result: result}, err
}

func (r *Registry) find(_ context.Context, input FindInput) (FindOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return FindOutput{}, err
	}
	if filepath.IsAbs(input.Path) {
		reader, path, err := r.absoluteReader(ws, input.Path)
		if err != nil {
			return FindOutput{}, err
		}
		paths, truncated, err := reader.Find(input.Pattern, path, input.IncludeHidden, input.MaxResults)
		return FindOutput{CWD: ws.Root, Paths: paths, Truncated: truncated}, err
	}
	paths, truncated, err := ws.Find(input.Pattern, input.Path, input.IncludeHidden, input.MaxResults)
	return FindOutput{CWD: ws.Root, Paths: paths, Truncated: truncated}, err
}

func (r *Registry) search(_ context.Context, input SearchInput) (SearchOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return SearchOutput{}, err
	}
	if mapped, ok := r.internalPath(input.Path); ok {
		input.Path = mapped
	}
	if archivePath, entry, ok := splitArchiveTarget(input.Path); ok {
		content, err := readZipEntry(ws, archivePath, entry)
		if err != nil {
			return SearchOutput{}, err
		}
		matches, err := searchString(input.Path, content, input.Query, input.Regex, input.CaseSensitive, input.MaxResults)
		return SearchOutput{CWD: ws.Root, Matches: matches}, err
	}
	if isZipPath(input.Path) {
		matches, truncated, err := searchZip(ws, input.Path, input.Query, input.Regex, input.CaseSensitive, input.MaxResults)
		return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated}, err
	}
	if filepath.IsAbs(input.Path) {
		reader, path, err := r.absoluteReader(ws, input.Path)
		if err != nil {
			return SearchOutput{}, err
		}
		matches, truncated, err := reader.Search(input.Query, path, input.Glob, input.Regex, input.CaseSensitive, input.IncludeHidden, input.MaxResults)
		return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated}, err
	}
	matches, truncated, err := ws.Search(input.Query, input.Path, input.Glob, input.Regex, input.CaseSensitive, input.IncludeHidden, input.MaxResults)
	return SearchOutput{CWD: ws.Root, Matches: matches, Truncated: truncated}, err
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
	if input.Apply {
		if err := r.requireBuildMode(ctx, input.CWD, "ast_edit apply"); err != nil {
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
	for _, op := range input.Ops {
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
	return AstEditOutput{CWD: ws.Root, Applied: input.Apply, Output: combined.String()}, nil
}

func (r *Registry) plan(ctx context.Context, input PlanInput) (PlanOutput, error) {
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
			return PlanOutput{}, errors.New("markdown is required for plan op=revise")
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
		return PlanOutput{}, errors.New("plan op must be draft, start, revise, status, approve, build, or reset")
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

func (r *Registry) handoff(ctx context.Context, input HandoffInput) (HandoffOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return HandoffOutput{}, err
	}
	if strings.TrimSpace(input.Task) == "" {
		return HandoffOutput{}, errors.New("task is required")
	}
	warnings := []string{}
	included := []string{"workspace", "git_status"}
	omitted := []string{}
	gitStatus, gitWarnings := runGit(ctx, ws.Root, "status", "--short")
	warnings = append(warnings, gitWarnings...)
	var diffStat string
	if input.IncludeDiff {
		diffStat, gitWarnings = runGit(ctx, ws.Root, "diff", "--stat")
		warnings = append(warnings, gitWarnings...)
		included = append(included, "diff_stat")
	} else {
		omitted = append(omitted, "diff_stat")
	}
	includeTodo := input.IncludeTodo || !input.IncludeDiagnostics && !input.IncludeDiff
	todoSummary := ""
	if includeTodo {
		var todoErr error
		todoSummary, todoErr = r.currentTodoSummary(ctx, input.CWD)
		if todoErr != nil {
			warnings = append(warnings, "todo unavailable: "+todoErr.Error())
		}
		included = append(included, "todo")
	} else {
		omitted = append(omitted, "todo")
	}
	diagnostics := ""
	if input.IncludeDiagnostics {
		result, err := lsp.Run(lsp.Request{Action: "diagnostics", CWD: ws.Root, Timeout: 10000})
		if err != nil {
			warnings = append(warnings, "diagnostics unavailable: "+err.Error())
		} else {
			data, _ := json.MarshalIndent(result, "", "  ")
			diagnostics = string(data)
			included = append(included, "diagnostics")
		}
	} else {
		omitted = append(omitted, "diagnostics")
	}
	var b strings.Builder
	b.WriteString("# Handoff Packet\n\n")
	writeSection(&b, "Task", []string{strings.TrimSpace(input.Task)})
	writeSection(&b, "Repo Context", []string{"Workspace root: " + r.root(), "Resolved cwd: " + ws.Root})
	writeSection(&b, "Current State", []string{"Git status:\n" + emptyAs(gitStatus, "clean or unavailable"), "Todo:\n" + emptyAs(todoSummary, "not included or empty")})
	if diffStat != "" {
		writeSection(&b, "Diff Stat", []string{diffStat})
	}
	if diagnostics != "" {
		writeSection(&b, "Diagnostics", []string{diagnostics})
	}
	writeSection(&b, "Reviewer Ask", []string{emptyAs(strings.TrimSpace(input.Question), "Find risks, missing evidence, and validation gaps.")})
	packet, truncated := limitMarkdown(b.String(), maxOrDefault(input.MaxChars, 12000))
	if truncated {
		warnings = append(warnings, "handoff packet truncated to max_chars")
	}
	return HandoffOutput{CWD: ws.Root, Packet: packet, Chars: len(packet), Included: included, Omitted: omitted, Warnings: warnings}, nil
}

func (r *Registry) review(ctx context.Context, input ReviewInput) (ReviewOutput, error) {
	ws, err := r.workspace(input.CWD)
	if err != nil {
		return ReviewOutput{}, err
	}
	warnings := []string{}
	gitStatus, gitWarnings := runGit(ctx, ws.Root, "status", "--short")
	warnings = append(warnings, gitWarnings...)
	diffStat, gitWarnings := runGit(ctx, ws.Root, "diff", "--stat")
	warnings = append(warnings, gitWarnings...)
	jobs := r.Processes.List()
	if len(jobs) > 0 {
		warnings = append(warnings, fmt.Sprintf("%d retained job(s) still tracked", len(jobs)))
	}
	if len(input.Validation) == 0 {
		warnings = append(warnings, "no validation evidence supplied")
	}
	var b strings.Builder
	b.WriteString("# Final Review\n\n")
	writeSection(&b, "Git Status", []string{emptyAs(gitStatus, "clean")})
	writeSection(&b, "Diff Stat", []string{emptyAs(diffStat, "no unstaged diff stat")})
	todoSummary, todoErr := r.currentTodoSummary(ctx, input.CWD)
	if todoErr != nil {
		warnings = append(warnings, "todo unavailable: "+todoErr.Error())
	}
	writeSection(&b, "Todo", []string{emptyAs(todoSummary, "empty")})
	writeSection(&b, "Validation", defaultList(input.Validation, "No validation evidence supplied."))
	writeSection(&b, "Warnings", defaultList(warnings, "None."))
	markdown, truncated := limitMarkdown(b.String(), maxOrDefault(input.MaxChars, 10000))
	if truncated {
		warnings = append(warnings, "review truncated to max_chars")
	}
	return ReviewOutput{CWD: ws.Root, Markdown: markdown, Chars: len(markdown), Warnings: warnings, GitStatus: gitStatus, DiffStat: diffStat}, nil
}

func (r *Registry) todo(ctx context.Context, input TodoInput) (TodoOutput, error) {
	op := strings.ToLower(strings.TrimSpace(input.Op))
	if op == "" {
		op = "view"
	}
	if op != "view" {
		if err := r.requireBuildMode(ctx, input.CWD, "todo "+op); err != nil {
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
		err = todoValidationError{code: "invalid_op", message: "todo op must be set, init, view, start, done, drop, rm, append, or archive", field: "op", hint: "Use one of: set, init, view, start, done, drop, rm, append, archive."}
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
		return fmt.Errorf("%s is blocked in plan mode; call plan op=approve then plan op=build before mutating files, todos, jobs, or commands", tool)
	}
	return nil
}

func validateActivePlan(planID string, state *workflowState) error {
	if strings.TrimSpace(state.planID) == "" {
		return errors.New("no active plan; call plan op=start first")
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
		if err := r.requireBuildMode(ctx, input.CWD, "job start"); err != nil {
			return JobOutput{}, err
		}
		ws, err := r.workspace(input.CWD)
		if err != nil {
			return JobOutput{}, err
		}
		started, err := r.Processes.Start(proc.StartRequest{
			Command: input.Command, Argv: input.Argv, Environment: input.Environment,
			TimeoutSeconds: input.TimeoutSeconds, BaseDir: ws.Root,
		})
		return JobOutput{Action: "start", Started: &started}, err
	case "poll":
		poll, err := r.Processes.Poll(input.ID, input.Cursor)
		return JobOutput{Action: "poll", Poll: &poll}, err
	case "list":
		processes := r.Processes.List()
		return JobOutput{Action: "list", Processes: processes, Count: len(processes)}, nil
	case "write":
		if err := r.requireBuildMode(ctx, input.CWD, "job write"); err != nil {
			return JobOutput{}, err
		}
		if err := r.Processes.WriteStdin(input.ID, input.Input, input.CloseAfter); err != nil {
			return JobOutput{}, err
		}
		return JobOutput{Action: "write", Written: len(input.Input), Done: true}, nil
	case "cancel":
		if err := r.requireBuildMode(ctx, input.CWD, "job cancel"); err != nil {
			return JobOutput{}, err
		}
		if err := r.Processes.Cancel(input.ID); err != nil {
			return JobOutput{}, err
		}
		return JobOutput{Action: "cancel", Done: true}, nil
	case "forget":
		if err := r.Processes.Forget(input.ID); err != nil {
			return JobOutput{}, err
		}
		return JobOutput{Action: "forget", Done: true}, nil
	default:
		return JobOutput{}, errors.New("job action must be start, poll, list, write, cancel, or forget")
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

func (r *Registry) discoverSkills(ctx context.Context, cwd string) ([]SkillSummary, []string, error) {
	root := r.root()
	repoRoot := r.scopeRoot(ctx, cwd)
	skills := map[string]SkillSummary{}
	var warnings []string
	for _, source := range []struct {
		name string
		dir  string
	}{
		{name: "global", dir: globalSkillsDir()},
		{name: "repo", dir: filepath.Join(repoRoot, ".agents", "skills")},
	} {
		if source.dir == "" {
			continue
		}
		if source.name == "repo" && !isWithin(root, source.dir) {
			continue
		}
		found, sourceWarnings := scanSkillDir(root, source.name, source.dir)
		warnings = append(warnings, sourceWarnings...)
		for _, skill := range found {
			if previous, ok := skills[skill.Name]; ok && source.name == "repo" {
				skill.Overrides = previous.Source
			}
			skills[skill.Name] = skill
		}
	}
	out := make([]SkillSummary, 0, len(skills))
	for _, skill := range skills {
		out = append(out, skill)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, warnings, nil
}

func (r *Registry) loadSkill(ctx context.Context, cwd, name string) (*SkillDetail, []string, error) {
	name = strings.TrimSpace(name)
	if !safeSkillName(name) {
		return nil, nil, errors.New("skill name must contain only letters, numbers, underscores, dashes, or dots")
	}
	skills, warnings, err := r.discoverSkills(ctx, cwd)
	if err != nil {
		return nil, warnings, err
	}
	for _, skill := range skills {
		if skill.Name != name {
			continue
		}
		data, err := os.ReadFile(filepath.FromSlash(skill.Path))
		if err != nil {
			return nil, warnings, err
		}
		detail := &SkillDetail{SkillSummary: skill, Content: string(data), Bytes: len(data)}
		return detail, warnings, nil
	}
	return nil, warnings, fmt.Errorf("skill %q not found", name)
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

func globalSkillsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".agents", "skills")
}

func scanSkillDir(workspaceRoot, source, dir string) ([]SkillSummary, []string) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []string{fmt.Sprintf("scan skills %s: %v", filepath.ToSlash(dir), err)}
	}
	var skills []SkillSummary
	var warnings []string
	for _, entry := range entries {
		if !entry.IsDir() || !safeSkillName(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name(), "SKILL.md")
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || info.IsDir() {
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("stat skill %s: %v", filepath.ToSlash(path), err))
			}
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("resolve skill %s: %v", filepath.ToSlash(path), err))
			continue
		}
		if source == "repo" && !isWithin(workspaceRoot, resolved) {
			warnings = append(warnings, fmt.Sprintf("skipped skill %s: resolves outside workspace root", filepath.ToSlash(path)))
			continue
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("read skill %s: %v", filepath.ToSlash(path), err))
			continue
		}
		name, description, triggers := skillMetadata(entry.Name(), string(data))
		skills = append(skills, SkillSummary{Name: name, Description: description, Triggers: triggers, Source: source, Path: filepath.ToSlash(resolved)})
	}
	return skills, warnings
}

func skillMetadata(fallbackName, content string) (string, string, []string) {
	name := fallbackName
	var description string
	var triggers []string
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			line := strings.TrimSpace(lines[i])
			if line == "---" {
				break
			}
			key, value, ok := strings.Cut(line, ":")
			if ok {
				switch strings.ToLower(strings.TrimSpace(key)) {
				case "name":
					if v := strings.Trim(strings.TrimSpace(value), `"'`); v != "" && safeSkillName(v) {
						name = v
					}
				case "description":
					description = strings.Trim(strings.TrimSpace(value), `"'`)
				case "triggers":
					if strings.TrimSpace(value) != "" {
						triggers = append(triggers, strings.Trim(strings.TrimSpace(value), `"'`))
					}
				}
				continue
			}
			if strings.HasPrefix(line, "-") {
				trigger := strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "-")), `"'`)
				if trigger != "" {
					triggers = append(triggers, trigger)
				}
			}
		}
	}
	if description == "" {
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") {
				description = strings.TrimSpace(strings.TrimLeft(line, "#"))
				break
			}
		}
	}
	return name, description, triggers
}

func safeSkillName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
			continue
		}
		return false
	}
	return true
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

func searchZip(ws *workspace.Workspace, archivePath, query string, regex, caseSensitive bool, maxResults int) ([]workspace.SearchMatch, bool, error) {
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
		if len(matches) >= limit {
			return matches, true, nil
		}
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
		entryMatches, err := searchString(archivePath+":"+file.Name, string(data), query, regex, caseSensitive, limit-len(matches))
		if err != nil {
			return nil, false, err
		}
		matches = append(matches, entryMatches...)
	}
	return matches, false, nil
}

func searchString(path, content, query string, regexMode, caseSensitive bool, maxResults int) ([]workspace.SearchMatch, error) {
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("query is required")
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
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	var matches []workspace.SearchMatch
	for i, line := range strings.Split(content, "\n") {
		loc := re.FindStringIndex(line)
		if loc == nil {
			continue
		}
		matches = append(matches, workspace.SearchMatch{Path: path, Line: i + 1, Column: loc[0] + 1, Preview: strings.TrimSpace(line)})
		if len(matches) >= maxResults {
			break
		}
	}
	return matches, nil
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

func (r *Registry) currentTodoSummary(ctx context.Context, cwd string) (string, error) {
	scope, err := r.todoScope(ctx, cwd)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.loadTodoStateLocked(ctx, scope.ID)
	if err != nil {
		return "", err
	}
	return formatTodos(cloneTodos(state.todos)), nil
}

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

func emptyAs(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func runGit(ctx context.Context, cwd string, args ...string) (string, []string) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", []string{"git executable not found"}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, bin, "rev-parse", "--is-inside-work-tree")
	probe.Dir = cwd
	if out, err := probe.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "true" {
		return "", []string{"not a git repository"}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), []string{fmt.Sprintf("git %s failed: %v", strings.Join(args, " "), err)}
	}
	return string(out), nil
}

func runAstGrep(cwd string, args ...string) (string, error) {
	bin, err := exec.LookPath("ast-grep")
	if err != nil {
		return "", errors.New("ast-grep executable is required for ast_grep and ast_edit")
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
		return nil, nil, todoValidationError{code: "missing_todos", message: "todo set requires todos", field: "todos", hint: "Call todo op=set with todos containing content/status/priority entries."}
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
		return nil, nil, todoValidationError{code: "missing_list", message: "todo init requires list", field: "list", hint: "Call todo op=init with list containing phase/items entries."}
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
		return nil, todoValidationError{code: "missing_items", message: "todo append requires items", field: "items", hint: "Call todo op=append with one or more items."}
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
			return 0, 0, todoValidationError{code: "missing_phase", message: fmt.Sprintf("todo phase %q not found", phase), field: "phase", hint: "Run todo op=view to inspect phases, or use todo op=append to create the phase."}
		}
	} else if len(phases) == 0 {
		return 0, 0, todoValidationError{code: "empty_todo", message: "todo list is empty", hint: "Call todo op=init before starting, completing, dropping, or removing tasks."}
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
	return 0, 0, todoValidationError{code: "missing_task", message: fmt.Sprintf("todo task %q not found", task), field: "task", hint: "Run todo op=view to inspect tasks, or use todo op=append to add the task."}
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
