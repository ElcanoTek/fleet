# The A2A protocol server

fleet can be called **as an agent** over the A2A (Agent2Agent) protocol
(#1279): an external agent — a Claude/LangGraph/Semantic Kernel/ADK stack,
another fleet, anything speaking A2A — discovers fleet through an Agent Card,
delegates work with `SendMessage`, streams progress, and collects results.
Everything lands on fleet's existing governed task seam: **A2A is a
protocol-shaped translation of the "one create seam in, one outcome out"
contract, not a new seam** (see `docs/BUILDING-ON-FLEET.md`), and no A2A
request ever reaches a model except through the same `agentcore.Run` pipeline
as any scheduled task.

## Spec pin

This implementation is written against **A2A v1.0.1** (Linux Foundation), and
the pin lives in one place: `internal/a2a.SpecVersion`. The normative source
is `specification/a2a.proto` at that tag — deliberately not the prose spec:
its §4 data-model tables are macro-generated (empty in the raw markdown) and
its migration guide (`whats-new-v1.md`) contains at least six confirmed
factual errors against the proto (event key names, pagination field names,
fields that were never added). Bumping the pin is a deliberate PR that
re-verifies every mapping in `internal/a2a` against the new proto.

Wire types come from the official Go SDK's pure-types packages
(`github.com/a2aproject/a2a-go/v2/a2a` + `errordetails`), which import only
the stdlib and `google/uuid`. The SDK's `a2asrv` server framework is **not**
used: its `AgentExecutor` is an execution loop, and fleet has exactly one
governed loop (ADR-0001). Measured cost of the dependency: one `go.mod`
require and three `go.sum` lines — module pruning keeps the SDK's
grpc/protobuf/cobra references out of the build and the lockfile entirely
(`go mod why github.com/spf13/cobra` → not needed by the main module).

## Enabling it

Off by default. Set `FLEET_A2A_ENABLED=1` and restart; until then both routes
answer `501 {"error":"a2a_disabled"}`. Optional operator policy:

| Env | Meaning |
| --- | --- |
| `FLEET_A2A_ENABLED` | Serve the A2A card + JSON-RPC endpoint (bool, default false, malformed value refuses boot) |
| `FLEET_A2A_PERSONA` | Bundle persona every A2A-created task runs with (empty = deployment default) |
| `FLEET_A2A_MODEL` | Model every A2A-created task runs with (empty = deployment default) |
| `FLEET_MCP_OAUTH_ENCRYPTION_KEY` | The store cipher (docs/NOTIFICATIONS.md); required for push notifications — caller webhook secrets are sealed at rest, so without it the card declares `pushNotifications: false` and the push methods answer `-32003` |
| `FLEET_A2A_PUSH_ALLOW_PRIVATE` | Relax the push SSRF dial guard so loopback/private webhook receivers work (bool, default false) — for dev and TCK conformance runs only; redirects stay refused |
| `FLEET_A2A_UNARY_WAIT_SECONDS` | How long a blocking unary `SendMessage` (the spec default) waits for the task outcome before answering with the freshest snapshot (int seconds, min 1, default 1800) |
| `FLEET_A2A_MAX_DELEGATION_DEPTH` | Fleet-to-fleet recursion ceiling (int, min 1, default 3): the inbound server refuses a `SendMessage` whose `X-Fleet-A2A-Depth` exceeds it, and the outbound peer tools refuse to delegate from a run already at it — see [Outbound delegation](#outbound-delegation-fleet-as-an-a2a-client) |
| `FLEET_A2A_CLIENT_ALLOW_PRIVATE` | Relax the outbound peer tools' SSRF dial guard so loopback/private peers work (bool, default false) — dev and test rigs only; redirects stay refused |

Persona, model, ceilings, connectors: **operator policy, never caller
choice** — the same posture as webhook triggers (`docs/EVENT-TRIGGERS.md`).
An A2A caller sends messages, not configuration.

Set `FLEET_PUBLIC_BASE_URL` so the Agent Card's endpoint URL and artifact
file URLs are absolute; without it they are server-relative (fine when
callers reach the orchestrator at the same origin they fetched the card from).

## Surfaces

- `GET /.well-known/agent-card.json` — the discovery document. Public by
  construction (capabilities + endpoint URL + branding name; no secrets),
  spec-fixed path, unversioned forever (never Deprecation-tagged), served
  with `ETag`/`Cache-Control`.
- `POST /a2a` (canonically `/v1/a2a`) — the JSON-RPC 2.0 binding. Streaming
  methods answer `text/event-stream` where every `data:` line is a complete
  JSON-RPC envelope reusing the request id. The trailing-slash form
  (`/v1/a2a/`) is accepted too: httpx-based clients (the official TCK
  included) resolve the card's interface URL as a base and POST to
  `<url>/`, and exact-match routing 404'd them until the first TCK run
  caught it.

Requests must carry `A2A-Version: 1.0`. Spec §3.6.2 is implemented
literally: an absent header means protocol 0.3 and is refused with
`-32009 VersionNotSupportedError` naming the fix. Strict by design — an
integration that breaks here would have broken subtly later.

### Authentication

Exactly what the card declares: a fleet API key in `X-API-Key` — typed keys
(`fleet sched apikey create <name> --type task`; `fleet_task_…` creates and reads its own work,
`fleet_readonly_…` reads) or the bootstrap admin key. Credential failures are
transport-layer 401/403; everything after auth is a JSON-RPC envelope. There
is deliberately no cookie or bearer path on `/a2a`, which is what makes its
CSRF exemption sound (`internal/sched/handlers/middleware.go`).

Authorization is per JSON-RPC method **inside** the dispatcher — the
HTTP-verb key scoping used on REST routes can't see which method a JSON-RPC
body carries (a readonly key must be able to `GetTask` through a POST).

### Method map — every row an existing seam

| A2A method | fleet seam |
| --- | --- |
| `SendMessage` | the shared create pipeline behind `POST /tasks` (`createTaskGoverned`: validate → run_if gate → budget gate → attribution → priority cap → persist); with `message.taskId`, the resume seam (`ResumeTask`; its HTTP route, `POST /tasks/{id}/resume`, was removed by ADR-0111). Unary calls honor `configuration.returnImmediately`: `true` answers with the just-created (or just-resumed) task; `false` — the spec default — **blocks**, polling the row until the task reaches a terminal or interrupted state (or the caller disconnects, or the 30-minute wait budget ends — then the freshest snapshot is returned) |
| `SendStreamingMessage` | the same, then the task-row watcher (below) |
| `GetTask` | `GET /tasks/{id}` semantics, ADR-0043 creator-scoped |
| `ListTasks` | `GET /tasks` with the same SQL-side visibility filter; cursor pagination (`pageToken`), `nextPageToken` always present (`""` at the end) |
| `CancelTask` | `storage.StopTask`, the stop every caller uses: the row's cancel + the live-run interrupt (#508); idempotent on an already-cancelled task, `-32002` on other terminal states |
| `SubscribeToTask` | the task-row watcher; `-32004` if the task is already terminal (the result is `GetTask`'s to serve) |
| push-config methods | `a2a_push_configs` storage (migration 066) — sealed caller secrets, client-supplied ids honored; `-32003` while the store cipher is unset |
| `GetExtendedAgentCard` | the authenticated card: the public card plus the operator-pinned persona/model policy and richer skill examples (auth is the 401-before-dispatch; declared-but-unconfigured answers `-32007`) |

Unknown/invisible tasks answer `-32001 TaskNotFound` — never 403 — so task
existence doesn't leak across keys (A2A §3.3.2 and ADR-0043 agree here).

### Push notifications

Registering a `TaskPushNotificationConfig` (the four CRUD methods, or inline
on `SendMessage` via `configuration.taskPushNotificationConfig`) subscribes a
webhook to the task's caller-visible state changes. Semantics, all
deliberate:

- **The push is a doorbell, not a data channel** — the spec's own async
  guidance is that receivers re-fetch via `GetTask` on notification. Each
  delivery POSTs one `StreamResponse`-wrapped `statusUpdate`
  (`Content-Type: application/a2a+json`), with the config's `authentication`
  rendered VERBATIM as `Authorization: {scheme} {credentials}` and the
  `token` carried in both de-facto header spellings
  (`X-A2A-Notification-Token` and `A2A-Notification-Token`).
- **The task row is the event source**, scanned once a second — the same
  source the SSE streams poll. A registration announces the task's current
  state first, then each observed transition. Sub-second flaps collapse into
  the net change; duplicates can occur around a crash. Both are spec-legal
  ("duplicate deliveries may occur"; at-least-once ATTEMPT is the only MUST).
- **One attempt, no retry** (spec: retry is a MAY). A dead receiver misses a
  doorbell ring, not the state — `GetTask` always has the truth.
- **Deliveries run four at a time** within a scan, and a scan stops starting
  new ones after 20 s (in-flight ones finish under the 10 s per-POST
  timeout; the rest go first on the next scan), so one slow receiver cannot
  hold up everyone else's notifications.
- **Caller secrets are sealed at rest** (`internal/secretbox`, AAD-bound to
  the config row) under the store cipher; without
  `FLEET_MCP_OAUTH_ENCRYPTION_KEY` the capability is off, fail-closed. A
  config whose secrets no longer unseal (the key changed) is skipped with a
  log line naming its task and config id, and marked so it is not retried
  until the task's next state change; the caller re-registers the config
  (same id) to reseal it under the current key. Other configs keep
  delivering.
- **SSRF posture**: webhook URLs are CALLER-supplied, so delivery dials
  through the resolved-IP guard (loopback/private/link-local refused, every
  redirect refused). `FLEET_A2A_PUSH_ALLOW_PRIVATE=1` relaxes the dial guard
  for dev/TCK runs against localhost receivers — never production.
- Configs are creatable on terminal tasks, persist until task deletion or
  explicit delete (`ON DELETE CASCADE`), and a repeated create for the same
  client id is an update. A task holds at most 10 configs: creating an 11th
  (new id) answers `-32602` invalid params until one is deleted. Reads/writes require the task's creator or an
  admin credential: a config carries its creator's token and credentials, so
  `view_all_logs`, which reads the task, does not reach its configs.
  Pagination params on List are accepted and ignored (spec MAY — the
  reference implementation does the same).
- The dispatcher also accepts the official TCK's snake_case param spellings
  (`task_id`, `page_size`, …) alongside the spec's camelCase — the TCK sends
  snake_case despite the spec's own §5.5.
Every A2A error carries the spec-required `google.rpc.ErrorInfo` detail
(`error.data` is an array of `@type`-tagged objects; `domain:
"a2a-protocol.org"`).

Answering a task's question needs the task's creator or an admin credential,
like the push-config methods: the answer steers a run that runs as the task's
owner. Cancelling needs the creator or `cancel_task` on a task the key can
read.

**An API key may cancel (and answer) a task it created**, without
`cancel_task`. On A2A, the caller that created the task is exactly the
credential the card tells integrators to use, and a cancel method that
credential could never pass would be dead on arrival (ADR-0051). The REST
surface applies the same rule: `DELETE /tasks/{id}` (cancel) accepts the key
that created the task, or `cancel_task` on a task the key can read, and
`DELETE /tasks/{id}/permanent` accepts only the task's creator or an admin. A
key holding `view_all_logs` and `cancel_task` can cancel any task it can read,
but only the creator or an admin can permanently delete it.

### State mapping

| fleet status | A2A `TaskState` |
| --- | --- |
| `pending` / `scheduled` / `leased` | `TASK_STATE_SUBMITTED` |
| `running` | `TASK_STATE_WORKING` |
| `paused_awaiting_wake` | `TASK_STATE_WORKING` (A2A has no "sleeping"; the caller needs to do nothing) |
| `paused_awaiting_input` | `TASK_STATE_INPUT_REQUIRED` — `status.message` carries the question; answer by `SendMessage` with the same `taskId`. No run enters this state since ADR-0111 removed the `ask` tool; a task paused before then still reports it |

contextId rules (spec §3.4): fleet's contexts are 1:1 with tasks
(`contextId == taskId` by construction), so a client-provided `contextId` on
a NEW message is rejected with `-32602` (§3.4.1: an unacceptable context MUST
be rejected, never silently replaced with a generated one), a follow-up's
`contextId` is accepted exactly when it matches the task's own (mismatches
error, §3.4.3), and an omitted `contextId` on a follow-up is inferred from
the task.
| `success` | `TASK_STATE_COMPLETED` |
| `error` / `dead_lettered` | `TASK_STATE_FAILED` (retry exhaustion is an implementation detail) |
| `cancelled` | `TASK_STATE_CANCELED` — `status.message` carries the stop attribution |

Exhaustive by test: `internal/a2a/mapping_test.go` ranges
`models.AllTaskStatuses`, so a new fleet status cannot silently map to
nothing. `TASK_STATE_REJECTED` is never stored (fleet refuses at admission,
before a row exists) and `TASK_STATE_AUTH_REQUIRED` has no fleet equivalent —
a `ListTasks` filter on either legitimately matches nothing.

### Results and artifacts

A terminal task renders its outputs as A2A artifacts: `result` (the free-form
answer, text part), `output` (the schema-validated `output_json`, data part),
and one artifact per published workspace file — a **URL part pointing at the
authenticated workspace endpoint** (`/v1/tasks/{id}/workspace/…`), fetched
with the same `X-API-Key`. Artifact URLs are not bearer capabilities. Task
`history` is deliberately empty: fleet transcripts are tool-call run logs,
not A2A `Message`s, and pretending otherwise would misrepresent them.

### Streaming

A task-lifecycle stream opens with the `Task` snapshot, emits a
`statusUpdate` per state transition (plus `artifactUpdate`s at terminal), and
**closes when the task reaches a terminal state — closure is the completion
signal** (v1.0 removed the `final` flag). The event source is the task ROW,
polled once a second — not the in-memory run-log buffer. That is a deliberate
trade: the buffer would only shave sub-second latency off transitions that
are seconds apart, at the cost of merging two event sources, and it evicts
after two minutes while the row never lies. Consequence worth knowing: a
dropped connection loses nothing — `SubscribeToTask` re-reads the row — and
there is no `Last-Event-ID` protocol (the A2A spec has none either).

Because every stream is a standing once-per-second Postgres poller, two
bounds apply (and lean on exactly that lossless-reconnect property): at most
**64 concurrent A2A streams** per process, of which one API key may hold at
most **8** at a time (a `SendStreamingMessage` or `SubscribeToTask` past
either is refused with an ordinary JSON-RPC error naming the limit, before any
SSE bytes and before a task is created or resumed, so a refused streaming
send changes nothing; the admin key is not held to the per-key limit), and a
**30-minute per-stream lifetime**, after which the server closes the
connection without a terminal `statusUpdate` — indistinguishable from any
dropped connection, so a client that still cares resubscribes and misses
nothing. A blocking unary `SendMessage` (previous section) is bounded the
same 30 minutes but does not count against the stream ceiling: it is tied to
one just-created task, so the create rate limit already bounds it.

## Honest scope

- **JSON-RPC + SSE only.** The gRPC and HTTP+JSON bindings are not
  implemented; the card says so by declaring a single `supportedInterfaces`
  entry. Per spec §5.2 that is a complete, legal declaration.
- **Push deliveries are statusUpdate-only, single-attempt, 1s-granular** —
  see the Push notifications section; `artifactUpdate`/`message` push events
  and retry/backoff are deferred until a real integrator needs them.
- **The extended card's extra detail is deliberately modest** — the pinned
  persona/model policy and skill examples; per-key differentiated cards are a
  spec MAY left unimplemented.
- **Text parts only inbound.** `raw`/`url`/`data` parts answer `-32005`; the
  card declares `defaultInputModes: ["text/plain"]`. File intake exists on
  the REST seam (`POST /upload` + `files`), not on A2A yet.
- **The stream carries status + terminal artifacts**, not incremental agent
  text or tool events.
- **Callers cannot choose personas/models/ceilings** — operator env pins them.
- **`paused_awaiting_wake` reports as `WORKING`** (no better honest option in
  the A2A vocabulary).
- **`statusTimestampAfter` (ListTasks) is refused** (`-32602`) rather than
  silently ignored — and so is a non-empty `tenant` on **every** method that
  carries the field (this deployment declares no tenant), for the same
  reason.
- **A blocking unary `SendMessage` wait is bounded at 30 minutes.** The spec
  says wait for the outcome; a server cannot hold a connection forever, so
  past the budget the freshest snapshot is returned — the same shape a
  `returnImmediately` caller accepts. Long delegations should stream or poll.
- **Task history is empty** (see above).
- **Spec-literal `A2A-Version` handling** — absent ⇒ 0.3 ⇒ `-32009`.
- **Fleet as an A2A *client*** — delegating outward — shipped as the
  `a2a_peers` tools (#1368); see [Outbound delegation](#outbound-delegation-fleet-as-an-a2a-client)
  for its own honest-scope list (no card fetch, no artifact download, no
  live progress tee).
- This is also **not an MCP server**: fleet exposing its tools over MCP
  remains a separate (non-)feature.

## Outbound delegation (fleet as an A2A client)

Fleet agents can delegate work **to** remote A2A agents — another fleet, or any
A2A v1.0 server — through peers a client-config bundle declares (#1368, the
#1279 Phase 3; the invariants are [ADR-0056](adr/0056-a2a-outbound-delegation.md)):

```yaml
a2a_peers:
  - name: helpdesk                      # ^[a-z0-9_]{1,32}$
    rpc_url: "https://support.example.com/v1/a2a"
    description: "The helpdesk agent: password resets, access requests."
    headers:
      X-API-Key: "${HELPDESK_A2A_KEY}"  # resolved host-side at call time
    critical: true
```

**Shape.** Peers register onto the credentialed MCP client as one synthetic
server (`_a2a`) exactly like inline `http_tools` (`_http`), so the tools ride
the same host-side seam every MCP tool does — policy gate, output redaction
and guardrail screening, critical-tool gate, output cap, the broker's
child-side authorization. No new governance path, no new loop: the agent calls
a tool, the tool speaks A2A. Each peer contributes four tools, addressed as
`mcp__a2a_<peer>_…`:

| Tool | What it does |
| --- | --- |
| `<peer>_send` | Creates a task on the peer (`SendMessage`, `returnImmediately: true`) and returns the remote task id and initial state **without waiting**. With `task_id`, answers a question a remote task asked (`INPUT_REQUIRED`). |
| `<peer>_status` | `GetTask` snapshot: state, status message, artifacts. |
| `<peer>_wait` | Subscribes to the peer's event stream (`SubscribeToTask`, SSE) and returns on the next status change, a terminal state, or `wait_seconds` (1–120, default 60). An artifact event does not end the wait by itself: the client keeps reading for a one-second settle grace, because servers emit a finished task's artifacts and then its terminal status back to back — so one wait returns the completed task with its artifacts. Bounded by construction; the model calls it again while the task runs. |
| `<peer>_cancel` | `CancelTask`; returns the resulting state. |

No tool call ever blocks on a remote run, and the calling run's own
iteration and cost ceilings keep governing. **The remote side's cost is
invisible to fleet by construction** — the per-peer `critical: true` flag is
the control: `<peer>_send` and `<peer>_cancel` then join the critical-tool
gate (an approval card in chat, `confirm_audit` accounting when scheduled);
`_status`/`_wait` are reads and stay free.

**Peers are operator policy, never model choice** — the bundle names them,
the same posture as `mcp_servers`. The bundle-authored `description` is the
ONLY text about a peer the model ever sees: fleet does **not** fetch a remote
agent card into the tool roster or system prompt, because card text is
authored by the remote party and would be a prompt-injection channel into
every run that lists the peer.

**What comes back is untrusted external content**, the `web_fetch` trust
class: every rendered result opens with a banner saying so, text parts are
inlined under a byte cap, and file parts are described (name, media type,
URI) but **never downloaded**.

**Outbound posture.** Peer credentials are `${ENV_VAR}` header references
resolved from the host process env at call time — never in the sandbox, the
model context, results, or logs (the `http_tools` boundary). Every connection
goes through `netguard`'s resolve-then-dial SSRF guard and refuses redirects
unconditionally; every body is read through a hard byte cap. A streaming
client without a whole-request timeout carries the SSE wait (a global timeout
would cut the stream mid-read); its deadline is the tool call's own.
`FLEET_A2A_CLIENT_ALLOW_PRIVATE` relaxes only the dial guard, for dev/test
rigs against loopback peers.

**Recursion guard (fleet → fleet).** An outbound send carries
`X-Fleet-A2A-Depth: <own depth + 1>`; the inbound server refuses values past
`FLEET_A2A_MAX_DELEGATION_DEPTH` (default 3) with `-32600` naming the knob and
stamps the accepted depth on the task it creates (`a2a_delegation_depth`,
immutable provenance); the outbound tools refuse locally with
`A2A_DELEGATION_DEPTH_EXCEEDED` when the calling run is already at the
ceiling. The depth travels with the task row and the broker scope policy,
never with model-controlled input, and a follow-up task spawned locally with
`create_task` **inherits** its parent's depth, so a run at the ceiling cannot
restart the chain by delegating through a child. It is **cooperative**: a
non-fleet peer drops the header and its chain restarts at depth one on the far
side — this guards fleets looping through one another, not an adversarial
peer.

**Honest scope (outbound).**

- No remote agent-card fetch or discovery; peers are pinned by `rpc_url`.
- No remote artifact download into the workspace (see ADR-0056 for why);
  file parts are references.
- No live tee of remote progress into the calling task's run log; SSE lives
  only inside the bounded `_wait`.
- No client-side push-notification registration and no `ListTasks` tool.
- Chat and scheduled runs both get the tools (they ride the shared MCP
  client); there is no per-surface gate beyond persona `tool_permissions`.
- Peers are boot-pinned like `http_tools`: a hot reload (`fleet mcp reload`,
  SIGHUP) leaves the synthetic `_a2a` server untouched and does not pick up
  manifest changes to `a2a_peers` — restart for those (docs/MCP-RELOAD.md).

## Conformance testing

The blocking gate is the Go test suite: golden-shape envelope tests and the
mapping exhaustiveness guard (`internal/a2a`, `internal/sched/handlers/a2a_test.go`),
plus the OpenAPI route-parity, CSRF-coverage, and knob-registry drift tests
that lock the mounting.

The official Python TCK (`a2aproject/a2a-tck`) runs locally against a live
server via `scripts/a2a-tck.sh` (uv + a pinned TCK commit;
`--transport jsonrpc --level must`), through **`scripts/a2a-tck-shim`** — a
loopback reverse proxy the rig needs for two TCK assumptions fleet does not
share: the TCK sends no credentials (the shim injects the X-API-Key), and it
drives SUT task scenarios via `messageId` prefixes (`tck-complete-task-*`
must genuinely complete, `tck-input-required-*` must park awaiting input) —
a convention written for a2a-native servers whose executors see the Message
object. Fleet's adapter deliberately gives the model only the message text,
so the shim appends the matching `[[scenario:…]]` marker to the text and
`cmd/fake-llm`'s `tck-complete`/`tck-ask`/`tck-artifact-*` scenarios do the
rest (a real `confirm_audit` clears the scheduled finish gate; a real bash +
`publish_artifact` produces the file the artifact tests inspect). All of that
is harness territory — the engine special-cases nothing. The `tck-ask`
scenario calls the `ask` tool, which ADR-0111 removed, so nothing parks the
task and the `tck-input-required-*` scenarios no longer reach the
input-required state.

Timing matters: the TCK inspects the **blocking send's own response**, never a
re-fetch, so a scenario run must finish inside `FLEET_A2A_UNARY_WAIT_SECONDS`
(25 in the rig — under the TCK client's 30s read timeout). Dispatch latency is
no longer part of that budget: a send or follow-up answer **kicks the worker
pool's claim loop** (`runner.Pool.Kick`, wired through the handlers'
`SetTaskKicker` seam), so the task starts immediately instead of waiting for
the next poll tick. The rig still sets `FLEET_SCHED_TICK_SECONDS=2` as
belt-and-braces — the kick is advisory (a dropped kick means the poll tick
picks the task up), and a short tick keeps any non-kicked path off the
critical 25s window.

It is not a CI job: it needs a Python toolchain and a booted rig, and its own
spec pin (v1.0.0) trails the one this implementation uses. Run it before
releases that touch the A2A surface and attach `reports/compatibility.json`
to the PR.

Known not-green-by-construction TCK items, so a future run's failures can be
told apart from regressions:

- **CORE-SEND-003, CORE-MULTI-002a** — upstream TCK bugs (reports pending):
  their requirement specs lack an `expected_error` binding, so the
  spec-mandated error response fleet returns is scored "Operation failed".
- **`tck-artifact-data`** — wants a DataPart artifact; fleet's A2A artifacts
  are the run's real deliverables (files + result text) and no honest
  scheduled run produces a bare structured-data artifact today. Skipping the
  scenario means the test fails rather than fabricating engine output.
- **Message-response test** — fleet always answers `SendMessage` with a Task
  (every A2A call is a governed run; spec-legal — Task-or-Message is the
  server's choice), so a test demanding a bare Message reply fails.
- **Two raw-httpx probes** (extensions header echo, wrong-content-type
  rejection) use a hardcoded 5s client timeout that a blocking unary send
  legitimately exceeds.

## Not a reopening of #183/#290

Those asked for durable shared state *between* fleet agents and were closed
out of scope. This is the opposite shape: one external caller in → one
governed, isolated run → one outcome out. No inter-task state, no channels,
no change to run isolation (ADR-0051).
