package tools

import (
	"context"
	"strings"

	"github.com/divyam234/codeforge/internal/lsp"
)

type AstPreviewInput struct {
	CWDInput
	Ops   []AstEditOp `json:"ops"`
	Paths []string    `json:"paths,omitempty"`
}

type AstRewriteInput struct {
	CWDInput
	Ops         []AstEditOp `json:"ops"`
	Paths       []string    `json:"paths,omitempty"`
	OperationID string      `json:"operation_id,omitempty" jsonschema:"Optional retry identity for the mutating ast_rewrite tool."`
}

type TodoViewInput struct {
	CWDInput
}

type TodoUpdateInput struct {
	CWDInput
	Action      string     `json:"action" jsonschema:"Todo mutation: set, init, start, done, drop, rm, append, or archive."`
	Todos       []TodoSet  `json:"todos,omitempty" jsonschema:"Full replacement todo list for action=set."`
	List        []TodoSeed `json:"list,omitempty"`
	Phase       string     `json:"phase,omitempty"`
	Task        string     `json:"task,omitempty"`
	Items       []string   `json:"items,omitempty"`
	OperationID string     `json:"operation_id,omitempty" jsonschema:"Optional retry identity. Reusing the same ID with identical input replays the prior successful result for up to 24 hours."`
}

type PlanDraftInput struct {
	CWDInput
	Task        string   `json:"task" jsonschema:"User request or desired outcome to plan for."`
	Evidence    []string `json:"evidence,omitempty" jsonschema:"Files, commands, diagnostics, docs, or explicit user constraints already inspected."`
	Constraints []string `json:"constraints,omitempty" jsonschema:"Safety limits, compatibility needs, repo conventions, test requirements, or tool-call budget."`
	MaxChars    int      `json:"max_chars,omitempty" jsonschema:"Maximum markdown characters to return. Defaults to 8000."`
}

type PlanStatusInput struct {
	CWDInput
	MaxChars int `json:"max_chars,omitempty" jsonschema:"Maximum markdown characters to return. Defaults to 8000."`
}

type PlanControlInput struct {
	CWDInput
	Action      string   `json:"action" jsonschema:"Persisted workflow mutation: start, revise, approve, build, or reset."`
	PlanID      string   `json:"plan_id,omitempty" jsonschema:"Plan id returned by start/status; required for revise, approve, and build when changing a non-active plan."`
	Task        string   `json:"task,omitempty" jsonschema:"Desired outcome; required for action=start."`
	Markdown    string   `json:"markdown,omitempty" jsonschema:"Full plan markdown; required for action=revise and optional for action=start."`
	Evidence    []string `json:"evidence,omitempty"`
	Constraints []string `json:"constraints,omitempty"`
	MaxChars    int      `json:"max_chars,omitempty"`
	OperationID string   `json:"operation_id,omitempty" jsonschema:"Optional retry identity. Reusing the same ID with identical input replays the prior successful result for up to 24 hours."`
}

type LSPInspectInput struct {
	CWDInput
	Action  string `json:"action" jsonschema:"Inspection action: status, capabilities, or diagnostics."`
	File    string `json:"file,omitempty"`
	Timeout int    `json:"timeout,omitempty" jsonschema:"Diagnostics timeout in milliseconds, up to 60000."`
}

type JobStatusInput struct {
	Action string `json:"action" jsonschema:"Read-only job action: poll or list."`
	ID     string `json:"id,omitempty" jsonschema:"Job/session ID returned by bash or job_control start; required for poll."`
	Cursor int64  `json:"cursor,omitempty" jsonschema:"Output cursor for poll. Defaults to zero."`
}

type JobControlInput struct {
	CWDInput
	Action         string            `json:"action" jsonschema:"Job mutation: start, write, cancel, or forget."`
	ID             string            `json:"id,omitempty" jsonschema:"Job/session ID; required for write, cancel, and forget."`
	Command        string            `json:"command,omitempty"`
	Argv           []string          `json:"argv,omitempty"`
	Environment    map[string]string `json:"environment,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	Input          string            `json:"input,omitempty"`
	CloseAfter     bool              `json:"close_after,omitempty"`
}

func (r *Registry) astPreview(ctx context.Context, input AstPreviewInput) (AstEditOutput, error) {
	return r.astEdit(ctx, AstEditInput{CWDInput: input.CWDInput, Ops: input.Ops, Paths: input.Paths, Apply: false})
}

func (r *Registry) astRewrite(ctx context.Context, input AstRewriteInput) (AstEditOutput, error) {
	return r.astEdit(ctx, AstEditInput{CWDInput: input.CWDInput, Ops: input.Ops, Paths: input.Paths, Apply: true, OperationID: input.OperationID})
}

func (r *Registry) todoView(ctx context.Context, input TodoViewInput) (TodoOutput, error) {
	return r.todo(ctx, TodoInput{CWDInput: input.CWDInput, Op: "view"})
}

func (r *Registry) todoUpdate(ctx context.Context, input TodoUpdateInput) (TodoOutput, error) {
	return r.todo(ctx, TodoInput{
		CWDInput: input.CWDInput, Op: input.Action, Todos: input.Todos, List: input.List,
		Phase: input.Phase, Task: input.Task, Items: input.Items, OperationID: input.OperationID,
	})
}

func (r *Registry) planDraft(ctx context.Context, input PlanDraftInput) (PlanOutput, error) {
	return r.plan(ctx, PlanInput{
		CWDInput: input.CWDInput, Op: "draft", Task: input.Task,
		Evidence: input.Evidence, Constraints: input.Constraints, MaxChars: input.MaxChars,
	})
}

func (r *Registry) planStatus(ctx context.Context, input PlanStatusInput) (PlanOutput, error) {
	return r.plan(ctx, PlanInput{CWDInput: input.CWDInput, Op: "status", MaxChars: input.MaxChars})
}

func (r *Registry) planControl(ctx context.Context, input PlanControlInput) (PlanOutput, error) {
	return r.plan(ctx, PlanInput{
		CWDInput: input.CWDInput, Op: input.Action, PlanID: input.PlanID, Task: input.Task,
		Markdown: input.Markdown, Evidence: input.Evidence, Constraints: input.Constraints,
		MaxChars: input.MaxChars, OperationID: input.OperationID,
	})
}

func (r *Registry) lspInspect(ctx context.Context, input LSPInspectInput) (lsp.Result, error) {
	return r.lsp(ctx, LSPInput{CWDInput: input.CWDInput, Action: input.Action, File: input.File, Timeout: input.Timeout})
}

func (r *Registry) jobStatus(ctx context.Context, input JobStatusInput) (JobOutput, error) {
	return r.job(ctx, JobInput{Action: strings.ToLower(input.Action), ID: input.ID, Cursor: input.Cursor})
}

func (r *Registry) jobControl(ctx context.Context, input JobControlInput) (JobOutput, error) {
	return r.job(ctx, JobInput{
		CWDInput: input.CWDInput, Action: strings.ToLower(input.Action), ID: input.ID,
		Command: input.Command, Argv: input.Argv, Environment: input.Environment,
		TimeoutSeconds: input.TimeoutSeconds, Input: input.Input, CloseAfter: input.CloseAfter,
	})
}
