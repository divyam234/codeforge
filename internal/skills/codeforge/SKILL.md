---
name: codeforge
description: Use CodeForge for workspace-scoped software engineering: inspect repositories, follow AGENTS.md instructions, make safe edits, run commands and tests, manage plans/todos, and validate changes end to end.
---

# CodeForge

Use CodeForge as the execution harness while the model performs the reasoning.

## Workflow

1. Call `workspace` when repository/cwd state matters; it already reports Git repo/branch/HEAD/dirty paths and command/environment policy. Load applicable `AGENTS.md` files with `instructions`.
2. Inspect before editing. Use `find` for unknown paths, `search` for text, and `read` for known paths. Use `doctor`, `ast_grep`, `lsp_inspect`, `plan`, `todo`, and the grouped `browser_read`, `browser_action`, and `browser_admin` tools directly; browser operations are selected with an `action` enum.
3. Preserve existing user changes. Use the Git state already returned by `workspace`; run `git status` only when you need more detail, and avoid unrelated cleanup.
4. Use `edit` for anchored changes to existing text files and `write` for new files or intentional whole-file replacement. Use `ast_edit` for structural rewrites.
5. Use `bash` for Git, formatters, generators, migrations, tests, builds, and diagnostics. Poll or wait on retained commands with `job_status`; use `job_control` for long-lived process lifecycle mutations. Stable names, readiness checks, process-tree signals, explicit restart, and `no|on-failure|always` restart policies are supported.
6. Use `plan op=draft` for a read-only draft, `plan op=status` for inspection, and `plan` for persisted approval gates. Use `todo op=view` for task inspection and `todo` for substantial multi-step execution state.
7. Validate after the final edit with the narrowest relevant test first, then broader tests/builds when warranted. Inspect the final diff before reporting completion.

Keep changes local and simple, respect workspace mutation boundaries, and never claim validation passed without fresh command evidence.
