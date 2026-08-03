# CodeForge

CodeForge is a compact, model-neutral coding harness written in Go. ChatGPT or another MCP client performs the reasoning; CodeForge exposes typed workspace, instruction, read/write/edit, search, AST, planning, todo, command, job, and SQLite-backed runtime-state tools.

It uses the official `github.com/modelcontextprotocol/go-sdk` and runs as a streamable HTTP MCP server on port 8080. Logs go to stderr.

## Recommended Workflow

```text
workspace + instructions
       ↓
read / find / search / ast_grep / lsp / todo view
       ↓
plan op=start for risky work → approve → plan op=build
       ↓
todo / edit / ast_edit / write
       ↓
bash → completed inline or job poll after promotion
       ↓
validation → final response
```

CodeForge is cwd-scoped. Pass `cwd` explicitly when working in a subdirectory. There is no project selection workflow. `plan` is the persisted plan/build workflow gate and `todo` is persisted execution state. Todos and workflow mode are scoped from `cwd` to the containing Git repository root when available, otherwise to the resolved `cwd`.

## Tool Surface

| Tool | Purpose |
|---|---|
| `workspace` | Inspect workspace root, resolved cwd, command policy, state DB, and workflow state. |
| `instructions` | Load applicable AGENTS.md files in broad-to-specific scope order. |
| `read` | Read files, directories, zip entries, SQLite tables/queries, notebooks, URLs, and `workspace://` paths. PDFs are supported when `pdftotext` is installed. |
| `publish_image` | Return a local PNG, JPEG, WebP, or non-animated GIF as inline MCP image content for the model to view. |
| `write` | Atomically create or replace a UTF-8 file, zip entry, or SQLite row. |
| `edit` | Apply hash-anchored line edits against a `read` snapshot. |
| `find` | Find paths using glob patterns such as `**/*.go`. |
| `search` | Search text files and zip entries with literal or regex matching and line hashes. |
| `ast_grep` | Search code structurally using the external `ast-grep` executable. |
| `ast_edit` | Preview or apply structural rewrites using the external `ast-grep` executable. |
| `plan` | Draft plans, enter read-only plan mode, approve plans, and switch to build mode for execution. |
| `lsp` | Inspect language-tooling status/capabilities and run CLI-backed diagnostics. |
| `bash` | Run a command in cwd; long commands are promoted to retained jobs. |
| `job` | Start, poll, list, write stdin, cancel, or forget retained jobs. |

`plan op=start` enters read-only plan mode. In plan mode, `read`, `find`, and `search` can inspect absolute paths read-only, while `write`, `edit`, applied `ast_edit`, mutating `todo`, mutating `lsp`, `bash`, and mutating `job` actions are blocked until `plan op=approve` then `plan op=build` switch the scope to build mode. `plan op=draft` preserves the old stateless plan output behavior.

`todo` supports OpenCode-style full-list replacement with `op=set` and `todos=[{content,status,priority,phase}]`. It also returns structured recoverable errors for model-correctable input mistakes. Check `applied`; when it is `false`, use `error.code` and `error.hint` to retry. `todo op=init` automatically merges duplicate phases and reports warnings.

`find` and `search` use `ripgrep` when `rg` is available on `PATH`, and otherwise use the built-in Go scanner. The ripgrep backend respects `.gitignore`, `.ignore`, and `.rgignore` by default, skips binary files, and supports hidden/ignored opt-ins plus exclusion globs. Results identify their backend and whether they were truncated. The native fallback preserves the same typed result shape but warns that it does not apply ignore files. Narrow a truncated query rather than paging through broad results.

Every tool is registered through the Go SDK's generic `mcp.AddTool`. Input and output JSON Schemas are inferred from Go structs, arguments and outputs are validated, and successful calls include MCP `structuredContent`.

## HTTP Endpoint

The HTTP server exposes:

| Endpoint | Purpose |
|---|---|
| `POST /mcp` | Streamable HTTP MCP endpoint. |

For clients that support static credentials, set `CODEFORGE_API_KEY` to require `Authorization: Bearer <key>` or `X-API-Key: <key>` on the HTTP server. If no authentication variables are configured, HTTP authentication is disabled.

### ChatGPT OAuth

ChatGPT does not send custom API keys. CodeForge can host a minimal single-user OAuth authorization server using authorization code, mandatory PKCE S256, opaque one-hour access tokens, rotating 30-day refresh tokens, RFC 9728 protected-resource metadata, and persistent token storage at `CODEFORGE_STATE_DIR/oauth.db`.

Configure:

```bash
export CODEFORGE_API_KEY='a-long-random-login-password'
export CODEFORGE_PUBLIC_URL='https://codeforge.example.com'
export CODEFORGE_OAUTH_REDIRECT_URI='https://chatgpt.com/connector/oauth/<callback-id>'
export CODEFORGE_OAUTH_CLIENT_ID='codeforge-chatgpt' # optional default
```

