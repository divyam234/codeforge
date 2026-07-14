# Repository Notes

## Sources Of Truth

- The live executable is `./cmd/codeforge`; `.goreleaser.yaml` and `justfile` use it. Do not use the `Makefile` `build`/`run` targets: they still point at the removed `./cmd/codeforge-mcp` entrypoint.
- Treat `internal/config/config.go` as the environment-variable contract. `.env.example` still contains obsolete project-selection and `command_run` wording; CodeForge is cwd-scoped and has no active-project setting.
- `just` automatically loads the ignored root `.env`; direct `go` commands do not.

## Verification

- Focused package: `go test ./internal/tools`; focused test: `go test ./internal/tools -run '^TestName$'`.
- Final Go verification: `gofmt -w <changed-go-files>`, then `go test ./...`, `go vet ./...`, and `go build ./cmd/codeforge`.
- Avoid `just check` when unrelated tracked Go changes are present: it runs `gofmt -w` over every tracked `.go` file. It also omits `go vet` and a build.
- Tests are self-contained with temp directories and `httptest`; they do not require a running MCP server, OAuth provider, or SQLite service.

## Runtime Boundaries

- `cmd/codeforge/main.go` wires config, SQLite state, process management, MCP tools, and optional embedded OAuth into the streamable HTTP server.
- `internal/tools` owns the public tool schemas and orchestration; `internal/mcp` is the SDK/HTTP adapter; `internal/workspace` enforces path and file-operation rules; `internal/process` owns foreground/background commands; `internal/oauth` owns ChatGPT OAuth; `internal/storage` persists runtime state.
- Tool schemas are inferred from Go input/output structs. Register ordinary structured tools with `mcp.AddTool`; use `mcp.AddContentTool` only when a result must also carry MCP content such as an inline image.
- Preserve the intentional path asymmetry: read-only inspection and `publish_image` may accept absolute paths outside `CODEFORGE_WORKSPACE_ROOT`, while mutations must remain workspace-confined.
- Mutating tools must continue to respect the persisted plan/build gate. Tool failures should remain model-visible tool errors with actionable recovery guidance, not protocol errors.
- Logs belong on stderr. Successful typed tool calls must continue to expose `structuredContent`.

## Release

- Tags matching `v*.*.*` trigger GoReleaser. Releases build only Linux `amd64` and `arm64`, with the version injected into `main.version`.
