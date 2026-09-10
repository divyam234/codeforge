# CodeForge

CodeForge is a compact, model-neutral coding harness written in Go. ChatGPT or another MCP client performs the reasoning; CodeForge keeps a small top-level MCP surface for common workspace/file/search/command operations and exposes secondary functionality through discoverable `cf://` virtual capabilities.

It uses the official `github.com/modelcontextprotocol/go-sdk` (currently `v1.8.0-pre.2`) and runs as a streamable HTTP MCP server on port 8080. Logs go to stderr.

## Recommended Workflow

```text
workspace + instructions
       ↓
read / find / search
       ↓
read cf:// when secondary capabilities are needed
       ↓
read cf://<name> for docs/schema → invoke through read or write
       ↓
edit / write / bash
       ↓
job_status poll/list/wait ↔ job_control lifecycle actions
       ↓
validation → final response
```

CodeForge is cwd-scoped. Pass `cwd` explicitly when working in a subdirectory. There is no project selection workflow. `cf://plan_control` owns persisted plan/build transitions, `cf://plan_status` inspects them, and `cf://todo_view`/`cf://todo_update` split read-only task inspection from task mutation. Todo and workflow state are scoped from `cwd` to the containing Git repository root when available, otherwise to the resolved `cwd`.

## Tool Surface

CodeForge intentionally keeps the always-advertised MCP tool list small. The default top-level surface is 11 tools:

| Tool | Purpose |
|---|---|
| `workspace` | Inspect workspace root, resolved cwd, command/environment policy, Git repo/branch/HEAD/dirty files, state DB, and workflow state. |
| `instructions` | Load applicable AGENTS.md files in broad-to-specific scope order. |
| `read` | Read files, directories, zip entries, SQLite tables/queries, notebooks, URLs, `workspace://` paths, and discover/invoke read-only `cf://` capabilities. PDFs are supported when `pdftotext` is installed. |
| `publish_image` | Return a local PNG, JPEG, WebP, or non-animated GIF as inline MCP image content. |
| `write` | Atomically create/replace file, zip, or SQLite content, or invoke a mutating `cf://` capability with a JSON argument object. |
| `edit` | Apply hash-anchored line edits against a `read` snapshot; supports retry-safe `operation_id`. |
| `find` | Find paths using glob patterns such as `**/*.go`. |
| `search` | Search text files and zip entries with literal or regex matching and line hashes. |
| `bash` | Run a finite command in cwd; long commands are promoted to retained jobs. |
| `job_status` | Poll/list retained jobs or wait for readiness, exit, or an output regex without mutating process state. |
| `job_control` | Start and control retained jobs, including stable names, readiness checks, restart policy, stdin, process-tree signals, explicit restart, cancel, and forget. |

Secondary capabilities do not consume top-level MCP tool slots. Read `cf://` to list them and `cf://<name>` to inspect a capability's description and input schema. Read-only capabilities execute through `read` with `arguments`; mutating capabilities execute through `write` by placing a JSON object in `content`. The built-in virtual set includes `doctor`, `ast_grep`, `ast_preview`, `ast_rewrite`, `plan_draft`, `plan_status`, `plan_control`, `todo_view`, `todo_update`, and `lsp_inspect`. When CamoFox is configured, its browser operations are mounted the same way.

Virtual calls are validated against the same inferred/transformed JSON schemas used by ordinary MCP tools. Mutating virtual capabilities also respect the persisted plan/build gate, so moving a capability behind `cf://` does not weaken validation or workflow enforcement.

`cf://plan_control` action `start` enters read-only plan mode. In plan mode, inspection tools remain available while `write`, `edit`, `cf://ast_rewrite`, `cf://todo_update`, `bash`, and mutating `job_control` actions are blocked until the plan is approved and build mode is entered.

`cf://todo_update` action `set` accepts `todos=[{content,status,priority,phase}]`; statuses are schema-constrained to `pending`, `in_progress`, `completed`, `cancelled`, or `abandoned`. Model-correctable state errors remain structured in the capability payload, while schema-invalid actions or enum values are rejected before handler execution.

`find` and `search` use `ripgrep` when `rg` is available on `PATH`, and otherwise use the built-in Go scanner. The ripgrep backend respects `.gitignore`, `.ignore`, and `.rgignore` by default, skips binary files, and supports hidden/ignored opt-ins plus exclusion globs. Results identify their backend and whether they were truncated. The native fallback preserves the same typed result shape but warns that it does not apply ignore files. Narrow a truncated query rather than paging through broad results.

Top-level tools are registered through the Go SDK's generic `mcp.AddTool`. Their schemas encode enums, bounds, minimum array sizes, and relevant `oneOf`/conditional requirements. Successful calls use one uniform `structuredContent` envelope: `{status, summary, warnings?, truncated?, result}`; the typed tool-specific payload is always under `result`.

## HTTP Endpoint

The HTTP server exposes:

| Endpoint | Purpose |
|---|---|
| `POST /mcp` | Streamable HTTP MCP endpoint. |
| `GET /healthz` | Liveness check. |
| `GET /readyz` | Readiness check including SQLite and MCP contract validation. |
| `GET /metrics` | Prometheus-style HTTP/tool/runtime counters and latency sums. |

`/healthz` and `/readyz` remain suitable for platform probes. `/metrics`, `/mcp`, and the root endpoint use the configured CodeForge authentication. For clients that support static credentials, set `CODEFORGE_API_KEY` to require `Authorization: Bearer <key>` or `X-API-Key: <key>`. If no authentication variables are configured, HTTP authentication is disabled.

### ChatGPT OAuth

