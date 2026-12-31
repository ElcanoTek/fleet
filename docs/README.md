# fleet documentation index

Two lists. **By question** (first) is curated: the pages an agent or
contributor reaches for most, grouped by what they need to know, in the order
that used to live inside `AGENTS.md` before it moved here so that guide stays
short. **All pages** (second) is complete: every Markdown file in `docs/`,
alphabetically, with its title — a test (`scripts/check_docs_index_test.go`)
fails when a page is added without a row there. Every entry is a design note,
runbook or decision record about how fleet is shaped — the *why* a code comment
cannot carry. The historical one-paragraph feature notes are in
[`FEATURE-NOTES.md`](FEATURE-NOTES.md), and every decision that touches an
invariant is an ADR in [`adr/`](adr/), which keeps its own index.

Four other entry points sit outside this directory:
[`../AGENTS.md`](../AGENTS.md) (the operating guide, for humans and agents
alike), [`../CONTRIBUTING.md`](../CONTRIBUTING.md) (the contributor front
door), [`../ONBOARDING.md`](../ONBOARDING.md) (clone to a first sandboxed
chat turn — at the root because Claude Code's `/team-onboarding` reads it
there) and [`../.agents/skills/steward/SKILL.md`](../.agents/skills/steward/SKILL.md)
(how a PR is driven to green after it is opened).

## By question

- **Versioning and releases** (date-based `vYYYY.MM.DD.N`, tagged automatically
  on every green push to `main`; there is no `VERSION` file, no semver, and no
  release ceremony — do not add a hand-authored version number anywhere):
  [`docs/VERSIONING.md`](VERSIONING.md) +
  [ADR-0059](adr/0059-date-based-rolling-releases.md); `main` is the only
  branch and every PR squash-merges into it —
  [ADR-0062](adr/0062-trunk-based-development.md)
- **Per-feature design notes** (shipped design, deviations from the issue, honest
  scope — one bullet per feature): [`docs/FEATURE-NOTES.md`](FEATURE-NOTES.md).
  Newer features each have a dedicated page in [`docs/`](./), and invariant
  changes have an ADR in [`docs/adr/`](adr/).
- **Agent runtime mechanics** (per-turn sandbox seal, cost/token ceilings,
  context compaction, MCP credential allowlist, the scheduled end-of-run
  verifier, git-worktree isolation): [`docs/AGENT-RUNTIME.md`](AGENT-RUNTIME.md)
- **Architecture overview:** [`README.md`](../README.md) ("Architecture at a glance")
- **Logs, traces and correlation** (the JSON log format and its `turn_id`/`run_id`/`trace_id`
  keys, the log redactor, which spans exist, OTLP over TLS/mTLS, a local
  Collector → Jaeger/Tempo setup): [`docs/TELEMETRY.md`](TELEMETRY.md) +
  [ADR-0102](adr/0102-structured-logs-and-traces-across-the-broker.md)
- **What does this environment variable do / what is it set to?** Every
  variable, generated from the one place it is declared:
  [`docs/CONFIGURATION.md`](CONFIGURATION.md); on a box, `fleet config explain
  [KEY…]`. Adding a setting, the accessor and the lint rule:
  [`docs/CONFIG-REGISTRY.md`](CONFIG-REGISTRY.md)
- **Why the invariants are the way they are:** [`docs/adr/`](adr/)
  (Architecture Decision Records)
- **Contributor workflow + CI gates:** [`CONTRIBUTING.md`](../CONTRIBUTING.md)
- **Driving a PR to green after it is opened** — the follow-up loop for any
  coding agent or human. Posture: *we can fix everything*; if you are driving
  the PR, every red check and every open thread on it is yours, whoever wrote
  the code. The procedure is the skill
  [`.agents/skills/steward/SKILL.md`](../.agents/skills/steward/SKILL.md)
  (`.claude/skills/steward` is a symlink to it); the reference behind it —
  the two CI lanes, promotion mechanics, reviewers, pinned tool versions, the
  local-reproduction traps — is
  [`docs/PR-STEWARDSHIP.md`](PR-STEWARDSHIP.md)
- **Documentation for the people USING fleet** (the two in-app guides at
  `/help`, the `fleet-guide` built-in skill that lets the assistant answer from
  the same text, and the one-source-two-copies rule `make sync-guides` and
  `scripts/check_guides_sync_test.go` enforce):
  [`docs/USER-GUIDES.md`](USER-GUIDES.md)
- **Interface languages** (the 18 supported languages, listed there; language
  selection, Auth handoff, bundle catalogs and translation coverage):
  [`docs/LOCALIZATION.md`](LOCALIZATION.md)
- **Testing strategy** (which layer a new test belongs in, the recorded
  chat-stream contract every consumer replays, and the rules a test must meet
  to be able to fail): [`docs/TESTING-STRATEGY.md`](TESTING-STRATEGY.md); the
  CI lanes themselves (unit / fake-LLM / mocked + live Playwright / canary)
  and how to run each: [`docs/TESTING.md`](TESTING.md); how every DB test gets
  a database of its own: [`docs/TEST-DATABASES.md`](TEST-DATABASES.md)
- **The scanning stack** (who checks what, why ruff owns Python lint, why
  Semgrep runs all four registry packs — `p/github-actions`, `p/golang`,
  `p/javascript`, `p/python` — and blocks with 7 false positives waived at the
  line, what blocks vs what only reports, and the known gaps, chief among them
  that the `dev` ruleset requires no status checks):
  [`docs/SCANNING.md`](SCANNING.md)
- **CodeQL** (why default setup was replaced by an advanced-setup workflow, how
  the Go toolchain is resolved, why it runs security queries only, why a
  `pull_request` run certifies a diff and not a tree, and the High-band threshold
  plus accepted-findings register): [`docs/CODEQL.md`](CODEQL.md) +
  [ADR-0048](adr/0048-codeql-severity-gating.md)
- **HTTP API versioning** (the `/v1` prefix + `X-Fleet-API-Version` + `/api-info`
  discovery + deprecation contract): [`docs/api-versioning.md`](api-versioning.md)
- **Machine clients** (what the TLS front routes to the Go listeners and why the
  bare paths 307 to `/login`, minting a key into the store the *service* reads,
  `X-API-Key` as the one public auth path, `/v1/tasks/estimate` as the free
  connection test): [`docs/API-CLIENTS.md`](API-CLIENTS.md) +
  [ADR-0053](adr/0053-public-api-through-the-tls-front.md)
