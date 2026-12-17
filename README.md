# CodeForge

CodeForge is a compact, model-neutral coding harness written in Go. Gemini or another MCP client performs the reasoning; CodeForge advertises 16 first-class MCP tools covering workspace/file/search/command operations and development workflows.

It uses `github.com/panyam/mcpkit` for its Streamable HTTP MCP server on port 8080, including MCP 2.0 and legacy initialization. The official Go SDK remains in use for OAuth helpers and interoperability tests. Logs go to stderr.

## Recommended Workflow

```text
workspace + instructions
       ↓
read / find / search
       ↓
doctor / ast_grep / ast_edit / plan / todo / lsp_inspect
        ↓
edit / write / bash
       ↓
job_status poll/list/wait ↔ job_control lifecycle actions
       ↓
validation → final response
```

CodeForge is cwd-scoped. Pass `cwd` explicitly when working in a subdirectory. There is no project selection workflow. `plan` owns persisted plan/build transitions (`op=draft` for a read-only draft and `op=status` for inspection), and `todo` covers task inspection (`op=view`) and mutation. Todo and workflow state are scoped from `cwd` to the containing Git repository root when available, otherwise to the resolved `cwd`.

## Tool Surface

CodeForge advertises 16 first-class MCP tools. The core surface is 10 tools:

| Tool | Purpose |
|---|---|
| `workspace` | Inspect workspace root, resolved cwd, command/environment policy, Git repo/branch/HEAD/dirty files, state DB, and workflow state. |
| `instructions` | Load applicable AGENTS.md files in broad-to-specific scope order. |
| `read` | Read files, directories, zip entries, SQLite tables/queries, notebooks, URLs, and `workspace://` paths. PDFs are supported when `pdftotext` is installed. |
| `write` | Atomically create/replace file, zip, or SQLite content. |
| `edit` | Apply hash-anchored line edits against a `read` snapshot; supports retry-safe `operation_id`. |
| `find` | Find paths using glob patterns such as `**/*.go`. |
| `search` | Search text files and zip entries with literal or regex matching and line hashes. |
| `bash` | Run a finite command in cwd; long commands are promoted to retained jobs. |
| `job_status` | Poll/list retained jobs or wait for readiness, exit, or an output regex without mutating process state. |
| `job_control` | Start and control retained jobs, including stable names, readiness checks, restart policy, stdin, process-tree signals, explicit restart, cancel, and forget. |

Development tools are first-class MCP tools: `doctor`, `ast_grep`, `ast_edit`, `plan`, `todo`, and `lsp_inspect`. The full surface is 16 tools.

All tools use the same inferred/transformed JSON schemas and persisted plan/build gate.

`plan op=start` enters read-only plan mode. In plan mode, inspection tools remain available while `write`, `edit`, `ast_edit apply=true`, `todo` mutations, `bash`, and mutating `job_control` actions are blocked until the plan is approved and build mode is entered.

`todo op=set` accepts `todos=[{content,status,priority,phase}]`; statuses are schema-constrained to `pending`, `in_progress`, `completed`, `cancelled`, or `abandoned`. Model-correctable state errors remain structured in the tool payload, while schema-invalid actions or enum values are rejected before handler execution.

`find` and `search` use `ripgrep` when `rg` is available on `PATH`, and otherwise use the built-in Go scanner. The ripgrep backend respects `.gitignore`, `.ignore`, and `.rgignore` by default, skips binary files, and supports hidden/ignored opt-ins plus exclusion globs. Results identify their backend and whether they were truncated. The native fallback preserves the same typed result shape but warns that it does not apply ignore files. Narrow a truncated query rather than paging through broad results.

Top-level tools are registered through CodeForge's generic `mcp.AddTool` adapter. Their schemas encode enums, bounds, minimum array sizes, and relevant `oneOf`/conditional requirements. Successful calls use one uniform `structuredContent` envelope: `{status, summary, warnings?, truncated?, result}`; the typed tool-specific payload is always under `result`.

## HTTP Endpoint

The HTTP server exposes:

