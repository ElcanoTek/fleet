# Workspace File Tools & Built-in Tool Hardening

This note records the shipped scope, security invariants, and deliberately deferred items for Fleet's read-only workspace exploration tools (`find_files`, `search_files`), `view_file` line-range reads, and the accompanying built-in tool fixes landed in PR #2524.

## What Shipped

### 1. Parallel Read-Only Workspace Exploration (`find_files`, `search_files`)
- **`find_files`** (`sandbox.FileOpList`): Lists immediate directory entries or recursively matches files by glob pattern (`*.csv`, `**/*.yaml`, `.config/*.json`). Runs in parallel (`fantasy.NewParallelAgentTool`) inside the per-turn sandbox. Skips `.git`, `node_modules`, `__pycache__`, `.venv`, `.cache`, and dotfiles by default (unless `include_hidden=true` or the glob explicitly names a leading-dot entry). Surfaces Fleet's registered read-only supporting-doc directories (`protocols`, `skills`, `personas`, `system_prompts`, `shared`) when listing the workspace root, and traverses inside them when named directly (`path="skills"`).
- **`search_files`** (`sandbox.FileOpSearch`): Searches a workspace directory, single file, or supporting-doc directory by regular expression or literal substring (`literal=true`), with optional filename `include` globs, `case_insensitive`, `context_lines` (0–5), and `max_matches` (default 50, cap 200). Skips binary files (NUL byte check), files larger than 2 MiB, and noisy directories. Caps traversal at 5,000 scanned files and clips lines at 400 characters. When a scan stops early (file cap or encoded-byte budget), both match and zero-match responses report the incomplete scan.
- **Web UI**: Added localized thinking-indicator labels (`Finding files`, `Searching files`) across all 17 locale catalogs and `🔎` icons in `web/src/app/chat/ui/history.ts`.

### 2. `view_file` Line-Range Reads & Supporting-Doc Missing-File Fix
- Optional 1-indexed `start_line` and `end_line` parameters on `view_file` (mutually exclusive with byte `offset`). Streams through `fileops.py` so the full-file SHA-256 and total line count are returned alongside `L<n>: ...` numbered lines, enabling seamless `search_files` → `view_file` → `edit_file(expected_hash=...)` workflows. When a single line exceeds the byte `limit`, the response flags partial-line truncation rather than advancing `start_line` past the unread suffix.
- Missing files beneath registered supporting-document mounts (e.g., `skills/<name>/reference/missing.md`) now return `error reading file: file not found` instead of falling through to host `ValidatePathForRead` and emitting a misleading `path security violation`.

### 3. Production Built-in Tool Trap Fixes
- **`show_ui(from_result=...)` across `_fleet_envelope` truncation**: `boundModelVisibleToolResponseExact` records a bounded per-turn ring (at most 8 entries, each ≤512 KiB) of post-governance (post-redaction/PII/guardrail), pre-truncation tool outputs on `streamSink`. Same-turn `show_ui(from_result=...)` resolves cards from those full outputs even when the model-visible result was truncated into a `tool-output/v1` envelope. Cross-turn truncated envelopes return an explicit truncation explanation, and missing-key lookups list up to 12 sorted available keys.
- **`run_python` output deduplication**: Omits the redundant legacy `output` JSON field when identical to `stdout`, cutting stdout-heavy tool-result tokens nearly in half while preserving `output` whenever it differs from `stdout`.
- **`manage_tasks(action="show")` empty selector**: Omitting `task_ids` and `match` on read-only `action="show"` lists all caller-owned active (non-terminal) tasks (capped at `MaxManagedTasks = 25`, automatically returning `ManageTasksOverview` above 25). `action="update"` and `action="stop"` retain their strict selector guards.
- **`tool_call` wrapping `tool_search` / `tool_describe`**: `deferredToolRegistry.resolve` dispatches `tool_search` and `tool_describe` directly when wrapped in `tool_call` instead of returning a circular `no tool named` error.

## Security & Resource Invariants
- All `FileOpList`, `FileOpSearch`, and `FileOpRead` operations execute inside the per-turn sandbox via `fileops.py` with `O_NOFOLLOW` + `dir_fd` traversal anchored to the verified bind-mount root and bound root identity (`expected_dev`/`expected_ino`).
- `FileOpKind.IsReadOnly()` gates read-only supporting-document mounts consistently across host, Podman (`container.go`), and Kubernetes (`k8s_backend.go`) backends.
- Both Go (`fileOpListSearchMaxOutput = 1 MiB`) and Python (`_MAX_ENCODED_RESPONSE_BYTES = 768 KiB`) enforce encoded-response size bounds so large CJK/context searches return a cleanly truncated result rather than failing with `ErrFileOpOutputTooLarge`.
- Pre-truncation `show_ui` source capture runs strictly after `governFinalToolResponse`, excludes errors and encoded binary, and stays in memory for same-turn resolution only (never sent to the model or persisted unbounded).

## Deliberately Deferred Scope
- **`multi_edit` / patch tool**: Fleet's `edit_file` already guards against ambiguous/stale edits and returns unified diffs; adding a separate batch-edit tool was deferred to keep the interactive tool roster compact.
- **Cross-turn persistence of truncated `show_ui` source outputs**: Only same-turn truncated tool results are retained in the in-memory ring; earlier turns rely on the model re-running or building inline, avoiding unbounded database growth.
- **External `rg`/`fd` binaries in `FileOp`**: Pure-Python `dir_fd` + `O_NOFOLLOW` traversal avoids adding new binary/flag-injection surfaces inside `fileops.py` while covering typical workspace sizes (<5,000 files).