- **Generated HTTP contracts** (`docs/openapi.yaml` generated from the router
  plus the `internal/apispec` route catalog, the web types generated from it
  by `openapi-typescript`, `make api-contracts`, the `contracts` CI drift
  gate, and what phase 3/4 of #2050 still adds): [`docs/HTTP-CONTRACTS.md`](HTTP-CONTRACTS.md) +
  [ADR-0109](adr/0109-generated-http-contracts.md)
- **Reading auth facts from the spec** (`x-fleet-permission` per operation,
  `x-fleet-api-version`, `x-fleet-key-types`, the tests that pin them, and the
  manifest contract-checker fact → spec-path map): [`docs/MANIFEST-CONTRACT.md`](MANIFEST-CONTRACT.md)
- **One database** (both stores in one Postgres database, one schema each; the two-database layout and `fleet db consolidate` were removed; which stored text loses U+0000 and which keys never change): [`docs/ONE-DATABASE.md`](ONE-DATABASE.md) + [ADR-0098](adr/0098-one-database-two-schemas.md)
- **Links that survive sign-in** (a signed-out or expired visitor's link —
  `/chat?draft=…`, a team or task link, any page — parked in a `__Host-`
  cookie and redeemed on the landing every sign-in leg ends on; the
  open-redirect rules; the revoked-session `?return_to=`):
  [`docs/DEEP-LINK-SIGN-IN.md`](DEEP-LINK-SIGN-IN.md)
- **One server per database** (a second `fleet serve` on a database another
  one owns refuses before its boot recovery, naming the owner; the wait on a
  restart; what the CLIs may still do alongside a server):
  [ADR-0122](adr/0122-one-server-owns-the-database.md)
- **One identity table** (one `core.users` row per person, role plus Operations Center scope, the merge of the scheduler's users, the retired Operations Center bearer): [`docs/IDENTITY.md`](IDENTITY.md) + [ADR-0105](adr/0105-one-identity-table.md)
- **Who is calling** (the typed request principal, the one account lookup both planes share, why no handler reads an identity header): [`docs/PRINCIPAL.md`](PRINCIPAL.md) + [ADR-0108](adr/0108-typed-principal.md)
- **Database migrations** (the two runners, safe-DDL patterns, the migration DDL
  linter, `fleet migrate status`, rollback scope, and how a release rollback
  undoes the new release's migrations): [`docs/MIGRATIONS.md`](MIGRATIONS.md) +
  [ADR-0123](adr/0123-a-release-rollback-undoes-the-new-releases-migrations.md)
- **The browser tier** (the fleet binary serves the Vite SPA and every
  `/api/*` route in-process — auth gate, CSRF, OIDC, CSP, SSE — and how the
  Next.js `fleet-web` tier was retired on upgrade):
  [ADR-0091](adr/0091-go-serves-the-browser-tier.md) +
  [`web/AGENTS.md`](../web/AGENTS.md)
- **Downloading a chat** (the three export formats and why the readable one is
  the default, the include-the-agent's-work scope, and the HTML renderer's
  escaping guarantees): [`docs/CHAT-EXPORT.md`](CHAT-EXPORT.md)
- **Chat stream recovery** (why a lost SSE socket reconciles against Postgres
  instead of stamping a terminal state — the walk-away-and-come-back case):
  [`docs/CHAT-STREAM-RECOVERY.md`](CHAT-STREAM-RECOVERY.md)
- **The chat view while the agent works** (the status line that replaces the
  model's between-tool-call narration in the default view, the Working notes
  under Show details, and the paragraph break between model steps):
  [`docs/CHAT-WORKING-STATUS.md`](CHAT-WORKING-STATUS.md)
- **The running turn bar and "Answer now"** (live time, tool
  calls, context and credits under Show details; the button beside Stop that
  ends tool use and asks for the answer):
  [`docs/LIVE-TURN-BAR.md`](LIVE-TURN-BAR.md)
- **What became of one turn** (the per-turn outcome endpoint the client reads
  instead of inferring from a liveness probe plus a transcript, and why a
  pre-answer failure now offers Retry): [`docs/TURN-OUTCOME.md`](TURN-OUTCOME.md)
- **Shared files** (the native cross-chat file library: canonical bytes
  host-side, a read-only staged tree under the workspace root both sandbox
  backends mount, the reconciler, the size cap):
  [`docs/SHARED-FILES.md`](SHARED-FILES.md)
- **Attachment scoping** (why the uploads tree is mounted into no sandbox, how
  a turn's attachments reach one — staged into that conversation's own
  workspace on both backends — the per-owner upload segment that makes
  containment the ownership check, and the injected-context column that keeps
  server-added context out of the user's message text):
  [`docs/ATTACHMENT-SCOPING.md`](ATTACHMENT-SCOPING.md) +
  [ADR-0058](adr/0058-per-conversation-attachment-scoping.md)
- **Task titles** (the operator-facing display label, and why it is NOT the
  unique import/export `name` column): [`docs/TASK-TITLES.md`](TASK-TITLES.md)
- **Task ownership and copy lineage** (who owns a re-run or clone made with an
  API key, `new_lineage`, the create-time check that refuses a connector the
  owner cannot resolve, `PUT /tasks/{id}/owner` /
  `fleet sched task set-owner`, and which tasks each route reads or acts on:
  `view_all_logs` reads, it does not act): [`docs/TASK-OWNERSHIP.md`](TASK-OWNERSHIP.md)
- **Chat administration** (finding, reading, messaging, stopping,
  transferring and changing any chat, and editing or pausing its patrols, from
  `fleet chats` / `fleet patrol` or Settings → Admin → Chats; every change
  recorded and noted in the chat): [`docs/OPERATORS.md`](OPERATORS.md#chat-administration--fleet-chats-and-fleet-patrol)
  + design note [`docs/CHAT-ADMINISTRATION.md`](CHAT-ADMINISTRATION.md)
  + [ADR-0115](adr/0115-chat-administration.md)
  + [ADR-0117](adr/0117-helping-a-chats-people.md) (who needs help, the
  read-only view of a chat as its owner sees it, and the note an
  administrator pins to a chat)
- **Account groups in the Tools picker** (bundle-supplied sets of connector
  accounts as chips; the manifest block, a live source, what a click does):
  [`docs/ACCOUNT-GROUPS.md`](ACCOUNT-GROUPS.md)
  + [ADR-0119](adr/0119-account-groups-source-is-a-host-read.md) (the source
  is a declared read fleet runs with no turn behind it)
- **Worktree tasks and the workspace repository** (the host runs no git in
  the repository at the workspace root; the run's sandbox makes the branch
  and the checkout; `.git`, `.fleet-worktrees/` and `mcp-shared/` are
  read-only in whole-root sandboxes; what fails in a worktree run and why):
  [ADR-0118](adr/0118-host-git-and-workspace-git-dirs.md)
  + [`docs/AGENT-RUNTIME.md`](AGENT-RUNTIME.md)
- **Sharing work inside a project** (team-shared chats and the read-only view
  teammates branch from, "team learnings" as the user-facing name for a
  project's shared memory, the vocabulary, and why a team-shared chat can only
  live inside a team-shared project; since ADR-0079 a share carries the chat's
  outputs, a teammate's branch copies them, and archive unshares):
  [`docs/TEAM-SHARING.md`](TEAM-SHARING.md)
  + [ADR-0057](adr/0057-team-shared-chats-live-in-team-shared-projects.md)
  + [ADR-0079](adr/0079-a-team-share-carries-the-chats-outputs.md)
- **Agent Plugins** (the portable `plugin.json` + `skills/` + `mcp.json`
  package format from agent-plugins.org, loaded from the bundle's `plugins/`
  dir and `plugin_roots:`; how it maps onto the skills tree + MCP catalog, the
  spec's failure boundaries, what is deliberately not read):
  [`docs/AGENT-PLUGINS.md`](AGENT-PLUGINS.md) +
  [ADR-0054](adr/0054-agent-plugins.md)
- **MCP server hot-reload** (add/remove/update MCP servers without a restart via
  `fleet mcp reload` / SIGHUP / admin endpoint): [`docs/MCP-RELOAD.md`](MCP-RELOAD.md)
- **Gating a client bundle's manifest in its own CI** (the reusable
  `validate-bundle.yml`, the `mcp_catalog` check, why `credentials` and
  `manifest` cannot be the default gate):
  [`docs/BUNDLE-PREFLIGHT.md`](BUNDLE-PREFLIGHT.md)
- **Testing MCP servers** (`fleet mcp test` per-server smoke: handshake +
  tools/list with the boot loader's exact env/gates; plus the full testing
  ladder): [`docs/MCP-TESTING.md`](MCP-TESTING.md)
- **The connector directory** (trust classes, the built-in hosted-server
  catalog, provenance tiers) and its **guided onboarding** (setup hints,
  guided tenant/API-key/BYO-client add forms, the per-user api_key auth mode):
  [`docs/MCP-CATALOG.md`](MCP-CATALOG.md) +
  [`docs/CONNECTOR-ONBOARDING.md`](CONNECTOR-ONBOARDING.md)
- **How a remote MCP server's authorization server is discovered** (the chain,
  what a proxied issuer must prove, tenant scoping, dynamic client
  registration, the `offline_access` clause):
  [`docs/MCP-OAUTH-DISCOVERY.md`](MCP-OAUTH-DISCOVERY.md)
- **Connecting hosted (official, per-user OAuth) MCP servers** — what each
  vendor needs before Connect works, how to read a failure, and which vendors
  were verified live: [`docs/HOSTED-CONNECTORS-RUNBOOK.md`](HOSTED-CONNECTORS-RUNBOOK.md) +
  [`docs/MCP-CATALOG-STATUS.md`](MCP-CATALOG-STATUS.md) (the #1006 status
  table, the per-entry catalog audit and the #986 inventory of every
  built-in entry)
- **What checks the built-in MCP directory automatically** (the nightly
  dead-link lint and the credential-less handshake against every open entry,
  and how to arm an api_key fixture):
  [`docs/MCP-CATALOG-SMOKE.md`](MCP-CATALOG-SMOKE.md)
- **Bundle-managed SES/S3 email-report infrastructure:** use the external
  canonical [new-client email-report runbook](https://github.com/ElcanoTek/production-support/blob/main/ses-s3/docs/NEW-CLIENT-EMAIL-SETUP.md);
  keep client-specific inventory in the external client bundle.
- **White-labeling from a bundle** (`branding:` — strings, `logo`, the themable
  color tokens, what stays build-time env, and the trust class of the two brand
  asset routes): [`docs/BRANDING.md`](BRANDING.md)
- **Admin-managed workspace feature settings** (the Settings → Admin Features
  panel: DB override > env var > default, live apply, the registry admission
  rule, what stays env-only): [`docs/ADMIN-SETTINGS.md`](ADMIN-SETTINGS.md)
- **Task notifications** (email/webhook channels, the admin Notifications
  panel with sealed write-only secrets + test sends, env precedence, the
  `blocked` status): [`docs/NOTIFICATIONS.md`](NOTIFICATIONS.md)
- **Temporary chats: what is deleted, when, and the warning beforehand** (the
  90-day inactivity window, the countdown in the sidebar and in the chat, the
  per-person cap, and what is deliberately not done):
  [`docs/CHAT-RETENTION.md`](CHAT-RETENTION.md)
- **Reclamation, disk backpressure & stuck-task backstops** (the one hourly
  maintenance loop, the daily `fleet-maintenance.timer`, the free-space floor
  that sheds scheduled work while chat keeps serving, and the terminal backstop
  for every way a task can stall): [`docs/MAINTENANCE.md`](MAINTENANCE.md)
- **Which health endpoint a probe, load balancer or monitor should use**
  (`/livez`, `/readyz`, `/healthz`, `/health`: what each checks, and why
  `/healthz` is for monitors, not probes):
  [`docs/OPERATORS.md`](OPERATORS.md#health-endpoints--which-one-answers-what);
  the Helm chart's probes: [`docs/DEPLOYMENT-KUBERNETES.md`](DEPLOYMENT-KUBERNETES.md#health-probes)
- **Installing the backup/maintenance timers on an existing box**
  (`fleet timers install`, the `fleet update` offer + `--no-timers` opt-out,
  the non-systemd/Kubernetes posture): [`docs/TIMERS.md`](TIMERS.md)
- **Kubernetes as a first-class deployment** (the `deploy/helm/fleet` chart,
  the pluggable sandbox backend — `FLEET_SANDBOX_BACKEND=podman|kubernetes`,
  sandboxes as ephemeral pods, the fail-closed cluster preflight, and the
  honest deviations from the podman backend):
  [`docs/DEPLOYMENT-KUBERNETES.md`](DEPLOYMENT-KUBERNETES.md) +
  [ADR-0049](adr/0049-kubernetes-backend-split-control-plane.md). The
  bundle side of that path is
  [`ElcanoTek/example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config),
  the Kubernetes peer of `example-config` — out-of-repo client content, per the
  coupling doctrine below, so fleet links to it rather than vendoring it.
- **Load testing & benchmarks** (`fleet-bench` HTTP chat load via the fake-LLM
  seam + subsystem throughput benchmarks): [`docs/LOAD-TESTING.md`](LOAD-TESTING.md)
- **Prompt-cache prefix-stability contract** (what must stay byte-stable in the
  cacheable prefix so the provider prompt cache keeps hitting):
  [`docs/PROMPT-CACHE-CONTRACT.md`](PROMPT-CACHE-CONTRACT.md)
- **Upstream routing floor** (why a soft provider pin needs a serving-precision
  allow-list under it, and the served-upstream attribution that tells a routing
  fallback apart from a bad model):
  [`docs/UPSTREAM-ROUTING-FLOOR.md`](UPSTREAM-ROUTING-FLOOR.md)
- **Governed lifecycle hooks** (bundle-declared `hooks:` run in the sandbox at
  prompt-submit / pre+post-tool / turn-end; observe-or-narrow only, never widen):
  [`docs/HOOKS.md`](HOOKS.md) + [ADR-0038](adr/0038-governed-lifecycle-hooks.md)
- **Reporting a vulnerability:** [`SECURITY.md`](../SECURITY.md)

## All pages

Every page under `docs/`, A–Z. Add a row when you add a page; the test named
above fails otherwise.

- [`A2A.md`](A2A.md) — The A2A protocol server
- [`ACP.md`](ACP.md) — `fleet acp` — fleet as an Agent Client Protocol agent
- [`ADMIN-SETTINGS.md`](ADMIN-SETTINGS.md) — Admin-managed workspace feature settings
- [`AGENT-LOOP-HARDENING.md`](AGENT-LOOP-HARDENING.md) — Tool call recovery, repeat limits and connector result previews
- [`AGENT-PLUGINS.md`](AGENT-PLUGINS.md) — Agent Plugins (#1166)
- [`AGENT-RUNTIME.md`](AGENT-RUNTIME.md) — The fleet agent runtime
- [`API-CLIENTS.md`](API-CLIENTS.md) — Machine clients: reaching the fleet API from another system
- [`api-versioning.md`](api-versioning.md) — HTTP API versioning (#321)
- [`APPROVAL-ALERTS.md`](APPROVAL-ALERTS.md) — Direct-MCP approval alerts (email, Slack, or any configured MCP) when a blocking approval card is staged
- [`NEEDS-APPROVAL-FILTER.md`](NEEDS-APPROVAL-FILTER.md) — Sidebar **Needs approval** conversation filter and pending-approval row status indicator
- [`READY-REPLIES.md`](READY-REPLIES.md) — the sidebar's **Ready** mark: a reply finished in a chat its person has not looked at since; what marks a chat, what clears it, and the folded project that speaks for its chats
- [`APPROVAL-CARDS.md`](APPROVAL-CARDS.md) — Approval cards: the human-review surface in chat
- [`APPROVAL-CARD-DESCRIBERS.md`](APPROVAL-CARD-DESCRIBERS.md) — Approval-card describers: a bundle-declared read turns a critical call into a readable card (ADR-0082)
- [`APPROVAL-RESULT-CARDS.md`](APPROVAL-RESULT-CARDS.md) — Approval result cards: a settled card reads the outcome card the call's own result carries (ids, status, link, Retry failed), and the readable pending card's layout (ADR-0084)
- [`APPROVAL-PROGRESS.md`](APPROVAL-PROGRESS.md) — Approval progress: a running approved call shows its MCP progress, and a push says when it ends or the chat waits
- [`APPROVAL-STOP.md`](APPROVAL-STOP.md) — Stopping a running approved call: Stop sends the MCP cancellation and waits for the server's answer after its current item (ADR-0090)
- [`APPROVAL-NARROWING.md`](APPROVAL-NARROWING.md) — Approval narrowing: untick records on a readable card and approve the rest of one call in one click (ADR-0089)
- [`APPROVAL-EMAIL-EDIT.md`](APPROVAL-EMAIL-EDIT.md) — Editing an email on its approval card: change To, Cc, Bcc, the subject or the body, and send that version (ADR-0135)
- [`SLACK-APPROVALS.md`](SLACK-APPROVALS.md) — Approving from Slack: the Slack app to create, linking an account, what the direct message shows, what a press does, and what was tested against a stand-in only (ADR-0137)
- [`TEAMS-APPROVALS.md`](TEAMS-APPROVALS.md) — Approving from Microsoft Teams: the Azure bot and Teams app to create, linking, what differs from Slack, how a request is checked, and what to check with the first real tenant (ADR-0137)
- [`EMAIL-GRANTS.md`](EMAIL-GRANTS.md) — "Don't ask again" for an email's recipients: a chat's owner allows an address or a domain on the card, and later emails there go without one, with a receipt (ADR-0136)
- [`APPROVED-CALL-BUDGET.md`](APPROVED-CALL-BUDGET.md) — Approved-call budget: how long an approved card's MCP call may run, and the early "executing" reply
- [`ATTACHMENT-SCOPING.md`](ATTACHMENT-SCOPING.md) — Attachment scoping, and where a turn's injected context lives
- [`AUX-MODEL-CALL-METERING.md`](AUX-MODEL-CALL-METERING.md) — Auxiliary model-call metering (#1118)
- [`BACKUP_RESTORE.md`](BACKUP_RESTORE.md) — Backup & restore (disaster recovery)
- [`BATCH-CALLS.md`](BATCH-CALLS.md) — Batch MCP calls: timeout scaling, the single-record canary, and raw results (#1712)
- [`BENTO-PDF-EXPORT.md`](BENTO-PDF-EXPORT.md) — Bento PDF export — what shipped, and what it is not
- [`BENTO-STARTERS.md`](BENTO-STARTERS.md) — Bundle-provided default Bento themes and layouts, with custom and blank-deck overrides
- [`BOOTSTRAP-HOST-HYGIENE.md`](BOOTSTRAP-HOST-HYGIENE.md) — Bootstrap host hygiene: no Cockpit, a real hostname, key-only SSH
- [`BRANDING.md`](BRANDING.md) — White-labeling fleet from a bundle
- [`BROWSERBASE.md`](BROWSERBASE.md) — Browserbase: hosted browser sessions with a human handoff (#987)
- [`BUILDING-ON-FLEET.md`](BUILDING-ON-FLEET.md) — Building on fleet: the API as your automation substrate
- [`BUNDLE-PREFLIGHT.md`](BUNDLE-PREFLIGHT.md) — Bundle preflight in CI — the reusable gate and the `mcp_catalog` check
- [`BUNDLE-STAGING.md`](BUNDLE-STAGING.md) — Staging the default bundle for a bare install on an SELinux host (#1655)
- [`CHAT-CLIPBOARD-FORMATTING.md`](CHAT-CLIPBOARD-FORMATTING.md) — Chat clipboard formatting: stripping background highlight and theme CSS on copy, rich reply Copy with plain-text fallback
- [`CHAT-EXPORT.md`](CHAT-EXPORT.md) — Downloading a chat
- [`CHAT-PATROLS.md`](CHAT-PATROLS.md) — In-Chat Patrols & Timers (`chat_patrol`); a waiting approval card does not hold a scheduled run, and the run is told which cards are waiting ([ADR-0120](adr/0120-a-waiting-approval-card-does-not-hold-a-scheduled-run.md))
- [`BUDGETS.md`](BUDGETS.md) — budgets whose hard limit also stops chats, patrols and recurring runs: what is refused, held or skipped, how it goes on, and how far spend can pass the limit
- [`PATROL-ALERTS.md`](PATROL-ALERTS.md) — how each patrol run ended, the alert to its person when runs start going wrong (app, browser notification, email), and the pause after three failures in a row
- [`PATROL-COST-CONTROLS.md`](PATROL-COST-CONTROLS.md) — what a chat patrol is sent when it wakes after an hour or more: the carry-forward record or shortened old results, the per-patrol `full_history` opt-out, the calibrated size estimate, and summaries that reuse the prompt cache
- [`CHAT-TRANSFER.md`](CHAT-TRANSFER.md) — Transferring a chat, with its dashboard and patrols, to another person
- [`CHAT-HISTORY-WINDOW.md`](CHAT-HISTORY-WINDOW.md) — opening a long conversation on its newest turns: the windowed `GET /conversations/{id}` (`limit`/`before`/`from`, `history_page`), **Load earlier messages**, and gzip for the JSON reads
- [`CHAT-ORDER.md`](CHAT-ORDER.md) — your own order for pinned chats and for each project's chats, and the Temporary sort (Reorder mode; `GET`/`PUT /api/conversations/order`)
- [`SIDEBAR.md`](SIDEBAR.md) — the sidebar: one frame that scrolls as a whole and is the same on every page; top items, Pinned, Projects and Chats; one status per row; the Patrols page; Customize, the start page and presets; the admin workspace default; what the November 2026 redesign shipped, left out and changed on the server (`/api/sidebar`, `/api/admin/sidebar`, `GET /api/patrols`, `GET /api/patrols/{id}`)
- [`SIDEBAR-SEARCH.md`](SIDEBAR-SEARCH.md) — the rail's search looks everywhere: own, team, project and archived chats in one list of results, whatever sections are hidden or folded
- [`PATROL-LAUNCHPAD.md`](PATROL-LAUNCHPAD.md) — the Patrol Launchpad wizard and where it opens from (the sidebar's + menu, the Patrols page, `?launchpad=1`; `GET /api/patrols`, `POST /api/patrol-draft`)
- [`CHAT-RETENTION.md`](CHAT-RETENTION.md) — Temporary chats: what is deleted, when, and what people are told first
- [`CHAT-STREAM-RECOVERY.md`](CHAT-STREAM-RECOVERY.md) — Chat stream recovery — losing the socket is not losing the turn
- [`CHAT-SURFACE-METRICS.md`](CHAT-SURFACE-METRICS.md) — Chat-surface metrics: rate-limit 429s and stream reattaches (`/metrics`)
- [`CHAT-WORKING-STATUS.md`](CHAT-WORKING-STATUS.md) — The chat view while the agent works
- [`CODEQL.md`](CODEQL.md) — CodeQL: advanced setup, and the Go analysis that had stopped working
- [`COMPLETED-STEP-RECOVERY.md`](COMPLETED-STEP-RECOVERY.md) — Provider recovery after completed tool steps and preservation of verifier evidence.
- [`COMPOSER-TOOLBAR-AND-SHARE.md`](COMPOSER-TOOLBAR-AND-SHARE.md) — Composer toolbar declutter & Share from the start of a chat
- [`CONDITIONAL-TASK-COMPLETION.md`](CONDITIONAL-TASK-COMPLETION.md) — Conditional scheduled tasks
- [`CONFIG-REGISTRY.md`](CONFIG-REGISTRY.md) — Configuration registry: every env var declared once (#2053)
- [`CONFIG-RELOAD.md`](CONFIG-RELOAD.md) — Config hot-reload (#286)
- [`CONFIGURATION.md`](CONFIGURATION.md) — Configuration reference: every environment variable (generated)
- [`CONNECTION-SHARING.md`](CONNECTION-SHARING.md) — Sharing a remote MCP connection
- [`CONNECTOR-BUILDER.md`](CONNECTOR-BUILDER.md) — Connector Builder (`/connector-builder`), Custom Connector Runtime (`http_tools` & `playwright`), and Co-Piloted Live Browser View; saving a connector and test-running one of its tools on one card (ADR-0124)
- [`CONNECTOR-ONBOARDING.md`](CONNECTOR-ONBOARDING.md) — Connector-directory onboarding — guided setup, API keys, BYO OAuth clients
- [`CONNECTOR-PREFS.md`](CONNECTOR-PREFS.md) — Unified connector enablement — availability, selection, binding
- [`MULTI-ACCOUNT-CHATS.md`](MULTI-ACCOUNT-CHATS.md) — Several accounts of one connector in one chat: storage, the picker checklist, what the assistant is told, approval cards
- [`ACCOUNT-GROUPS.md`](ACCOUNT-GROUPS.md) — Account groups: bundle-supplied sets of connector accounts ("Clients") as chips in the Tools picker; the manifest block, per-box member status, what a click does
- [`CONTEXT-HANDLES.md`](CONTEXT-HANDLES.md) — Composer context handles (#517)
- [`CONVERSATION-AUTO-APPROVE.md`](CONVERSATION-AUTO-APPROVE.md) — Per-conversation auto-approve and 24-hour default approval timeout
- [`CONVERSATION-TITLES.md`](CONVERSATION-TITLES.md) — Conversation titles: the placeholder, the automatic title, and the kept names it never replaces (`keep_title`, `title_locked`)
- [`CREDITS-EXHAUSTED-NOTICE.md`](CREDITS-EXHAUSTED-NOTICE.md) — Out-of-credits notice (`credits_exhausted`): OpenRouter 402/403 key-limit and upstream quota detection, friendly top-up / licensing card
- [`CRITICAL-TOOL-ALIASES.md`](CRITICAL-TOOL-ALIASES.md) — Critical tool aliases: one audited action under two tool names (ADR-0071)
- [`CUTOVER.md`](CUTOVER.md) — v1 → fleet cutover runbook (a box already running the legacy chat + moc stack)
- [`SIDE-PANEL.md`](SIDE-PANEL.md) — The side panel: one email, chart, picture, CSV table, Excel workbook, PDF or HTML file open beside the chat, following the newest version, and what the assistant is told about it (`open_item`)
- [`DASHBOARD-VIEW.md`](DASHBOARD-VIEW.md) — Dashboard view: the chat as a live board of show_ui panels beside a chat rail (`panel` key, `view: "dashboard"`)
- [`DEAD-LETTER-RECURRENCE.md`](DEAD-LETTER-RECURRENCE.md) — A dead-lettered recurring occurrence spawns its successor (ADR-0070)
- [`DEAD-TASK-SWEEP.md`](DEAD-TASK-SWEEP.md) — Dead-Task & Patrol Sweep (Cost-Overrun Protector)
- [`DEEP-LINK-SIGN-IN.md`](DEEP-LINK-SIGN-IN.md) — Deep links survive sign-in
- [`SCHEDULED-COMPACTION-CHECKPOINTS.md`](SCHEDULED-COMPACTION-CHECKPOINTS.md) — Scheduled runs pause their tool loop at the resend budget so compaction recurs, and summarize for real; when the prompt floor crowds the budget, the budget applies to the history alone (#1600); stale bulky tool results are trimmed to previews before a summary is bought (#1742)
- [`DEPLOYMENT-KUBERNETES.md`](DEPLOYMENT-KUBERNETES.md) — Deploying fleet on Kubernetes
- [`DEPLOYMENT.md`](DEPLOYMENT.md) — Deploying fleet
- [`DISCUSS-RUN.md`](DISCUSS-RUN.md) — Discuss this run
- [`DOCTOR.md`](DOCTOR.md) — Doctor — box-level diagnose + repair (`fleet doctor` + Settings → Admin → System checks)
- [`DOWNLOAD_URL.md`](DOWNLOAD_URL.md) — download_url: streamed downloads (512 MB cap) and HTML interstitials, the download record, content reuse and download retention
- [`EMAIL-LAST-BATCHES.md`](EMAIL-LAST-BATCHES.md) — Email-last batches: definitive create failures settle, an abort still sends the one summary email (ADR-0081)
- [`ENABLE-MCP-CONNECTORS.md`](ENABLE-MCP-CONNECTORS.md) — In-chat Optional MCP connector enablement (`enable_mcp_connectors`)
- [`ENV-CLI.md`](ENV-CLI.md) — `fleet env` — inspect + edit the deployment env files
- [`EVENT-TRIGGERS.md`](EVENT-TRIGGERS.md) — Event-driven triggers — email ingress (#511)
- [`FEATURE-NOTES.md`](FEATURE-NOTES.md) — Feature design notes
- [`FILE-EDIT-SAFETY.md`](FILE-EDIT-SAFETY.md) — File-edit safety (#787, #1745)
- [`generating-demo-gif.md`](generating-demo-gif.md) — Generating the demo GIFs (TUI + web)
- [`GENERATIVE-UI.md`](GENERATIVE-UI.md) — Generative UI: interactive cards the agent builds in chat (`show_ui`), inline or by reference to a tool's result (ADR-0080, ADR-0086)
- [`GROUPED-APPROVALS.md`](GROUPED-APPROVALS.md) — Grouped approvals: the cards one turn stages for opted-in tools render as one card with a checkbox per call
- [`GUARDRAILS.md`](GUARDRAILS.md) — Prompt-injection guardrails (#702)
- [`HOOKS.md`](HOOKS.md) — Governed lifecycle hooks (#788)
- [`HOSTED-CONNECTORS-RUNBOOK.md`](HOSTED-CONNECTORS-RUNBOOK.md) — Hosted MCP connectors — operator runbook
- [`HTTP-CONTRACTS.md`](HTTP-CONTRACTS.md) — Generated HTTP contracts: what is generated from the router and the route catalog, the drift gate, and what phase 3/4 of #2050 adds (ADR-0109); how an error answer is shaped (a refusal's sentence, or a logged internal error answered with a fixed message)
- [`implementation-plans-enhancements.md`](implementation-plans-enhancements.md) — Implementation plans: enhancements (all shipped)
- [`IN-HOUSED-DEPENDENCIES.md`](IN-HOUSED-DEPENDENCIES.md) — In-housed dependencies
- [`INPUT-QUEUE.md`](INPUT-QUEUE.md) — Input queue & mid-turn steering (#785)
- [`INSTALLER.md`](INSTALLER.md) — The public one-line installer (`install.sh`)
- [`INTERACTIVE-HIDDEN-TOOLS.md`](INTERACTIVE-HIDDEN-TOOLS.md) — Tools hidden from interactive chat (`agent_policy.interactive_hidden_tools`, ADR-0085)
- [`keyboard-shortcuts.md`](keyboard-shortcuts.md) — Keyboard shortcuts
- [`KUBERNETES-LIVE-TEST.md`](KUBERNETES-LIVE-TEST.md) — Real-cluster sandbox integration test
- [`LEGACY-IMPORT.md`](LEGACY-IMPORT.md) — Legacy import — migrating chat + moc data into fleet
- [`LIVE-TURN-BAR.md`](LIVE-TURN-BAR.md) — The running turn bar (Show details) and "Answer now"
- [`LENS.md`](LENS.md) — Lens jobs from fleet: the bundle-declared connector and the two generic seams it uses (#1506)
- [`LIVE-QA-HARDENING.md`](LIVE-QA-HARDENING.md) — Fixes from live QA: inline Python figures, email approval cards, the sandbox font cache
- [`LIVE-RUNS.md`](LIVE-RUNS.md) — Live run visibility & take-over
- [`LLM-PROVIDERS.md`](LLM-PROVIDERS.md) — Admin-managed LLM providers
- [`LOAD-TESTING.md`](LOAD-TESTING.md) — Load testing & benchmarks (#296)
- [`MAINTENANCE.md`](MAINTENANCE.md) — Reclamation, disk backpressure, and stuck-task backstops
- [`MANAGE-TASKS-PROMPT-EDITS.md`](MANAGE-TASKS-PROMPT-EDITS.md) — Editing a scheduled task's prompt from chat: `manage_tasks` show, exact-text prompt edits applied to the stored prompt, and a card that shows the text
- [`MANIFEST-CONTRACT.md`](MANIFEST-CONTRACT.md) — Manifest contract: reading fleet's API facts from the OpenAPI spec
- [`MCP-BROKER-SCOPES.md`](MCP-BROKER-SCOPES.md) — MCP broker scoped sessions
- [`MCP-BUNDLE-ENV.md`](MCP-BUNDLE-ENV.md) — MCP bundle env contract: `${FLEET_WORKSPACE}`, the signed-in user's `${FLEET_USER_EMAIL}` (ADR-0087), `MCP_VARIANT_CLIENT`, `identity_env`, interactive critical-tool staging
- [`MCP-CATALOG-SMOKE.md`](MCP-CATALOG-SMOKE.md) — Weekly MCP catalog smoke — dead links and live handshakes for the built-in directory
- [`MCP-CATALOG-STATUS.md`](MCP-CATALOG-STATUS.md) — Hosted MCP connector status — the #1006 OAuth pack and the catalog audit
- [`MCP-CATALOG.md`](MCP-CATALOG.md) — The MCP connector directory — trust classes, built-in catalog, provenance
- [`MCP-CONCURRENCY.md`](MCP-CONCURRENCY.md) — MCP concurrency: overlapping HTTP calls, stdio servers taking four calls at once by default (`max_concurrent_calls`), concurrent scheduled binding, and connector processes kept warm between a conversation's turns (ADR-0131)
- [`MCP-OAUTH-DISCOVERY.md`](MCP-OAUTH-DISCOVERY.md) — MCP OAuth discovery — the chain, proxied issuers, tenant scoping, registration, refresh scopes
- [`MCP-RELOAD.md`](MCP-RELOAD.md) — MCP server hot-reload (#218)
- [`MCP-TESTING.md`](MCP-TESTING.md) — Testing MCP servers
- [`MEMORY.md`](MEMORY.md) — User memory: typed, provenanced, reviewable; the `fleet memory` admin CLI
- [`MIGRATIONS.md`](MIGRATIONS.md) — Database migrations
- [`MODEL-COST-INDICATORS.md`](MODEL-COST-INDICATORS.md) — Model credit-usage meter (four colour-coded pips) in both model pickers
- [`CREDITS.md`](CREDITS.md) — Credits: how the UI, emails and run messages label money (no `$`, no USD), and what stays in USD
- [`MODEL-DEFAULTS.md`](MODEL-DEFAULTS.md) — Gemini Helium as primary default (2026-12-19) with Gemini 4 Neon as advanced/fallback frontier tier (2026-11-30), operator model rollout across chats & recurring tasks, and the history of default swaps; plus the self-correcting refusal a lockdown conversation returns for a model its allow-list forbids
- [`MS365-MCP.md`](MS365-MCP.md) — Built-in Microsoft 365 OAuth and Graph MCP Surface (`internal/ms365mcp`)
- [`MULTIPLAYER-CHAT.md`](MULTIPLAYER-CHAT.md) — Multiplayer chat mode: collaborative team conversations with per-turn sender identity and optional default-on sharing
- [`RELEASE-ARTIFACTS.md`](RELEASE-ARTIFACTS.md) — Signed release artifacts: what each release publishes (binaries, GHCR images, SBOMs, provenance), how `fleet update` verifies, swaps and rolls back (undoing the failed release's migrations first, ADR-0123, and putting the client bundle back, ADR-0140), the operator files a box gets from the binary instead of a source checkout (ADR-0132), and how client bundles get their sandbox image (#2051, ADR-0100)
- [`NOTIFICATIONS.md`](NOTIFICATIONS.md) — Task notifications (email + webhook) & admin management, including the `blocked` status
- [`ONE-DATABASE.md`](ONE-DATABASE.md) — One persistence plane: both stores in one database (schemas `chat` and `sched`), configured by `DATABASE_URL` alone; the legacy two-database layout and `fleet db consolidate` were removed in phase 2 (#2049, ADR-0098)
- [`IDENTITY.md`](IDENTITY.md) — One identity table: `core.users`, role + `ops_scope`, the merge and its report, what changed for operators (#2049 M4, ADR-0105)
- [`OPEN-REMOTE-MCP.md`](OPEN-REMOTE-MCP.md) — Open-access remote MCP connections
- [`OPERATORS.md`](OPERATORS.md) — Operating fleet
- [`OPS-CENTER-LOG-TIMELINE.md`](OPS-CENTER-LOG-TIMELINE.md) — Operations Center log timeline — one readable step per tool call
- [`OPS-CONNECTOR-DEFAULTS.md`](OPS-CONNECTOR-DEFAULTS.md) — Operations connector defaults
- [`OUT-OF-ROSTER-TOOL-CALLS.md`](OUT-OF-ROSTER-TOOL-CALLS.md) — Calls to tools not in the tool list: deferred tools rerouted through `tool_call`, gated tools explained, counted per model (#1744)
- [`CHAT-ESCALATION.md`](CHAT-ESCALATION.md) — When chat offers the advanced model: the assistant's own suggestion, free end-of-turn struggle signals, the optional Jev frustration check, **Retry with**, and the per-user frustration counts on the admin Users page
- [`TASK-MODEL-TIER.md`](TASK-MODEL-TIER.md) — The task model tier: Operations Center tasks default to the advanced model (admin-settable), while chat keeps the fast default
- [`PINNED-MODELS.md`](PINNED-MODELS.md) — Pinned and relabelled picker models (`FLEET_PINNED_MODELS`): a display alias, not a secrecy boundary
- [`PII-REDACTION.md`](PII-REDACTION.md) — Optional PII redaction (#450); the
  Rampart ML engine was removed in
  [ADR-0063](adr/0063-remove-the-rampart-pii-engine.md)
- [`PR-STEWARDSHIP.md`](PR-STEWARDSHIP.md) — PR stewardship — the reference
- [`PRIME-AGENT-COMPARISON.md`](PRIME-AGENT-COMPARISON.md) — Prime Agent comparison — what fleet borrowed, and what it deliberately didn't
- [`PROJECTS.md`](PROJECTS.md) — Projects / Spaces: shared team workspaces
- [`PROMPT-CACHE-CONTRACT.md`](PROMPT-CACHE-CONTRACT.md) — Prompt-cache prefix-stability contract (#507), breakpoint placement per family (Gemini's marker dropped once the history outgrows it), and the opt-in live cache check with its 2026-10-14 results
- [`PROMPT-LIBRARY.md`](PROMPT-LIBRARY.md) — Hybrid prompt library
- [`EMAIL-TEMPLATES.md`](EMAIL-TEMPLATES.md) — Email templates library: a bundle's recurring emails shown as an example beside their enforced rules
- [`PROVIDER-AWARE-MODELS.md`](PROVIDER-AWARE-MODELS.md) — Active-provider model discovery, picker filtering, and unavailable-selection recovery
- [`PROVIDER-TRANSPORT-FEATURES.md`](PROVIDER-TRANSPORT-FEATURES.md) — OpenRouter `session_id` sticky routing (hashed `ConversationID`/`TaskID`), direct OpenAI Brotli/Gzip request compression, and `charm.land/fantasy v0.48.6` transport upgrades
- [`PROVIDERS.md`](PROVIDERS.md) — Multi-provider LLM configuration (#289)
- [`PUSH-NOTIFICATIONS.md`](PUSH-NOTIFICATIONS.md) — Browser push notifications (Web Push)
- [`RECURRENCE-END.md`](RECURRENCE-END.md) — Recurrence end conditions + horizon-based Upcoming projection
- [`RELIABILITY-REVIEW.md`](RELIABILITY-REVIEW.md) — Repository reliability review
- [`REMOTE-MCP-MULTI-LOGIN.md`](REMOTE-MCP-MULTI-LOGIN.md) — Multiple logins for hosted (official) MCP connections
- [`RESUME-AFTER-APPROVAL.md`](RESUME-AFTER-APPROVAL.md) — Resume after approval: a settled card of an opted-in tool starts one turn so the agent verifies and carries on (ADR-0083)
- [`RUN-LOG-HISTORY.md`](RUN-LOG-HISTORY.md) — Per-attempt run log history
- [`RUNTIME-DATE.md`](RUNTIME-DATE.md) — Runtime date window (#1026)
- [`SANDBOX-IMAGE-FRESHNESS.md`](SANDBOX-IMAGE-FRESHNESS.md) — Sandbox image freshness — the max-age rebuild backstop
- [`SANDBOX-PYTHON-STACK.md`](SANDBOX-PYTHON-STACK.md) — Generic Sandbox Python Stack: pre-installed permissive libraries, AI sandbox parity, and capability-grouped `run_python` discovery
- [`SANDBOX-RUNTIMES.md`](SANDBOX-RUNTIMES.md) — Sandbox OCI runtimes — runc · Kata · libkrun
- [`SANDBOX-START-TIMEOUT.md`](SANDBOX-START-TIMEOUT.md) — Sandbox start timeout & the keep-id image pre-warm (#1358)
- [`SCANNING.md`](SCANNING.md) — The scanning stack: who checks what, and what actually gates
- [`SCHEDULED-REFRESH-RELIABILITY.md`](SCHEDULED-REFRESH-RELIABILITY.md) — Scheduled refresh reliability: the answer the verifier judges, connector outages, blocked runs, staged-task cards, declared serialization keys
- [`SCHEDULED-SANDBOX-SCOPE.md`](SCHEDULED-SANDBOX-SCOPE.md) — A scheduled job's sandbox mounts only its own job directory, so its shells cannot read other jobs' or chats' files (#1897, ADR-0097)
- [`SCHEDULER-UX.md`](SCHEDULER-UX.md) — Scheduler UX 2.0 — upcoming runs + recurring context carry (#504)
- [`SELF-WAKE.md`](SELF-WAKE.md) — Self-wake: sleep / wake_on_event
- [`SERVER-STATS.md`](SERVER-STATS.md) — Admin server statistics
- [`SESSION-EPOCH.md`](SESSION-EPOCH.md) — Per-user session epoch (password reset ends outstanding sessions)
- [`SHARED-FILES.md`](SHARED-FILES.md) — Shared files: the cross-chat file library (admin uploads, and text files chats write with `shared_file_write`)
- [`SKILLS.md`](SKILLS.md) — Skills (#513, phase 1)
- [`STALE-CLIENTS.md`](STALE-CLIENTS.md) — Stale clients after a deploy: the update notice and the error pages
- [`STRUCTURED-OUTPUT.md`](STRUCTURED-OUTPUT.md) — Structured output contracts
- [`TASK-OWNERSHIP.md`](TASK-OWNERSHIP.md) — Task ownership, copy lineage and the create-time connector check
- [`TASK-PROMPT-CAP.md`](TASK-PROMPT-CAP.md) — Task prompt size cap (250,000 bytes)
- [`TASK-RECIPIENT-SUGGESTIONS.md`](TASK-RECIPIENT-SUGGESTIONS.md) — Remembered email recipients in the task form
- [`TASK-SCHEDULE-UX.md`](TASK-SCHEDULE-UX.md) — Create Task schedule controls
- [`TASK-SEARCH.md`](TASK-SEARCH.md) — Recent Tasks search (any-order words, tags, description, creator) and the one scheduled filter
- [`TASK-SERIALIZATION.md`](TASK-SERIALIZATION.md) — Task serialization — opaque `serialization_key` mutual exclusion (#709)
- [`TASK-TAGS.md`](TASK-TAGS.md) — Task tags on the board — chips, the tag filter, and the catalogue TTL
- [`TASK-TITLES.md`](TASK-TITLES.md) — Task titles
- [`TEAM-SHARING.md`](TEAM-SHARING.md) — Sharing work inside a project — team-shared chats and team learnings
- [`TELEMETRY.md`](TELEMETRY.md) — Structured, correlated logs and traces: the log format and ids, the redactor, spans through the loop, sandbox, broker and DB, OTLP over TLS, a local Collector setup (#2052, ADR-0102)
- [`TERMINAL-APPROVALS.md`](TERMINAL-APPROVALS.md) — Terminal chat and scheduled-task approvals
- [`TEST-DATABASES.md`](TEST-DATABASES.md) — Test databases — a cloned database per test, templates keyed by migration set, parallel DB suites (#2049 M2)
- [`TESTING-STRATEGY.md`](TESTING-STRATEGY.md) — Testing strategy — the layers, where a test goes, contracts
- [`TESTING.md`](TESTING.md) — Testing fleet
- [`TIMERS.md`](TIMERS.md) — `fleet timers install` — one-command setup for the scheduled-maintenance timers
- [`TOOL-DISCLOSURE.md`](TOOL-DISCLOSURE.md) — BM25 progressive tool disclosure
- [`TOOL-ORDERING.md`](TOOL-ORDERING.md) — Ordered parallel tool calls: reads in a step overlap, writes keep the model's order
- [`TOOL-OUTPUT-BOUNDARY.md`](TOOL-OUTPUT-BOUNDARY.md) — Bounded model-visible tool output
- [`TOOLS-PICKER.md`](TOOLS-PICKER.md) — Chat Tools picker: search, categories, connection statuses and the library
- [`TOOL-PANIC-CONTAINMENT.md`](TOOL-PANIC-CONTAINMENT.md) — Agent tool panic containment
- [`TOOL-TIMING.md`](TOOL-TIMING.md) — Per-call tool timing: start, duration, queue wait and inner tool on `tool.result` and in the tool-call audit ledger
- [`TOOL-OUTCOMES.md`](TOOL-OUTCOMES.md) — What a tool result means: why a staged approval or preview is not an error in the audit ledger, and what proves one
- [`XLSX-WORKBOOK.md`](XLSX-WORKBOOK.md) — `xlsx_workbook`: XML-aware edits that change one cell and leave every other byte alone
- [`TURN-JOURNAL.md`](TURN-JOURNAL.md) — Durable turn journal & commit-gated terminal success (#798)
- [`TURN-OUTCOME.md`](TURN-OUTCOME.md) — Turn outcome — a server-side answer the client reads instead of inferring (#1593)
- [`UNATTENDED-BUILTINS.md`](UNATTENDED-BUILTINS.md) — Built-in tools in unattended runs: `web_fetch`, `download_url`, `playwright_browser`, `connector_studio` and saved browser connectors follow the run's network posture (in chat too), `agent_policy.unattended_disabled_tools` (ADR-0094, ADR-0126, ADR-0127)
- [`UNIFIED-ADMIN-PERMISSION-UI.md`](UNIFIED-ADMIN-PERMISSION-UI.md) — Unified admin permission in the Users UI
- [`CENTRAL-AUTH-PROVISIONING.md`](CENTRAL-AUTH-PROVISIONING.md) — Signed Auth membership and Fleet role provisioning
- [`UPDATE-IDLE-GATE.md`](UPDATE-IDLE-GATE.md) — Update and service lifecycle idle gate
- [`UPLOADS-AND-STORAGE.md`](UPLOADS-AND-STORAGE.md) — Uploads & storage management
- [`UPLOAD-REUSE-AND-RETRY.md`](UPLOAD-REUSE-AND-RETRY.md) — Upload reuse and retry
- [`UPSTREAM-ROUTING-FLOOR.md`](UPSTREAM-ROUTING-FLOOR.md) — Upstream routing: precision floor + served-upstream attribution
- [`USAGE-ANALYTICS.md`](USAGE-ANALYTICS.md) — Usage analytics & budgets (#601)
- [`USER-GUIDES.md`](USER-GUIDES.md) — The user guides: /help and the `fleet-guide` skill
- [`USER-PERSONAS.md`](USER-PERSONAS.md) — Your own personas, the digital-twin builder (`persona_studio`) and persona patrols
- [`VERIFIER-FINAL-RESPONSE.md`](VERIFIER-FINAL-RESPONSE.md) — The end-of-run verifier sees the run's final response
- [`VERSIONING.md`](VERSIONING.md) — Versioning and releases
- [`WEB-UI-RULES.md`](WEB-UI-RULES.md) — Web UI rules from the November 2026 UI audit: line breaks, long values, form footers, sidebar focus, following the end of a chat, clickable table rows and cards
- [`WEBHOOK-SIGNING.md`](WEBHOOK-SIGNING.md) — Webhook signing (verifying fleet's outbound webhooks)
- [`WEBHOOKS.md`](WEBHOOKS.md) — Webhook-triggered conversations (#268)
- [`WORKSPACE-FILE-TOOLS.md`](WORKSPACE-FILE-TOOLS.md) — Workspace File Tools & Built-in Tool Hardening (`find_files`, `search_files`, `view_file` line ranges, and built-in tool fixes)

- [MCP workspace files](MCP-WORKSPACE-FILES.md) — send exact sandbox file chunks through annotated MCP binary arguments.