| Endpoint | Purpose |
|---|---|
| `POST /mcp` | Streamable HTTP MCP endpoint. |
| `GET /healthz` | Liveness check. |
| `GET /readyz` | Readiness check including SQLite and MCP contract validation. |
| `GET /metrics` | Prometheus-style HTTP/tool/runtime counters and latency sums. |

`/healthz` and `/readyz` remain suitable for platform probes. `/metrics`, `/mcp`, and the root endpoint use the configured CodeForge authentication. For clients that support static credentials, set `CODEFORGE_API_KEY` to require `Authorization: Bearer <key>` or `X-API-Key: <key>`. If no authentication variables are configured, HTTP authentication is disabled.

### Gemini Connected Apps OAuth

CodeForge hosts a single-user OAuth server for a pre-registered Gemini Connected Apps client. It uses authorization code with PKCE S256, opaque one-hour access tokens, and a stable refresh token whose 30-day lifetime renews on use. Tokens are stored in `CODEFORGE_STATE_DIR/oauth-gemini.db`.

Configure:

```bash
export CODEFORGE_API_KEY='a-long-random-login-password'
export CODEFORGE_PUBLIC_URL='https://codeforge.example.com'
export CODEFORGE_GEMINI_CLIENT_ID='codeforge-gemini'
export CODEFORGE_GEMINI_CLIENT_SECRET='a-separate-long-random-client-secret'
export CODEFORGE_GEMINI_REDIRECT_URI='https://oauth-redirect.googleusercontent.com/r/your-exact-app-callback'
```