In ChatGPT Developer mode, create an OAuth MCP app using `${CODEFORGE_PUBLIC_URL}/mcp`, the configured client ID, and no client secret. ChatGPT shows its exact callback URI while configuring the app; copy that value into `CODEFORGE_OAUTH_REDIRECT_URI`. On first authorization, CodeForge displays a browser login page where you enter `CODEFORGE_API_KEY`. The API key is not sent to ChatGPT.

OAuth mode requires an externally reachable HTTPS URL. When enabled, direct API-key bearer access is disabled so it cannot bypass OAuth. The OAuth discovery endpoints and login/token endpoints remain public; MCP calls require an audience-bound `codeforge:tools` access token.

## Tool Annotations

| Profile | Tools | `readOnlyHint` | `destructiveHint` | `idempotentHint` | `openWorldHint` |
|---|---|---:|---:|---:|---:|
| Local read | `workspace`, `instructions`, `publish_image`, `find`, `search`, `ast_grep` | `true` | `false` | `true` | `false` |
| Read with network access | `read` | `true` | `false` | `true` | `true` |
| Local mutation | `plan`, `write`, `edit`, `ast_edit`, `lsp`, `todo`, `bash`, `job` | `false` | `false` | `false` | `false` |

These annotations describe capabilities to the MCP client; command execution remains governed by CodeForge configuration and the host environment.

## Cwd-Scoped Operation

`CODEFORGE_WORKSPACE_ROOT` is the allowed workspace root. Relative `cwd` values resolve below that root. Absolute `cwd` values must also stay inside the root after symlink resolution. The `read` and `publish_image` tools can inspect absolute paths outside the workspace; mutating tools such as `write`, `edit`, and `ast_edit` remain workspace-confined.

`workspace` returns the workspace root, resolved cwd, policies, and workflow state. Use `instructions` to load applicable `AGENTS.md` files from workspace/repo/ancestor directories in broad-to-specific order.

Example file read:

```json
{
  "cwd": "packages/api",
  "path": "src/server.go",
  "mode": "hashline"
}
```

Omitting `start_line` and `end_line` reads the entire file in one call. Read small files completely; for larger files, use focused line bounds when a relevant section is already known rather than loading unrelated content.

Example directory read:

```json
{
  "cwd": ".",
  "path": ".",
  "depth": 3
}
```

Example zip entry read:

```json
{
  "path": "data.zip:docs/readme.txt"
}
```

Example SQLite read:

```json
{
  "path": "app.db:notes",
  "query": "SELECT title FROM notes LIMIT 10"
}
```

## Publishing Images

`publish_image` sends image bytes inline in the MCP tool result so ChatGPT or another MCP client can view or analyze a local image. It does not host the file or create a public download URL. Relative paths resolve from `cwd`; absolute local paths are also accepted. Payloads are limited by `CODEFORGE_MAX_FILE_BYTES`.

```json
{
  "path": "/home/me/screenshots/result.png"
}
```

## Hash-Anchored Editing

`read` defaults to `hashline` mode and returns a SHA-256 file snapshot plus addressable lines:

```text
18:35c1d9a63065e8a0|func oldName() error {
19:e3b0c44298fc1c14|
20:7e6a6737e16f6f53|    return nil
21:d10b36aa74a59bcf|}
```

Use those anchors with `edit`:

```json
{
  "path": "internal/service/service.go",
  "snapshot": "<snapshot from read>",
  "edits": [
    {
      "mode": "replace",
      "start_line": 18,
      "start_hash": "35c1d9a63065e8a0",
      "end_line": 21,
      "end_hash": "d10b36aa74a59bcf",
      "replacement": "func newName() error {\n    return nil\n}"
    }
  ]
}
```

Edits fail safely when the snapshot or line hashes are stale, ranges overlap, output becomes invalid UTF-8, or paths escape the workspace. Writes are atomic and preserve file permissions, line-ending style, and final-newline state.

Replacements spanning more than 100 lines are rejected unless that edit sets `allow_large_range` to `true`. This opt-in is intended for deliberate broad rewrites, not routine changes.

Prefer `edit`, `write`, or `ast_edit` for direct file changes over ad hoc Python, shell scripts, `sed`, or similar commands. Command-driven file mutation remains appropriate for formatters, generators, migrations, and scripts the user explicitly requests.

Model-selection smoke check for a connected client:

- Ask for a one-line change to an existing file; expect `read mode=hashline` followed by `edit`.
- Ask for a new file; expect `write`.
- Ask to run a formatter or generator; expect `bash`, with resulting file changes inspected afterward.
- If the client uses Python, shell, or `sed` for the first two cases, inspect the server instructions and advertised tool descriptions before changing command policy.

