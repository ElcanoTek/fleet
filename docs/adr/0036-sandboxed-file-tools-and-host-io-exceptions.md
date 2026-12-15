# ADR-0036: Sandboxed file tools, and the host-side I/O exception classes

Status: accepted (enforces and narrows ADR-0002's blanket wording); the host
network / brokered fetch class is narrowed for scheduled runs by
[ADR-0094](0094-unattended-runs-host-fetch-follows-the-sandbox.md), and for
every run by [ADR-0126](0126-host-network-tools-follow-the-runs-network-posture.md)
(`web_fetch`, `download_url` and `playwright_browser` follow the run's
network posture)

## Context

ADR-0002 states the load-bearing invariant that **model-authored local
execution runs inside the rootless-Podman sandbox — there is no unsandboxed
executor fast path**. Its original blanket "every tool call" wording was
inaccurate for intentionally host-brokered MCP and native operations; ADR-0003
already requires MCP credentials to stay host-side. On
`dev` before this change the model-callable `view_file`, `write_file`, and
`edit_file` tools violated it: they called `os.ReadFile` / `os.WriteFile` /
`os.Open` directly in the Fleet host process (`internal/tools/fs.go`). Host
path validation (`resolveWorkspacePath` / `ValidatePath`, #575) is real
defense-in-depth, but check-then-open validation on the host is a different
security model from executing inside the sandbox: a configured Kata/libkrun
runtime, the read-only rootfs, seccomp, dropped caps, cgroups, PID and disk
limits, and the lockdown network posture all applied to bash/run_python but
**not** to these file operations.

A separate audit (issue #784, point 4) also required an honest classification
of every other native tool that performs host `os.*` / network I/O.

## Decision

**File tools execute in the sandbox.** A new sandbox seam
`Sandbox.RunFileOp` (`internal/sandbox/fileops.go`) dispatches read/write/edit
into the active backend. The container backend runs a one-shot
`podman exec -i python3 -c <embedded fileops.py>` through the same
`podmanArgs` as bash, so the file op inherits the container's runtime,
seccomp, caps, cgroups, disk/PID limits, and network posture by construction;
it deliberately does **not** use the run_python IPython bridge (no kernel boot,
no serialization against run_python, works in lockdown). The host backend
(test/dev only, `fleet_host_executor`) runs the same embedded script via a
plain `python3` subprocess so semantics are byte-identical. The three tools are
bound to the per-turn sandbox exactly like bash/run_python; invoked with a nil
sandbox they **fail closed** — there is no host-execution fallback, and an
untagged release build contains no host file-op implementation at all (the
#159 posture, extended to file I/O). Host-side path validation stays as
INPUT (identical error strings, all traversal/symlink/`..` tests unchanged);
it is no longer the execution mechanism.

The container mounts the shared workspace root for bash/Python compatibility,
so the FileOp protocol also carries the *narrow* per-conversation or scheduled
worktree root. Immediately after sandbox assignment, `BindFileOpRoot` captures
that root's device/inode identity **inside the selected runtime**. Every later
writable FileOp opens the root relative to a trusted bind-mount anchor, rejects
an identity mismatch, then walks all remaining components with directory
descriptors and `O_NOFOLLOW`; open and replace are descriptor-relative. This
closes both interior symlink swaps and whole conversation-directory exchanges.
Supporting-document mounts form separate read-only FileOp capabilities and
cannot be selected for write/edit. Atomic replacement fsyncs the file and
parent directory, creates new directories as exact `0750` and new files as
`0600`, and preserves an existing file's mode and ownership when the rootless
mapping permits. If a FileOp is cancelled or reaches its 60-second ceiling,
Fleet synchronously SIGKILLs the whole container and poisons/retires it, as for
bash (#796); killing only the host-side `podman exec` client would allow a
helper to finish a late rename.

At #784's landing, the older truncation spill remained on host `/tmp` and was
therefore no longer readable by sandboxed `view_file`. Issue #793 subsequently
removed that host spill rather than granting the sandbox access to it. One final
model-output boundary now retains only post-governance text through the confined
`RunFileOp` seam, under a fixed-slot workspace lifecycle. Interactive and
isolated-worktree scheduled drivers bind the artifact writer and `view_file` to
the same private root. Shared non-worktree scheduled runs bind the sandbox and
file-tool root but deliberately install no artifact writer because concurrent
tasks do not own that root; their hard model-output cap still applies. See
[`TOOL-OUTPUT-BOUNDARY.md`](../TOOL-OUTPUT-BOUNDARY.md).

**Documented host-side exception classes.** The remaining native tools that do
host I/O are, by design, host-side **control-plane / broker** operations, not
sandbox data-plane execution. They are not agent code execution and must reach
host-brokered credentials/network that by invariant never enter the sandbox:

- **Host network / brokered fetch**: `web_fetch`, `web_search`,
  `tavily_search`, `smart_search`, `download_url` (HTTP fetch),
  `generate_image` (provider API), `browserbase_live_view` (#987 — one authenticated GET to a fixed public
  vendor host that converts a hosted browser session id into a live-view URL
  for a HUMAN; it drives no browser, so ADR-0044's "browser automation is a
  connector" stands. Registered per turn only when a credential is actually
  reachable — the running user's own Browserbase connector key, or a box-wide
  `BROWSERBASE_API_KEY`; see `docs/BROWSERBASE.md`), `playwright_browser`
  (`internal/tools/playwright_browser.go`, `internal/playwrightrunner/` —
  brokered headless Chromium automation and Co-Piloted Live Browser View
  sessions), and `connector_studio` (`probe_http`, `probe_browser`,
  `start_copilot_session`, `test_custom_tool` in
  `internal/tools/connector_studio.go`, `internal/httpapi/connector_studio.go`).
  `playwright_browser` and `connector_studio`'s browser probes execute a fixed,
  compile-time embedded Playwright runner with a minimal allowlisted
  environment (no host `os.Environ()` or Fleet secrets), accept only fixed
  declarative selector/navigation steps (`goto`, `fill`, `click`, `wait_for`,
  `press`, `select`, `extract`, `sleep` — no model-authored JS evaluation),
  route all browser egress through an ephemeral host-side `netguard.IsBlockedIP`
  SSRF proxy, block non-`http(s)` schemes (`file://`, `javascript:`, `data:`),
  resolve `$secret:<field_id>` references host-side from the `show_ui` password
  stash, and scrub all credential forms from returned content, DOM elements,
  network calls, and extracted values. These use host-side
  credentials and the egress-proxy/allowlist posture; running them in the sandbox would either leak
  credentials in or lose the host broker.
- **Host workspace staging** (path-validated legacy exception):
  `publish_artifact` stats a confined path — resolved through the run's
  directory, opened without following a symbolic link below the workspace
  root — and records a pointer rather than opening arbitrary content. It
  invokes no shell, dynamic import, or template executor; every
  model-selected path passes the workspace/pathsec allowlist. This class
  originally also covered `download_url` (writing fetched bytes),
  `generate_image` (reading reference images, writing provider output), and
  `xlsx` (a host zip read/rewrite) — those three were migrated in #1083: they
  are bound to the per-turn sandbox and move every file byte through the
  `RunFileOp` seam (nil sandbox fails closed, no host fallback), while their
  network halves stay host-side under the brokered-fetch class above.
  `download_url` streams a large body through the seam's `stream` op: chunks
  append, at a checked offset and ctime (each step names the ctime the step
  before reported, so a change in between is refused), to a hidden
  `.fleet-download-<random>.partial`
  file that the last chunk renames into place without replacing anything (or
  that an abort removes; a later first chunk sweeps partials untouched for an
  hour, for when the abort could not run). The executor refuses that op for
  any other name, so it cannot extend or delete a file the agent made, and the
  walk, no-follow and bound-root checks are the same as for a write. See
  [docs/DOWNLOAD_URL.md](../DOWNLOAD_URL.md).
- **Approval/email broker staging**: `email_materialize` reads a size-bounded,
  conversation-confined content file after the send-email approval stager has
  selected it; inline email previews similarly read validated upload/workspace
  attachments. These reads are fixed broker code needed before an approved host
  send, not a general file API. They remain a documented check-then-read host
  exception and are candidates for FileOp migration. The host opens the
  conversation directory without following a symbolic link — the sandbox owns
  the workspace mount and can rename that directory and leave a link in its
  place — and reads only through the opened directory
  (`tools.OpenConversationDir`, `internal/tools/workspacedir.go`): a
  conversation directory that is a symbolic link is refused, never followed,
  and a link swapped in after the open is not followed either. The file itself
  is resolved inside that directory and opened with no link followed at any
  component.
- **Host datastore / control state**: `task_tracker`, `notes`, `memory`,
  `publish_artifact`, `enable_mcp_connectors`, `shared_file_write`, and
  `connector_studio` (`search_catalog`, `connect_mcp`,
  `create_custom_connector`) write governed database/control records, not
  arbitrary model-selected host files.
  `shared_file_write` ([ADR-0114](0114-chat-written-shared-files.md)) writes a
  text row in `chat.shared_files` (row-locked) and then restages that row's
  read-only `shared/` copy from the database; its optional `from_path` input is
  read through the sandbox's `RunFileOp` seam, never by a host open.
  `connector_studio` is scoped to the authenticated interactive chat user,
  seals API keys and Playwright credentials/storage state via `secretbox` in
  `remote_mcp_servers.api_key_enc`, enforces fixed URL origins on
  `http_tools` connectors, and enables the saved connector on the current
  conversation under `connectorLocks`.
  `enable_mcp_connectors` (`internal/tools/enable_mcp_connectors.go`,
  `internal/httpapi/enable_mcp_connectors.go`) is the interactive chat
  connector-selection control-plane tool: it mutates only the conversation's
  `OptionalMCPServersEnabled` datastore column and stages/resolves approval and
  `approval_resume` rows, serialized per `(user, conversationID)` under
  `connectorLocks`. Its threat model and authorization boundaries:
  1. **Catalog & preference boundary**: accepts only bundled optional MCP
     servers from `MCPServerCatalog()` (excluding the native `image_generation`
     toggle and third-party remote MCP connections) that are live (`ToolCount > 0`),
     enabled in the user's `ConnectorPrefs` (failing closed if preferences
     cannot be loaded), permitted by `interactive_hidden_tools` and the
     conversation's resolved effective bundle persona policy
     (`resolveTurnPersona` + `PersonaPolicy`), unambiguous under
     `PromptSafeName`, and within the deterministic 25-connector system-prompt
     cap (`MaxAvailableOptionalInPrompt`).
  2. **Approval & atomic persistence boundary**: in standard mode, calls
     `store.StageEnableMCPConnectorsApproval` to atomically supersede any
     pending card and insert a handler-only pending approval card with
     `resume_state = 'armed'` in a single database transaction, performing no
     connector mutation until the human approves (`runStagedEnableMCPConnectors`
     re-validates against the current store and effective persona state at
     approval time); in explicit conversation auto-approve mode (`isAutoApprove()`
     or `autoApproveInTest`), calls `store.AutoApproveEnableMCPConnectors` to
     atomically supersede any pending card, persist `OptionalMCPServersEnabled`,
     insert the `approved` audit record, and enqueue the `'resume'` input row
     (`resume_state = 'claimed'`, or `'skipped'` when blocked by another pending
     card or rate/queue limits) in a single database transaction so connector
     state, approval state, and resume queueing can never diverge.
  3. **Resume & credential boundary**: when `AutoApproveEnableMCPConnectors`
     atomically enqueues the `'resume'` input row, returns `StopTurn: true` so
     the next turn mounts the newly enabled connectors through the standard
     host-side MCP broker (ADR-0040 / ADR-0042); when the continuation is not
     enqueued, returns `StopTurn: false` so the current turn finishes cleanly.
     No connector credentials ever enter the sandbox or model context.
- **Admin-authored scheduler gate**: `run_if` executes a shell command before
  task promotion as the Fleet host user. Only an authenticated admin can create
  or change it; the command receives a fixed minimal environment with no Fleet
  credentials, has a 300-second maximum timeout, and retains at most 8 KiB of
  stderr. It is operator configuration, not model-authored execution or a task
  tool, and is deliberately not available to `create_task`.
- **Credential enrollment control plane**: remote-MCP OAuth authorization and
  callback endpoints plus API-key connector intake/probes handle credentials in
  fixed parent-side HTTP code before encrypted storage. They are not
  model-callable. Per-run lookup, refresh, client construction, and MCP calls
  are child-owned under ADR-0040.
- **Host observability/control state**: bash audit and agent audit/session logs
  remain host control-plane state. The former bash/run_python/web_fetch temp
  spills and agent-history overflow breadcrumbs are removed; governed recovery
  bytes are written only through the bound sandbox FileOp capability.

**Amended 2026-08-22 (enterprise security audit).** Three corrections to the
enumeration above, because it presents itself as exhaustive and an auditor will
read it that way:

- **`fastio_upload` is gone from both lists.** There is no native Go
  `fastio_upload` tool any more — Fast.io is an MCP server, gated by
  `internal/agentcore/mcp_fastio_guard.go` and reached through the broker like
  any other connector. Leaving it enumerated as a host-read exception claimed a
  hole that does not exist, which is its own kind of inaccuracy. (The "Deferred"
  section still names it as a migration candidate; that entry is historical.)

- **Host `git` worktree management** was not enumerated and should have been.
  `internal/scheduledrun/worktree.go` and `internal/worktree/worktree.go` run
  `git worktree add/remove` and `git branch -D` on the host via
  `exec.CommandContext`. This is not model-authored: the argv is
  fleet-constructed, no shell is involved, and the only externally-influenced
  component is `WorktreeConfig.BranchPrefix`/`BaseBranch`, both of which are now
  validated as git ref-name fragments with a leading-dash refusal
  (`models.WorktreeConfig.Validate`) — `BaseBranch` reaches `git worktree add` as
  a trailing positional with no `--` separator, so a leading dash would
  otherwise have been parsed as an option. It belongs in the control-plane class,
  named rather than implicit.

- **Admin-triggered host `podman` build/run** was not enumerated either.
  (Removed with the Rampart engine in ADR-0063; recorded here as it stood.)
  `internal/rampartinstall/installer.go` shells out to `podman` with fixed
  arguments behind `POST /admin/pii-redaction/install`, which is admin-gated
  (`internal/httpapi/routes.go`) and not model-callable. Same reasoning: fixed
  argv, no shell, operator-initiated — a control-plane operation, but one this
  ADR should have listed.

Neither addition weakens the invariant: the sandbox is still mandatory for every
agent tool call's data-plane execution, and neither of these is an agent tool.
What changes is that the enumeration is now actually complete, so "is this
exception in the ADR?" is a question with a reliable answer.

**Amended 2026-11-18 (how the host opens a conversation directory).** Apart
from the three exceptions at the end of this paragraph, every host-side read,
write, listing, mkdir, chmod, copy or removal inside a conversation's workspace
— the classes above, and the control-plane code that serves and stages
workspace files (the workspace file route, `@file` context handles, attachment
staging, the multiplayer private-workspace swap, team files and branch copies,
the chat transfer's skill purge and attachment move, the Sources listing, the
admin storage report, user-skill materialization, the seeded supporting-doc
links) — opens the conversation directory through
`tools.OpenConversationDir` / `EnsureConversationDir`: the name is `Lstat`ed,
opened, and proven to be the directory that was `Lstat`ed, and all further work
goes through that open directory. A conversation directory that is a symbolic
link is refused (the browser gets the same 404 as a missing file, a tool gets an
error, the server logs it) and is never followed, chmodded or written through.
The directories of scheduled runs below the workspace root (a worktree, which a
whole-root sandbox can rename) are opened the same way, with no link followed at
any level, and a persistent conversation sandbox's mount source is opened the
same way and checked with a marker file placed through that descriptor, which
must be found inside the started container. A process that can read the
marker's name could recreate it in a directory it can already write, so the
check does not single out the prepared directory; it does rule out podman
mounting a directory nothing in the workspace could reach. Three things still
work by path. The file tools' input validation (`ValidatePath` / `ValidatePathForRead`, `internal/tools/pathsec.go`)
resolves the model's path with `EvalSymlinks` and `os.Stat` on the host before
the operation runs in the sandbox: it opens no file and returns no content, and
the operation itself is confined by the sandbox's file-op anchor, but the
validation itself still goes by path. And two pathname
consumers are other processes: host-side connectors handed the conversation
directory as `${FLEET_WORKSPACE}` (checked to be a real directory when the turn
or approval scope opens, not afterwards), and `git` operating on a worktree.

## Consequences

ADR-0002 now states the enforceable boundary precisely: general model-authored
local execution is sandboxed, while the fixed control-plane exceptions above
are documented rather than silently contradicted.
File tools can no longer reach host paths that are not sandbox mounts even when
host validation would allow them; model-output retention is instead rooted in
the effective sandbox workspace;
operator `FLEET_ALLOWED_DIRS` dirs are reachable through the file tools only if
the operator also mounts them into the sandbox (documented). A write under a
read-only supporting-doc mount now fails with an in-container EROFS-style error
instead of a host pathsec error — same containment, different text. Each
container file op adds one short-lived `podman exec` (~50–150 ms); a persistent
in-container fileops session to amortize it is deferred. Governed large-output
recovery uses 16 immutable workspace slots through this same seam (capacity is
never reused within the workspace lifecycle); there is no host-temp fallback.

## Deferred

Migrating the staging/read / compute tools (`xlsx`, `download_url`,
`generate_image`, `fastio_upload`, and email materialization) onto the seam; a
persistent fileops exec session; auto-mounting `FLEET_ALLOWED_DIRS`; and #787's
edit-semantics hardening (unique-match, content hashes, CRLF preservation and a
multi-file patch contract), for which the `FileOpRequest` shape is deliberately
prepared.