ChatGPT does not send custom API keys. CodeForge can host a minimal single-user OAuth authorization server using authorization code, mandatory PKCE S256, opaque one-hour access tokens, rotating 30-day refresh tokens, RFC 9728 protected-resource metadata, and persistent token storage at `CODEFORGE_STATE_DIR/oauth.db`.

Configure:

```bash
export CODEFORGE_API_KEY='a-long-random-login-password'
export CODEFORGE_PUBLIC_URL='https://codeforge.example.com'
```

In ChatGPT Developer mode, create an OAuth MCP app using `${CODEFORGE_PUBLIC_URL}/mcp`. CodeForge supports Client ID Metadata Documents (CIMD), so it discovers and validates ChatGPT's client ID and callback URI automatically. On first authorization, CodeForge displays a browser login page where you enter `CODEFORGE_API_KEY`. The API key is not sent to ChatGPT.

OAuth mode requires an externally reachable HTTPS URL. When enabled, direct API-key bearer access is disabled so it cannot bypass OAuth. The OAuth discovery endpoints and login/token endpoints remain public; MCP calls require an audience-bound `codeforge:tools` access token.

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

Read-only top-level tools advertise `readOnlyHint=true` and `idempotentHint=true`; mutation tools advertise both as false. Process inspection and mutation remain split between `job_status` and `job_control`. Virtual capabilities carry their own read-only/mutating classification in the `cf://` catalog and are routed through `read` or `write` accordingly.

## Cwd-Scoped Operation

`CODEFORGE_WORKSPACE_ROOT` is the allowed workspace root. Relative `cwd` values resolve below that root. Absolute `cwd` values must also stay inside the root after symlink resolution. The `read` and `publish_image` tools can inspect absolute paths outside the workspace; mutations through `write`, `edit`, and mutating `cf://` capabilities remain workspace-confined.

`workspace` returns the workspace root, resolved cwd, command/environment policies, workflow state, and Git metadata when `cwd` is inside a repository: repository root, branch, HEAD, dirty state, and changed paths. Use `cf://doctor` when you need deeper harness/runtime diagnostics, and `instructions` to load applicable `AGENTS.md` files from workspace/repo/ancestor directories in broad-to-specific order.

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

Prefer `edit`, `write`, or `ast_rewrite` for direct file changes over ad hoc Python, shell scripts, `sed`, or similar commands. Use `ast_preview` before a repeated structural rewrite. Command-driven file mutation remains appropriate for formatters, generators, migrations, and scripts the user explicitly requests.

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

`cf://lsp_inspect` currently implements only read-only operations:

- `status`: detected language tooling and availability.
- `capabilities`: supported CodeForge LSP inspection actions.
- `diagnostics`: CLI-backed diagnostics for Go, TypeScript, Rust, and Python when the relevant tooling is installed.

Semantic mutations such as rename are intentionally not exposed until CodeForge has a persistent language-server client with a precise mutation contract.

## Browser Capabilities

CodeForge targets the `jo-inc/camofox-browser` HTTP API and mounts browser operations as `cf://browser_*` virtual capabilities instead of additional top-level MCP tools. Read `cf://` to discover the catalog and annotations (`read_only`, `destructive`, `open_world`), then read `cf://<name>` for the exact input schema. The adapter uses canonical per-tab routes where available; deprecated upstream `/tabs/open`, `/navigate`, and `/snapshot` aliases are covered by their canonical equivalents, while `/act` is used only for behavior with no canonical route such as hover, scroll-into-view, richer waits, and double-click.

Start the browser server separately, for example:

```bash
podman run --rm -p 127.0.0.1:9377:9377 \
  -e CAMOFOX_ACCESS_KEY=access-key \
  -e CAMOFOX_API_KEY=api-key \
  -e CAMOFOX_ADMIN_KEY=admin-key \
  ghcr.io/jo-inc/camofox-browser:latest
```

The adapter covers lifecycle/status and runtime OpenAPI discovery; tab creation/listing/navigation/snapshots/screenshots/interactions/uploads; paginated links, image data, captured downloads and destructive download consumption, tab stats; JavaScript evaluation and structured extraction; cookie import; tab/group/session closure; trace list/download/delete; Prometheus metrics; pressure cleanup preview/apply; persistence storage reset; optional VNC storage export/status; and the YouTube transcript plugin. Screenshots are returned as base64 in structured virtual output, and trace ZIPs are base64 because the virtual capability transport is JSON.

`CODEFORGE_CAMOFOX_ACCESS_KEY` matches jo-inc `CAMOFOX_ACCESS_KEY` and gates ordinary routes. `CODEFORGE_CAMOFOX_API_KEY` matches `CAMOFOX_API_KEY` for sensitive session APIs such as cookie import. `CODEFORGE_CAMOFOX_ADMIN_KEY` matches `CAMOFOX_ADMIN_KEY` and is sent as `x-admin-key` for browser shutdown. The configured `userId` and default `sessionKey` are injected by CodeForge. `/metrics` requires `PROMETHEUS_ENABLED=1`; VNC routes are optional and disabled in the stock image configuration.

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
export CODEFORGE_CAMOFOX_URL=http://localhost:9377
export CODEFORGE_CAMOFOX_ACCESS_KEY=access-key
export CODEFORGE_CAMOFOX_API_KEY=api-key
export CODEFORGE_CAMOFOX_ADMIN_KEY=admin-key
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
CODEFORGE_CAMOFOX_URL
CODEFORGE_CAMOFOX_ACCESS_KEY
CODEFORGE_CAMOFOX_API_KEY
CODEFORGE_CAMOFOX_ADMIN_KEY
CODEFORGE_CAMOFOX_USER_ID
CODEFORGE_CAMOFOX_SESSION_KEY
CODEFORGE_CAMOFOX_TIMEOUT_SECONDS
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