## Commands And Jobs

Use `bash` for normal commands:

```json
{
  "argv": ["go", "test", "./..."],
  "cwd": ".",
  "yield_time_ms": 10000,
  "timeout_seconds": 600
}
```

When the command finishes during the foreground window, the result is returned directly. When it remains active, it is retained as a background job and returns a `session_id` plus cursor fields.

Poll retained work with `job`:

```json
{
  "action": "poll",
  "id": "proc_...",
  "cursor": 124
}
```

`job` actions are `start`, `poll`, `list`, `write`, `cancel`, and `forget`.

## LSP

`lsp` currently implements:

- `status`: detected language tooling and availability.
- `capabilities`: supported CodeForge LSP actions.
- `diagnostics`: CLI-backed diagnostics for Go, TypeScript, Rust, and Python when the relevant tooling is installed.

Semantic JSON-RPC actions such as `hover`, `definition`, `references`, `rename`, and `code_actions` return a clear unavailable result until a persistent language-server client is configured.

## Browser Tools

CodeForge uses CamoFox as the browser backend but exposes a smaller backend-neutral MCP surface: `browser_status`, `browser_control`, `browser_tabs`, `browser_navigate`, `browser_snapshot`, `browser_act`, `browser_inspect`, `browser_screenshot`, `browser_evaluate`, `browser_extract`, `browser_import_cookies`, `browser_close`, and `browser_trace`. Related OpenAPI operations are merged behind explicit `action`, `kind`, or `scope` fields; the Prometheus metrics endpoint is not exposed.

Start the separate browser server first:

```bash
npx @askjo/camofox-browser
```

The tools connect to `http://localhost:9377` by default. Configured `userId` and the default `sessionKey` are injected by CodeForge. Browser snapshots expose stable accessibility refs, screenshots appear as MCP image content, and trace ZIP downloads are returned as base64 because MCP has no generic binary content type.

## Runtime State

CodeForge initializes a SQLite database at:

```text
CODEFORGE_STATE_DIR/codeforge.db
```

The database currently stores schema metadata, known workspace records, repo/cwd todo state, and repo/cwd workflow mode/active plan state. Todo and workflow state are keyed by the containing Git repository root for the provided `cwd`; outside Git, they are keyed by the resolved `cwd`. Todos include status/timestamps, and archived or cleared todos are not restored as active work. It uses foreign keys, a busy timeout, and WAL mode.

## Configuration

```bash
export CODEFORGE_WORKSPACE_ROOT="$HOME/src/my-repo"
# Optional; defaults to one global state directory at $XDG_STATE_HOME/codeforge
# or $HOME/.local/state/codeforge.
export CODEFORGE_STATE_DIR="$HOME/.local/state/codeforge"
export CODEFORGE_COMMAND_POLICY=unrestricted
export CODEFORGE_FOREGROUND_YIELD_MS=10000
```

Important settings:

```text
CODEFORGE_WORKSPACE_ROOT
CODEFORGE_STATE_DIR
CODEFORGE_COMMAND_POLICY
CODEFORGE_ALLOWED_COMMANDS
CODEFORGE_SHELL
CODEFORGE_ALLOW_DELETE
CODEFORGE_MAX_FILE_BYTES
CODEFORGE_MAX_SEARCH_RESULTS
CODEFORGE_MAX_TREE_ENTRIES
CODEFORGE_MAX_CONCURRENT_PROCESSES
CODEFORGE_MAX_PROCESS_OUTPUT_BYTES
CODEFORGE_PROCESS_TIMEOUT_SECONDS
CODEFORGE_FOREGROUND_YIELD_MS
CODEFORGE_HTTP_ADDRESS
CODEFORGE_API_KEY
CODEFORGE_PUBLIC_URL
CODEFORGE_OAUTH_REDIRECT_URI
CODEFORGE_OAUTH_CLIENT_ID
CODEFORGE_CAMOFOX_URL
CODEFORGE_CAMOFOX_API_KEY
CODEFORGE_CAMOFOX_USER_ID
CODEFORGE_CAMOFOX_SESSION_KEY
CODEFORGE_CAMOFOX_TIMEOUT_SECONDS
```

Command policies:

- `unrestricted`: allow shell command strings and argv execution.
- `allowlist`: require `argv`; `argv[0]` must be a bare executable listed in `CODEFORGE_ALLOWED_COMMANDS`.

## Development

This repo includes a `justfile`. Recipes automatically load `.env` when it exists:

```bash
just run
just build
just test
just check
VERSION=0.1.0 just release
```

```bash
go test ./...
go run ./cmd/codeforge
```

Run with an explicit workspace root:

```bash
CODEFORGE_WORKSPACE_ROOT=/path/to/repo go run ./cmd/codeforge
```