Use the exact callback provided by [Google Connected Apps](https://developers.google.com/connected-apps/mcp/oauth) for your app. In Gemini, add `${CODEFORGE_PUBLIC_URL}/mcp` under Connected Apps → Custom apps, and enter the client ID and secret under Advanced features. In Developer Mode, select Manual Client Registration. If configuring scopes manually, request `codeforge:tools` (optionally with `offline_access`). On first authorization, enter `CODEFORGE_API_KEY` on CodeForge's login page; Gemini only receives the OAuth tokens.

OAuth mode requires an externally reachable HTTPS URL. When enabled, direct API-key bearer access is disabled so it cannot bypass OAuth. The OAuth discovery endpoints and login/token endpoints remain public; MCP calls require an audience-bound `codeforge:tools` access token.

## Web control center

Open `/dashboard/` on the same CodeForge server (for example, `http://localhost:8080/dashboard/` or `${CODEFORGE_PUBLIC_URL}/dashboard/`). Sign in with the configured `CODEFORGE_API_KEY`. The dashboard is disabled without a password and requires HTTPS or loopback access. Its separate short-lived, HttpOnly, SameSite browser session does not issue or expose MCP OAuth tokens. MCP authentication is unchanged.

- Overview, activity sources, tool-call history and tool schemas
- Live retained jobs with Ghostty Web (WASM), cursor-based output, interactive PTY input and resize (or pipe mode), signals, restart, cancellation and forget
- Workspace inspection, persisted plans, plan approval/build transitions and todo management
- MCP event subscription verification and latest delivery health, runtime diagnostics and historical named-job ETA

The UI uses React, TypeScript, Vite and Bun. Build with `just frontend`, or run `cd web && bun install --frozen-lockfile && bun run check && bun run build`. The generated files under `internal/dashboard/dist` are embedded into the Go executable. `just build`, `just run` and the release workflow rebuild them. Bun/Node are not needed to run the released executable.

The journal distinguishes dashboard actions from uncorrelated MCP calls. It records tool name, workspace argument, operation, timing, status, argument names, payload sizes and retained job ID. It retains approximately 20,000 recent completed calls. Detailed payload capture is off by default; enable it under System to retain bounded argument and response previews (64 KiB each, 500 calls). Structured sensitive fields are redacted; free text may still contain secrets. Clear payloads disables capture and deletes the previews. Existing job buffers remain available while retained. Last activity does not indicate whether a client is connected.

For a running job, ETA uses an optional expected runtime or at least three successful recorded runs of the same named job in the same cwd. Plan/task percentage is based on completed tasks. A rough remaining-workload estimate uses the observed average wall-clock duration of at least three started-and-completed tasks in that workspace, multiplied by the remaining task count; a manual task baseline is available before historical data exists. Estimates are not promised finish times. New jobs can use a real Linux PTY, keyboard input and browser-driven resize with unrestricted command policy; ordinary commands retain pipe mode. Subscription health is not a confirmation that a model resumed. Dashboard actions pass through the existing MCP tool schemas and plan/build policy; job control uses the actual retained job cwd.

## MCP Events for retained jobs

Authenticated clients that support the standard MCP Events extension can subscribe to `job.finished`. Subscription filters require the exact `cwd` (relative to the workspace root or absolute within it); optional `name` and `session_id` narrow delivery further. Subscribe before starting work to avoid missing a fast job.

A promoted `bash` command or explicitly retained `job_control start` emits one terminal event after the final process generation exits. Successful, failed, cancelled and timed-out jobs are covered. Foreground commands do not emit events. Payloads carry the job ID, cwd, status, generation, exit code and finish time, not the command or logs. Use `job_status` to retrieve the actual output.

Clients without event support can poll or wait with `job_status`.

Subscriptions and callback verification state persist in the CodeForge SQLite state database. Webhooks use Standard Webhooks signing, HTTPS, endpoint challenge verification, private-network blocking and bounded retries. Unauthenticated subscriptions are rejected. Job events are live, cursorless notifications; job processes and undelivered events do not survive a server restart.

## MCP Skills

CodeForge supports the `io.modelcontextprotocol/skills` MCP extension. The extension is advertised only when at least one skill is registered. CodeForge bundles a `codeforge` skill at `skill://codeforge/codeforge/SKILL.md` so compatible clients can discover the recommended harness workflow without putting the full skill body into the server instructions.

Set `CODEFORGE_SKILLS_DIR` to load additional skills at startup. Each immediate child directory containing a `SKILL.md` becomes a skill; its YAML frontmatter `name` must match the directory name, all regular files below that directory are included in the manifest, and symlinks are rejected. The extension implements the required `skills/list` and `skills/get` methods. Each skill entry includes its frontmatter plus a complete per-file `{uri,digest}` manifest using `sha256:<hex>` digests. Skill files are ordinary MCP resources and are fetched with `resources/read`; CodeForge publishes their MIME type, byte size, and cache hints. The optional `resources/directory/read` extension is not advertised.

Tool, resource, custom-method, and skill registration is completed before serving. Creating the HTTP handler freezes the registration surface so capability negotiation cannot race with late registrations.

## Tool Annotations

CodeForge supports two annotation profiles through `CODEFORGE_ANNOTATION_PROFILE`:

| Profile | Behavior |
|---|---|
| `sandbox-open` (default) | Forces `openWorldHint=true` for every tool, matching the intended isolated sandbox deployment. |
| `accurate` | Preserves each tool's semantic open-world value: local read-only/mutation tools are closed-world, while network-capable tools such as URL `read` remain open-world. |

Read-only tools advertise `readOnlyHint=true` and `idempotentHint=true`; mutation tools advertise both as false. Process inspection and mutation remain split between `job_status` and `job_control`.

## Cwd-Scoped Operation

`CODEFORGE_WORKSPACE_ROOT` is the allowed workspace root. Relative `cwd` values resolve below that root. Absolute `cwd` values must also stay inside the root after symlink resolution. The `read` tool can inspect absolute paths outside the workspace; mutations through `write`, `edit`, `ast_edit`, `todo`, `plan`, and other mutating tools remain workspace-confined. Set `CODEFORGE_ALLOW_FULL_ACCESS=true` to allow absolute paths for reads and mutations anywhere on the filesystem, including dotfiles and directories outside the workspace. Full access is opt-in and disables workspace confinement.

`workspace` returns the workspace root, resolved cwd, command/environment policies, workflow state, and Git metadata when `cwd` is inside a repository: repository root, branch, HEAD, dirty state, and changed paths. Use `doctor` when you need deeper harness/runtime diagnostics, and `instructions` to load applicable `AGENTS.md` files from workspace/repo/ancestor directories in broad-to-specific order.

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

Prefer `edit`, `write`, or `ast_edit` for direct file changes over ad hoc Python, shell scripts, `sed`, or similar commands. Preview repeated structural rewrites with `ast_edit apply=false`. Command-driven file mutation remains appropriate for formatters, generators, migrations, and scripts the user explicitly requests.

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

Poll retained work with `job_status`, or use `action=wait` when waiting for a state transition rather than repeatedly polling:

```json
{
  "action": "wait",
  "id": "web",
  "for": "ready",
  "timeout_seconds": 30
}
```

`job_status` accepts `poll`, `list`, and `wait`; `wait` supports `for=ready`, `exit`, or `pattern` and accepts either a session ID or stable process name. `job_control` accepts `start`, `write`, `signal`, `restart`, `cancel`, and `forget`. `start` can assign a stable `name`, wait for a log regex and/or TCP port readiness condition, and set `restart` to `no`, `on-failure`, or `always`. Signals target the process tree on POSIX systems.

## LSP

`lsp_inspect` currently implements only read-only operations:

- `status`: detected language tooling and availability.
- `capabilities`: supported CodeForge LSP inspection actions.
- `diagnostics`: CLI-backed diagnostics for Go, TypeScript, Rust, and Python when the relevant tooling is installed.

Semantic mutations such as rename are intentionally not exposed until CodeForge has a persistent language-server client with a precise mutation contract.

## Runtime State

CodeForge initializes a SQLite database at:

```text
CODEFORGE_STATE_DIR/codeforge.db
```

The database stores schema metadata, known workspace records, repo/cwd todo state, repo/cwd workflow mode/active plan state, and successful mutation replay records keyed by `(workspace, tool, operation_id)`. Retry records retain the original input hash and structured output for 24-hour replay semantics. Todo and workflow state are keyed by the containing Git repository root for the provided `cwd`; outside Git, they are keyed by the resolved `cwd`. It uses foreign keys, a busy timeout, and WAL mode.

## Configuration

```bash
export CODEFORGE_WORKSPACE_ROOT="$HOME/src/my-repo"
# Optional; defaults to one global state directory at $XDG_STATE_HOME/codeforge
# or $HOME/.local/state/codeforge.
export CODEFORGE_STATE_DIR="$HOME/.local/state/codeforge"
export CODEFORGE_COMMAND_POLICY=unrestricted
export CODEFORGE_ENV_POLICY=inherit
export CODEFORGE_ANNOTATION_PROFILE=sandbox-open
# Optional additional skills, one skill directory per immediate child.
export CODEFORGE_SKILLS_DIR="$HOME/.config/codeforge/skills"
export CODEFORGE_FOREGROUND_YIELD_MS=10000
```

Important settings:

```text
CODEFORGE_WORKSPACE_ROOT
CODEFORGE_STATE_DIR
CODEFORGE_COMMAND_POLICY
CODEFORGE_ALLOWED_COMMANDS
CODEFORGE_ENV_POLICY
CODEFORGE_ENV_ALLOWLIST
CODEFORGE_ANNOTATION_PROFILE
CODEFORGE_SHELL
CODEFORGE_ALLOW_DELETE
CODEFORGE_ALLOW_FULL_ACCESS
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
CODEFORGE_SKILLS_DIR
```

Command policies:

- `unrestricted`: allow shell command strings and argv execution.
- `allowlist`: require `argv`; `argv[0]` must be a bare executable listed in `CODEFORGE_ALLOWED_COMMANDS`.

Process environment policies:

- `inherit` (default): child commands inherit the CodeForge process environment, then per-command `environment` values override it.
- `clean`: child commands receive only per-command `environment` values.
- `allowlist`: inherit only host variables named by `CODEFORGE_ENV_ALLOWLIST`, then apply per-command overrides.

Annotation profiles:

- `sandbox-open` (default): advertise every tool with `openWorldHint=true`.
- `accurate`: advertise each tool's actual local/open-world semantics.

Explicitly configured boolean and positive-integer settings are validated strictly; malformed values fail startup instead of silently falling back to defaults.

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
