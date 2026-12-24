# The fleet agent runtime

fleet runs **one** native agent loop, in the fleet process. Model-authored local
execution — `bash`, `run_python`, and file I/O — runs inside a rootless-Podman
sandbox. MCP and the explicitly inventoried native broker/control-plane tools
execute fixed host code so their credentials remain **host-side** and never
enter the sandbox. There is no flavor picker and no external-agent
delegation: the loop, the sandbox, and the credential broker are the whole story.

This guide documents the runtime mechanics an operator needs: the per-turn
sandbox seal, the cost/token ceilings, context-window compaction, the per-task
MCP credential allowlist, the scheduled end-of-run verifier, and git-worktree
isolation for scheduled tasks.

---

## The per-turn execution sandbox

Every `bash` / `run_python` call — and every `view_file` / `write_file` /
`edit_file` call, via the sandbox FileOp seam (#784, `Sandbox.RunFileOp`) —
runs inside an ephemeral rootless-Podman container over a persistent
per-conversation workspace. The file tools do host-side path validation as
defense-in-depth input, then execute the actual read/write/edit **in** the
sandbox (a one-shot `podman exec python3`), so they inherit the same runtime,
seccomp, caps, cgroups, disk/PID limits, and lockdown network posture as bash;
the helper is confined to the narrow conversation/worktree root with
descriptor-relative no-follow traversal, and cancellation kills + retires the
container before returning. A retired container is never reused, but it no
longer costs the rest of the run: the next sandbox call of that turn or
scheduled run starts a fresh container the way the first one was started
(same image, mounts, network posture, limits and mount checks), bound to the
same workspace. Files in the workspace survive; the Python kernel's variables
and anything written outside the workspace do not. One run replaces its
container at most three times, failed attempts included, and when a replacement cannot be started or
checked the calls fail as they did before. A `run_python` kernel that dies
under its cell (most often the memory limit's OOM kill) is not a retirement at
all: the cell fails at once with a message saying so, the container stays,
and the next cell starts a fresh kernel. With no sandbox they fail closed
(no host fallback).
The agent loop itself runs in the fleet process, but it holds no privileged
local executor: local data-plane calls are handed to the sandbox under full host
policy (cost ceilings, repeat detection, critical-tool approval staging, the
email send gate, …), and fleet
records the real, executed tool calls as the audit trail, not a self-report. A
small set of native tools are deliberately host-side control-plane/broker
operations (host network fetch, brokered credentials, governed datastore
writes) — enumerated in
[ADR-0036](adr/0036-sandboxed-file-tools-and-host-io-exceptions.md).

**MCP credentials never enter the sandbox or model context.** MCP tools are
advertised to the model, but every `mcp_*` call is executed by fixed host-side
code against a credentialed client. The `mcpbroker` package and `fleet
mcp-broker` subprocess implement the intended out-of-process boundary, including
value-free, incident-correlated responses when broker call or discovery code
panics. Its internal [scoped-session protocol](MCP-BROKER-SCOPES.md) can also
open a per-run client from non-secret account/task/workspace identifiers and
route calls through an opaque scope ID, which is required before scheduled runs
with different account selections can share the subprocess safely. The child
backend owns those scoped clients and reaps them on close. Production starts
`fleet mcp-broker` before serving, verifies it with liveness and public
catalog/account discovery, and then removes connector env keys plus resolved MCP
and inline-HTTP definitions from the parent. Config hot-reload permanently
excludes those names, including account-suffixed variants, so it cannot
rehydrate them from the env file. If a connector tries to reuse an env name the
parent still needs (a provider/webhook secret, Fleet runtime setting, or core
process variable), startup fails instead of silently breaking either owner.

Every interactive turn and scheduled task opens a child-owned scope and closes
it with a fresh bounded context. Manager discovery, picker metadata, account
names, approvals, and scheduled empty-selection/workspace decisions consume
only public broker results. MCP hot-reload is also child-owned: the parent sends
no resolved definitions and publishes the returned public view atomically for
future runs. Connector env values are a boot snapshot; rotate or add one by
restarting Fleet. Go cannot guarantee cryptographic zeroization of immutable
strings that existed during boot, so “scrub” here means environment removal and
dropping/overwriting reachable runtime definitions, not a claim about forensic
recovery from old heap pages.

Per-user remote hosted MCP overlays use the same child-owned scope boundary.
The parent sends identity and public selection names; the child decrypts or
refreshes credentials and builds the short-lived SSRF-guarded client (ADR-0040).
Explicit OAuth/connectors HTTP control-plane endpoints remain parent-side and
are not model-callable.

### Lockdown / network-sealed sandboxes

Lockdown bounds *tool execution*, not the model call. A lockdown turn hands the
agent a **no-network** (`--network=none`) per-turn sandbox, so the tool calls
cannot reach the network while the model loop continues normally. Scheduled
runs default to this sealed posture — see below.

### Hypervisor-isolated runtimes (Kata / libkrun, #217)

By default the per-turn container runs under Podman's shared-kernel OCI runtime
(`crun`/`runc`). A deployment handling untrusted prompts or sensitive data can
raise the isolation posture so that **every sandbox container is a dedicated KVM
VM** by setting the bundle manifest's `sandbox.runtime` (or
`FLEET_SANDBOX_RUNTIME`) to `kata` or `libkrun` — an escape then requires a
hypervisor CVE, not just a container-escape. The VM boundary has exactly the
granularity of the container it replaces: one per interactive turn, one per
scheduled run, one per conversation in persistent-REPL mode — every tool call in
that turn shares it. fleet emits the value as `podman run --runtime=<value>`,
**fail-closed preflights** `/dev/kvm` + the runtime binary at boot (a missing
KVM aborts startup rather than degrading to a shared-kernel container), and adds
the Kata guest-memory overhead so the `--memory` cap still reflects usable guest
RAM. Everything else — credentials staying host-side, seccomp, dropped caps,
network sealing, per-task limits — is unchanged. See
[`SANDBOX-RUNTIMES.md`](SANDBOX-RUNTIMES.md) and
[ADR-0010](adr/0010-microvm-sandbox-runtimes.md).

### `run_python` kernel lifetime (per-turn vs persistent, #213)

`run_python` executes in a long-lived IPython kernel inside the sandbox, so
multiple calls **within one turn** already share state. What `FLEET_PYTHON_REPL_MODE`
controls is whether that kernel survives **between turns**:

- **`per-turn` (default):** the kernel dies with the per-turn sandbox at turn
  end. Variables/imports do **not** carry into the next turn — write to the
  workspace to persist anything. Unchanged legacy behaviour.
- **`persistent`:** one sandbox + kernel is kept alive **per conversation**
  (keyed by conversation ID) and reused across that conversation's turns, so a
  `DataFrame` built in turn 1 is still in scope in turn 3 with no re-read. It is
  **never shared across conversations** — that is the real isolation invariant
  (see [ADR-0008](adr/0008-persistent-python-repl-per-conversation.md)). Lockdown
  turns and scheduled runs always stay per-turn. Pass `reset_kernel=true` to wipe
  a persistent kernel back to a clean slate mid-conversation.

A persistent sandbox is reclaimed on conversation delete, on process shutdown,
and by an idle reaper (`FLEET_PYTHON_REPL_IDLE_TTL`, default **7200s**).
`FLEET_PYTHON_REPL_MAX` (default **64**, lowered on the Podman backend to what
two thirds of host RAM can hold; `0` disables it) bounds how many are kept: each time a persistent sandbox is created, least-recently-used **idle**
sessions are evicted until the count is back under the cap. It is a soft cap —
checked only on that create path, and never against a session with a turn in
flight — so the live count can exceed it and stay there until the next create or
the idle reaper reclaims the excess. Size host memory with that overshoot in
mind. Each one carries the same cgroup memory/CPU/PID/disk caps as a per-turn
sandbox.

Process shutdown is a hard lifecycle boundary for both modes. Once `Pool.Close`
marks the sandbox pool closed, new per-turn, persistent, lockdown, and
allowlisted takes fail with `ErrClosed`; a cold start already in progress is
reaped if it finishes after that boundary. The pool is marked closed before its
host-side egress proxy is stopped, so no allowlisted container can be returned
with a proxy that was already shut down. This is fail-closed resource lifecycle
behavior, not a host execution fallback.

Independent of mode, `FLEET_PYTHON_CELL_TIMEOUT` (default **0** = disabled) is a
host-operator ceiling on a single cell; the effective per-cell timeout is
`min(the call's timeout_seconds, this)`.

**Inline figures.** When the kernel emits an `image/png` (e.g. `plt.show()` /
`display(fig)`), the bridge writes it to a `figures/` subdir of the conversation
workspace under a server-generated filename and returns only the small relative
path in the result's `image_files`. The chat UI renders it inline via the same
authenticated workspace-file proxy that serves `![](chart.png)` — so the agent
needs no `plt.savefig()`, and the (large) base64 bytes never enter the model's
tool result. Bounded to 20 figures / 10 MiB each per cell.

---

## Cost and token ceilings

Each turn runs against configurable per-task cost and token **ceilings**, an
iteration cap, and a per-turn timeout. They are enforced, not advisory: a model
that won't stop calling tools is stopped by the ceiling. Usage and cost are
accumulated as the agent works and checked against the spec ceilings in-loop, so
a runaway loop costs a capped turn, not an open-ended invoice. The observer
events persist as a per-turn audit trail answering "what did this agent do, and
what did it cost?".

A ceiling stop is a clean abort of the run, but **not** a completed task. An
interactive turn renders it as "budget reached" with the partial transcript; a
**scheduled** run terminates as a **failure with class `cost_ceiling`** (#1105)
— failure notification, no email reply-back, partial transcript preserved —
non-retryable by default (a re-run would just burn the budget again) unless the
task's retry policy opts `cost_ceiling` into `retry_on`. It previously fell
through to *success*, skipping the finish gates entirely.

**Budget wind-down (#990).** The hard stop gets a soft leading edge, borrowed
from Prime Agent's goal budget wind-down: once a run's spend crosses
`FLEET_BUDGET_WINDDOWN_FRACTION` (default **0.8**, clamped to `(0,1]`)
of a configured cost or token ceiling, every
subsequent provider call carries a **request-local** `BUDGET WIND-DOWN`
notice — stop starting substantive work, wrap up with progress made, remaining
work, blockers, and a concrete next step. Request-local means it is appended
at the `PrepareStep` boundary and never enters the persisted history, the
carried round transcript, or compaction input. A one-shot
`fleet.budget_winddown` SSE event marks the crossing. Unlimited (zero)
ceilings never wind down, and setting the fraction to `1` disables the notice
in practice (the hard ceiling fires first). The point: a run that would
otherwise be cut off mid-thought at the ceiling gets a budgeted chance to
finish cleanly and report a useful partial result.

**Chat spend checkpoint.** The wind-down starts at 80% of the ceiling, which on
the default 50-credit ceiling lets one chat question spend 40 credits unasked.
So the first provider call after a chat turn's spend crosses
`FLEET_CHAT_TURN_CHECKPOINT_USD` (default **5**, `0` disables) carries one
request-local `SPEND CHECKPOINT` notice: stop exploring, summarize the findings
so far, say what is open, and ask the user whether to continue. Their reply is a
new turn with its own checkpoint. A one-shot `fleet.spend_checkpoint` SSE event
marks it (the web client does not render it). Three limits to know:

- It is **soft**. It is delivered to one completed call and never repeated, so a
  model that ignores it runs on to the wind-down and the ceiling. A call that
  failed before reporting usage did not deliver it, and its retry carries it.
- It applies only to a turn **a person sent** (`TurnInput.Attended`, set by the
  HTTP layer: a typed or queued message, or a card they submitted). Patrols and
  timers, webhook turns, approval resumes, administrator messages, cards the
  countdown auto-submitted, and scheduled tasks never get it, because nobody is
  there to answer; the wind-down and ceiling govern them as before.
- It yields to the wind-down notice when a low ceiling puts that first.

**Provider first-chunk watchdog scales with the prompt (#1537).** A provider
that accepts a request but streams nothing is cut off and treated as a
stream blip (one same-model retry, then the fallback swap). The deadline used
to be a flat 30 s, which a ~115K-token prompt on a slower provider can
legitimately exceed while it is still processing the prompt — two such
timeouts in a row swapped a run to its fallback model in its audit tail. The
wait is now `FLEET_PROVIDER_FIRST_CHUNK_TIMEOUT_SECONDS` (default **75**,
floor 5) plus **2 s per 10K prompt tokens** of the previous step's input,
capped at `FLEET_PROVIDER_FIRST_CHUNK_TIMEOUT_MAX_SECONDS` (default **180**,
never below the base). When the watchdog fires, the `[stream-blip-retry]`
log line and the `turn.retry` event carry `first_chunk_timeout` and
`prompt_tokens`, so the correlation is visible in an exported log.

The base was 30 s until 2026-09-21 (#1585). A **reasoning model** can spend
tens of seconds on hidden thinking before its first visible token, and a
provider route that does not stream reasoning emits no semantic event for the
whole of it — indistinguishable, to the watchdog, from a provider that died.
At 30 s a healthy reasoning model on a heavy prompt tripped the watchdog on
both attempts and the turn ended on the model-required card. 75 s covers the
thinking phases observed (25–40 s) with headroom. A deployment whose models
all start streaming promptly can set the base back to 30 with
`FLEET_PROVIDER_FIRST_CHUNK_TIMEOUT_SECONDS`.

The prompt-size term applies only to calls that follow a completed step:
`lastStepInputTokens()` is 0 for the FIRST provider call of a run, so a long
conversation's opening call gets the base and nothing more. That is the call a
user is most often waiting on, which is why the base itself had to move rather
than the scaling being relied on.

The deadline is **per attempt**, not the time to a terminal verdict. A
provider that is genuinely dead costs one expiry, the 3 s stream-blip pause,
and a second expiry on the same model before the run is out of attempts — so
with the 75 s base a chat turn shows its error after roughly 153 s where it
used to take about 63 s, and a scheduled run reaches its fallback swap that
much later. A configured fallback model adds its own attempts on top. That
latency is the price of not failing a reasoning model that was working.

When the watchdog is what exhausted the retries, the `turn.model_required`
message says the model did not start responding in time instead of calling the
provider a repeated failure. It describes the last attempt only: the resilience
result carries the final error, not a per-attempt history, so the card never
claims a number of expiries.

A watchdog expiry that FOLLOWED a provider error is the provider's failure, not
a silent model: a 429 or 5xx whose retry backoff outlasts the deadline leaves a
cancellation wearing the watchdog's sentinel. The classifier recovers that
status and hands it on as the round's provider error (#1590), so the `turn.retry`
event (`status_code`, and the provider's own title instead of "Provider slow to
start streaming"), the circuit-breaker record (`HTTP 429` rather than a generic
`provider error`) and `fleet.provider_failover`'s `status` all tell the same
story as the card. The class is unchanged — still a stream blip, one same-model
retry then the fallback swap. Only a status the provider actually returned is
carried: fantasy reports no status for a transport failure, and the events keep
the watchdog's own wording there rather than inventing an HTTP code.

**An expired provider prompt cache is a stream blip, not a rejection.** Google
evicts a context cache a long run has been riding on (for a Gemini model with
a breakpoint, the explicit cache OpenRouter makes from it, whose five-minute
TTL does not refresh: docs/PROMPT-CACHE-CONTRACT.md) and answers the next
step with a 400 `Cache content <id> is expired.` (INVALID_ARGUMENT),
which OpenRouter relays as a 400 "Provider returned error". The request is
well-formed — re-sending the same messages builds a fresh cache and succeeds —
so fleet classes it with the transient blips (one same-model retry, then the
fallback swap) instead of as a per-request rejection under ADR-0067, whose
path is terminal once a tool step has run. Before this, a scheduled page
refresh was dead-lettered ten minutes in on exactly that 400. Only OpenRouter's
structured `error.metadata.raw` and the adapter's own message are matched; the
rest of the response body is never read.

**Auxiliary model calls are metered too (#1118).** Model calls fleet makes on
a run's behalf but outside the main step loop follow one rule — visible or
counted, never invisible: the compaction summarizer and the model-invocable
`suggest_*` git-metadata tools meter into the **same run accounting** the
ceilings read (the summarizer additionally pre-checks the ceiling and
degrades to a deterministic truncation summary once it is met), while the
host-side extras (the end-of-run verifier and the loop exit-condition
verifier) stay off-ceiling by their documented semantics but
record labeled `aux_usage` entries in the session log. See
[`docs/AUX-MODEL-CALL-METERING.md`](AUX-MODEL-CALL-METERING.md).

Scheduled runs additionally carry a **per-task wall-clock timeout** (#724):
`FLEET_TASK_WALL_TIMEOUT` (a Go duration; default **4h**, `0` disables) bounds
one run's total elapsed time, enforced by the worker pool around the run
invocation. The iteration cap and cost/token ceilings bound loop *progress*,
but a single hung tool call inside an iteration observes neither — the
wall-clock deadline cancels the run's context so the pool slot is always
reclaimed. Expiry is a **deterministic terminal failure** with a clear timeout
error: it never consumes the task's transient-retry budget (a run that hit the
ceiling once would hit it again). It is a global operator knob, not a per-task
column — per-task expectations stay in `expected_duration_minutes` (SLA
monitoring, advisory) and a loop task's `time_budget_seconds`.

---

## Approval timeouts: default-deny on no answer (#225)

High-risk tool calls (outbound email, risky shell commands, the advanced-model
nudge) are **staged** for human approval rather than executed directly. A staged
approval carries an `expires_at` deadline; if no one answers in time it is
**auto-denied** — a default-DENY-on-timeout contract so a card a user walks away
from never silently lingers as an executable action. A background sweep
(every 30s) flips expired pending approvals to *rejected* and writes the outcome
into the conversation so the next turn knows the action was not taken. A human
who clicks Send in the brief grace window before the sweep still wins the race
(the atomic claim decides), so a late decision is honored rather than lost. A
click that lands *after* the deadline resolves the row as timed out right then
(the same claim primitive the sweep uses), so the card settles deterministically
instead of echoing a still-pending state back at the user. A timed-out card
offers a one-click **Ask again**, which submits a user turn asking the agent to
re-stage the action.

Two exceptions by design: `preview_email` stages with **no deadline** — the
card is display-only (Dismiss is its only action), so there is nothing for
default-deny to protect against — and notify-mode records (#1153, below) are
created already resolved.

The wait window resolves highest-priority-first:

1. **Per-tool** — `agent_policy.critical_tool_timeouts` in the client bundle
   manifest (keyed by the same bare tool-name suffix as `critical_tools`).
2. **Per-conversation** — `POST /conversations/{id}/approval-timeout` with
   `{"approval_timeout_seconds": N}` (or `null` to clear).
3. **Admin override** — the `approval_timeout_seconds` row in Settings → Admin →
   Features (60–604800s, applies live to the next staged card;
   [ADMIN-SETTINGS.md](ADMIN-SETTINGS.md)).
4. **Global** — `FLEET_APPROVAL_TIMEOUT_SECONDS` (default **86400**). A
   non-positive value is treated as "use the 86400s default", never as "deny
   instantly". The default was 300s/3600s earlier: the card lands
   whenever the agent reaches it — often minutes into a run while the user is
   multitasking across several chats — so short timeouts mostly denied the
   final, wanted action of a long run (the same observation that motivated
   notify mode).

### Per-tool approval MODE (#1153)

The window above answers "how long do we wait". It does not answer "should we
have asked at all", and one global `critical_tools` list forces one policy onto
operations with very different undo stories. A card lands whenever the agent
reaches it — often many minutes into a run the user started and then reasonably
stopped watching — so the thing the 300s default most reliably blocked was the
final, wanted action of a long analysis.

`agent_policy.critical_tool_modes` sets the mode per tool suffix:

| Mode | Behavior |
|---|---|
| `approve` (default) | Stage a card and block until a human decides. What every critical tool did before modes existed. |
| `notify` | Execute immediately and post a card **recording** what happened. No countdown, nothing to miss. |

```yaml
agent_policy:
  critical_tools: [deploy_page, create_deal]
  critical_tool_modes:
    deploy_page: notify        # the store keeps immutable versions
    create_deal: approve       # audit-gated; unchanged
  critical_tool_undo_hints:
    deploy_page: "Undo with mcp_pages_rollback_page(slug, version_id)."
```

Four properties keep this narrow:

- **Opt-in per suffix.** A tool the bundle does not name keeps blocking, so this
  changes nothing for a deployment that ignores it.
- **Outbound email can never be `notify`.** The entire case for running without
  asking is "we can always roll it back", and a sent message has no undo — the
  card *is* the review step. A manifest that declares it is logged and pinned
  back to `approve`.
- **Recording is load-bearing.** If the transport cannot post the record card, or
  fails to, the call falls back to a blocking approval. Executing unrecorded
  would remove the only thing that makes `notify` defensible.
- **The conversation can still require a card.** `notify` is the bundle's
  judgment about its own tool, so it never covers an administrator's message
  (ADR-0115 stages every critical action for the owner), a tool on a server
  the user connected (the remote MCP overlay, which only shares the suffix,
  not the bundle's undo story), or a call the user denied for the rest of the
  chat. The stager declines the record (`agentcore.ErrRecordDeclined`) and the
  gate stages the call like any other critical tool, so each of those rules is
  applied in the one place it is applied for every critical call.

`critical_tool_undo_hints` is bundle-authored on purpose: fleet does not know any
client's reversal verb and must not invent one. "We can always roll back" is only
true in practice if the card says how.

The record **survives a page reload**: resolved approvals (records included) are
re-hydrated into the transcript by the conversation GET and anchored to the
message holding their tool call, so the user who was away — notify mode's entire
audience — still finds the "ran without asking" card and its undo hint when they
come back, not just a raw tool chip. See
[APPROVAL-CARDS.md](APPROVAL-CARDS.md) for the card UX as a whole (the generic
critical-action card, honest per-tool copy, timed-out recovery).

`FLEET_AUTO_APPROVE_IN_TEST` (default **false**) is a CI/test escape hatch that
auto-approves executable critical tools instead of waiting for a human.
Handler-only `schedule_task`, `manage_tasks`, `preview_email`, and model
suggestions still create approval cards; unattended tests must resolve those
cards explicitly through the approval API. The flag
**bypasses the human-in-the-loop gate** and is intended only for pipelines with
no human present and a mocked backend — never enable it in production. fleet logs
a loud warning at startup when it is on.

### Critical tool aliases: one action under two names (#1604)

A typed `confirm_audit` declaration binds to the exact server-qualified tool
name ([ADR-0034](adr/0034-audit-gate-commitment-binding.md)). Some servers expose
**one** write under two names. Pages has `update_page_data` (inline `data`) and
`update_page_data_upload` (a staged file), and `deploy_page` /
`deploy_page_upload` are the same kind of pair. The agent chooses the transport
from the payload size, which it only knows after building the payload. So a run
could declare one name, publish correctly through the other, and still end as a
failure, because the declared name stayed owed. Production runs did exactly
that, in two shapes:

- A Pages data refresh for page A declared `mcp_pages_update_page_data`, then
  published the audited payload through `mcp_pages_update_page_data_upload`.
  The write went live, the inline declaration stayed owed, and the run's own
  self-audit aborted "the stale mcp_pages_update_page_data commitment" → status
  `error`, with the data live. A second page failed the same way.
- A Pages deploy for page B left a stale `deploy_page_upload` declaration owed
  after the publish → status `error`.

`agent_policy.critical_tool_aliases` tells the gate those names are one action:

```yaml
agent_policy:
  critical_tools: [update_page_data, update_page_data_upload, deploy_page, deploy_page_upload]
  critical_tool_modes:
    update_page_data: notify
    update_page_data_upload: notify
  critical_tool_aliases:
    update_page_data: [update_page_data_upload]
    deploy_page: [deploy_page_upload]
```

Each key and the suffixes under it form one equivalence class, and entries that
share a member merge. A declaration on any member works for a call of any other
member **on the same server/variant prefix**, in both directions: declaring
`mcp_pages_update_page_data` and publishing through
`mcp_pages_update_page_data_upload` discharges the commitment, and so does the
reverse. Concretely, a call through an alias:

- rides the declared commitment, instead of being blocked;
- discharges it;
- lets a re-audit that switches variant supersede the stale declaration instead
  of stacking on it;
- clears an audited call that was blocked before the audit, when it wrote
  the same record (the same `deal_id`, or the same `deal_ids` set);
- stays under a `deal_ids` / `values_digest` batch approval made on the other
  member. The batch ledgers are keyed by alias class.

What does **not** change:

- `deal_id` / `deal_ids` / `values_digest` binding carries over to the alias as
  is. One audit may approve several batches under one key — two batches of the
  same tool, or one per twin, each with its own `values_digest` or with a
  digest on only one of them — and each batch rides only under its own
  declaration's records and digest. The digest requirement is kept per
  record, so an undigested batch is not refused over a twin's digest for
  other records.
- A batch result discharges only the records **that call** named in its
  `deal_ids`, and a digest-bound batch commitment only under its own digest. A
  response to one batch that reports a success for a record of the other
  batch discharges nothing: the other critical action still has to run. The
  discharge ledger dedups a record per server/variant, so the same record id
  written on two servers counts as two writes.
- For a **typed** declaration, an aliased or same-suffix call on a
  **different** server or client variant is still blocked and discharges
  nothing. (Legacy free-text declarations carry no server identity and stay
  suffix-level and server-agnostic, exactly as before: see below.)
- Approval modes stay per suffix, which is why the example gives both Pages
  write variants `notify`.
- A manifest without the key behaves as before, except for batch-ledger
  corrections that apply to every bundle (see the design note).

A few rules and caveats:

- **Every member must be in `critical_tools`.** A member that is not is logged
  and ignored when the policy is installed, and an entry left with fewer than
  two members is dropped. An alias of a tool the gate never sees would be a way
  around it. `fleet validate-config` reports both as an `agent_policy=fail`
  check, from the same validation the boot path runs — at boot they are only a
  log line, and a typo'd member silently leaves the wedge the alias was meant
  to end. Run it after adding the key.
- **Legacy free-text audits** honour aliases at suffix level, the way they
  already honour `critical_tool_substitutes`. They were never bound to a
  server: a legacy `update_page_data` declaration already let another server's
  `…_update_page_data` ride, and with the alias another server's
  `…_update_page_data_upload` rides too. The cross-server refusal above is a
  property of typed declarations.
- **Alias vs substitute.** Use an alias only for names that are the same action
  with the same blast radius. A lower-level fallback that reaches the same
  result another way is a one-way `critical_tool_substitutes` entry.
- **Declare one variant per write.** Declaring both members in one audit
  registers two commitments: unbound declarations cannot tell one write
  declared twice from two writes.
- **Adoption.** The manifest is decoded strictly, so a bundle can adopt the key
  only once a fleet release that understands it is deployed. After that, the
  bundle's "Wrong tool variant declared?" abort/re-audit recovery step is no
  longer needed for aliased pairs.

See [ADR-0071](adr/0071-critical-tool-aliases.md) and the design note
[`CRITICAL-TOOL-ALIASES.md`](CRITICAL-TOOL-ALIASES.md).

---

## Context-window pressure (proactive compaction)

Before each round's model call the run loop compares the prompt size against the
active model's context window (resolved by `contextWindowForActiveModel` —
observed provider ground truth, the live OpenRouter cache, then a static table) and acts
**before** the provider rejects an oversized request, rather than only recovering
after a `context_length_exceeded` error:

| Env var | Default | Behavior at/above the fraction |
|---|---|---|
| `FLEET_CONTEXT_PRESSURE_WARN_THRESHOLD` | `0.75` (capped at `150000` tokens, `70000` on `anthropic/claude-haiku-5.5`, for interactive runs, and for chat patrol turns when the resend budget is off, when unset) | Emit a `fleet.context_pressure` SSE event (the chat UI shows a non-blocking "conversation is N% full" banner with an inline `summarize earlier messages` button). |
| `FLEET_CONTEXT_COMPACTION_THRESHOLD` | `0.90` (capped at `200000` tokens, `90000` on `anthropic/claude-haiku-5.5`, for interactive runs, and for chat patrol turns when the resend budget is off, when unset) | Proactively summarize the **oldest half** of the history (pinned head + recent half kept verbatim) and emit `fleet.context_compacted`. |
| `FLEET_CONTEXT_RESEND_BUDGET_TOKENS` | `80000` | **Scheduled runs only** (#1534). Compact the same way once the prompt resent on every call exceeds this many tokens, whatever the model's window; `0` disables. When the prompt floor (system prompt + tool schemas + task prompt) takes more than half of it, it applies to the history on top of the floor instead (#1600). |
| `FLEET_CONTEXT_ELIDE_BEFORE_SUMMARY` | on | **Scheduled runs only** (#1742). When either compaction above fires, first replace bulky tool results older than the recent window with short previews, and summarize only if that did not free enough; `0` (or `false`) turns it off. |

The Haiku 5.5 caps exist because OpenRouter bills that model at 5x, prompt,
cache and completion alike, for every call whose prompt reaches 100,000 tokens
(read from its model catalog 2026-12-23). They are a table in
`internal/agentcore/models.go` (`modelInteractiveContextCaps`), not derived from
live prices. An explicit threshold setting replaces every cap, this one included.

A value outside `(0,1]` falls back to its default. The size signal is the **per-call** input
size (`LastStepPromptTokens`, or the run orchestration's `LastStepInputTokens`
when the policy carries no session — the interactive one does not), never the
cumulative token total, so a long run does not ratchet the trigger into a
compaction spiral. On a turn's first round — before any per-call size is known —
it falls back to an estimate of the whole request (`estimateRequestTokens`):
every model-visible part of the history, tool calls and tool results included,
plus the system prompt and tool schemas. A text-only estimate once let a chat
carrying ~850K tokens of tool results look small enough to skip.

**Mid-turn window checkpoint (interactive, and scheduled on opt-in).** A chat turn is a single round, so
the pre-round check above runs once per turn while dozens of tool steps can grow
the prompt past the window inside it. The interactive engine therefore pauses the
tool loop after a tool step whose real prompt size reached the compaction
threshold — clamped to the in-round guard's input allowance, which is the lower
one on windows below roughly 320K — on the same stop-condition mechanism as the
scheduled resend-budget checkpoint below, sharing its cap of 40 pauses per run;
the run loop compacts at that same point and resumes the same conversation
(details: [SCHEDULED-COMPACTION-CHECKPOINTS.md](SCHEDULED-COMPACTION-CHECKPOINTS.md#the-interactive-window-checkpoint-1754)). No `fleet.context_checkpoint` event
is streamed to chat clients; they see the `fleet.context_compacted` that follows.
A scheduled engine uses this same checkpoint instead of the resend budget when
the operator sets `FLEET_CONTEXT_RESEND_BUDGET_TOKENS=0` and
`FLEET_SCHEDULED_AUTO_COMPACT=1` — compaction then happens only near the model's
limit, mid-round as well as between rounds (#1764).
If a window compaction finds nothing to summarize, the checkpoint goes inert
until a later compaction (proactive or overflow) removes history. Chat compactions shorten the request only: the stored
transcript keeps its history, so a later turn that starts over the threshold
compacts again.

**A compaction never loses the run's own request.** Both paths keep only the
history's first message verbatim, and in a chat that is the conversation's
*first* question, while this turn's question sits after it and can fall into
the summarized half. The run notes its request at start (the last user message
of its input that is not an engine note), and when a compaction leaves no
verbatim copy of it, a copy tagged `[current request, restated after
compaction]` follows the summary (and the plan re-announcement). Like the plan
message it is run-local: never persisted, never counted in a compaction record,
and at most one live copy survives repeated compactions. Without it, a long
turn answered the chat's first question instead of the one just asked
(`internal/agentcore/turn_request_restate.go`).

**A chat summary names the turn's request as its goal.** The summarizer sees
only the dropped half, and in a chat that half is often an earlier turn's work
while this turn's message sits in the kept tail. In a chat that runs a patrol
the dropped half was a whole earlier patrol run, so the summary's `## Goal` was
that run and its open steps were Next Steps, and a turn that asked for a one-off
report ran the patrol's checks first. The engine now hands the summarizer the
run's request (`CompactionSummarizeInput.CurrentRequest`, the same noted request
the restatement uses), and the chat summarizer quotes it (at most 4 KiB) and is
told to state it under `## Goal` and to file earlier turns — earlier patrol runs
included, and a previous summary's goal — under `### Done`
(`chatCompactionCurrentRequestAddendum`, `internal/agent/interactive.go`). A
patrol run's own turn is unchanged in effect: its request is the run. The
scheduled-task summarizer does not use it: its task prompt is the pinned head.

**Reactive recovery recognizes relayed overflow errors.** When the provider
rejects a prompt as too large, the round force-compacts and retries (resuming
after the last completed tool step, never replaying one), emits
`fleet.context_compacted` with `trigger: "overflow"`, and records the window the
error reported. fantasy flags only some wordings, so `contextLengthRejection`
also recognizes what OpenRouter relays: `context_length_exceeded` as
`error.code` or `metadata.provider_code`, OpenAI's "exceeds the context window"
and "maximum context length is N tokens", Anthropic's "prompt is too long: M
tokens > N maximum" and Google's "input token count (M) exceeds the maximum
number of tokens allowed (N)" — including inside `error.metadata.raw`. Credential,
billing, rate-limit and 5xx errors never match.

**Scheduled safeguard.** Unattended runs must not silently rewrite their own
transcript: in `ModeScheduled` the warn event still fires (and a breadcrumb is
written to the session log), but proactive compaction is **off** unless the
operator sets `FLEET_SCHEDULED_AUTO_COMPACT=1`. The summary uses the driver's
`compactionSummarizer` (an LLM summary) when wired, else a deterministic
placeholder — the same hook the reactive `context_length_exceeded` recovery path
already uses, so a proactive compaction does not count toward the consecutive-
compaction cap that guards against compaction loops.

**Cost-aware trigger for scheduled runs (#1534).** Window pressure is a safety
rule, not a cost rule: a 1M-window model never reaches 90% in a 100-turn run,
yet every one of those turns resends the whole transcript and pays for it (the
Reklaim health scan resent ~115K tokens per call for ~100 calls at an 11%
cache-hit rate — $8 a run, mostly re-reading its own history). In
`ModeScheduled` the run loop therefore also compacts — the same oldest-half
summary, the same governed summarizer — once the resent prompt exceeds
`FLEET_CONTEXT_RESEND_BUDGET_TOKENS` (default 80K; `0` disables). This trigger
is a cost control and is **not** behind `FLEET_SCHEDULED_AUTO_COMPACT`, which
guards the window-pressure path; interactive chats are untouched (a chat's
history is the user's to keep). The `fleet.context_compacted` event and the
`[context_compacted]` session breadcrumb carry `trigger=resend_budget` with the
measured size and the budget. The other cost lever is per result: the
`max_tool_output_bytes` admin setting bounds how much of any single tool result
enters the context (default 64 KiB); a job that keeps rendering 40 KB documents
into `return_vars` is better served by a 16 KiB ceiling and file references.

**Checkpoints inside the tool loop.** The trigger above runs *between* rounds,
and a scheduled run is one fantasy round of a hundred-plus tool steps until the
completion policy rejects the finish — so on its own it compacted at most once
per verifier round while every step in between kept resending the growing
transcript (a prod page refresh compacted once at step 55, then ran 78 more
steps at ~150K tokens each and dead-lettered on the token ceiling at $8). A
scheduled engine therefore also installs a **resend-budget checkpoint** as a
round stop condition: when a tool-calls step's prompt (fresh + cache-read input)
reaches `FLEET_CONTEXT_RESEND_BUDGET_TOKENS`, the round stops, the run loop
carries the round's transcript, emits `fleet.context_checkpoint` (with the
resent size, the budget and the checkpoint count) plus a `[context_checkpoint]`
session-log breadcrumb, and re-enters the loop **without** a policy verdict,
without an enforcement message and without consuming an enforcement round — so
the very next thing that happens is the resend-budget compaction, and the work
resumes from the compacted history. A step that produced the final answer never
pauses. At most `maxResendCheckpoints` (40) pauses per run; past that the
condition goes inert and the run is governed by the ceilings alone. The step
cap (`FLEET_MAX_ITERATIONS`) is counted across a logical round's checkpoints
and wins a tie, so a pause never becomes a per-pause step allowance. See
[SCHEDULED-COMPACTION-CHECKPOINTS.md](SCHEDULED-COMPACTION-CHECKPOINTS.md).

**The prompt floor (#1600).** Part of every request is not history: the system
prompt, the tool schemas and the pinned task prompt, which no compaction can
shed. A Pages refresh resends ~140K of that before any history exists, against
the 80K default. With the budget compared against the whole request, those runs
paused on every tool step until the 40-pause cap. That meant 280–345K
completion tokens per run where the pre-checkpoint build used 18–67K, about 7K
per pause, each pause a summarizer call and a cold cache. The run now records
the resent size at each **floor point**: the run's first step, and the first
step after every compaction. The smallest such size is the **prefix**. While
the prefix is at most half the budget the rule is unchanged. Past that, the
checkpoint (and the between-round trigger above) fires once a call resends the
latest floor **plus** a full budget, so every pause waits for a budget of new
history since the last compaction. The first time this happens the run writes
one `[context_checkpoint_floor] floor=… budget=… effective_budget=…` session-log
breadcrumb. From then on the resend-budget events carry `resend_floor_tokens`
and `effective_budget_tokens`. No pause fires with fewer than four messages
after the pinned head. The trade is stated plainly: under the floor rule the
per-call prompt is not held under prefix + budget. Each floor carries the kept
recent half, so across many compactions the pause point settles near
prefix + 2 × budget. What the rule buys is a handful of pauses per run instead
of 40. The measurements and the reasoning behind the half-budget switch are in
[SCHEDULED-COMPACTION-CHECKPOINTS.md](SCHEDULED-COMPACTION-CHECKPOINTS.md#the-prompt-floor-1600).

**Stale tool results go before the summary (#1742).** In a data-heavy run most
of what is resent is old tool output, and a summary of it costs a model call.
So when a scheduled run's resend-budget compaction fires, or its window
compaction on the `FLEET_SCHEDULED_AUTO_COMPACT` opt-in, the run first replaces
every tool result older than a recent window with a stub: the start and end of
the output, its size, and how to get it back (`view_file` on the saved output
when there is one; otherwise a note that the call is done, that a call that
only read data is made again to get the data back, with the same arguments or
narrower ones, rather than looked for in the environment, `/tmp` or other
tasks' directories, and that a call that changed something is not repeated
just to see its result). The recent window is the newest 30% of the budget, and
never fewer than the last two assistant turns. Both it and the savings are
measured in the provider's tokens: each elision first takes the run's own rate
of provider tokens per estimated token from the call that fired, against the
history as it was sent, since dense output such as digits costs far more than
the estimator's 4 characters a token. Results of 2 KiB or less, media, results
the in-round guard already stubs on every call, and the results of
`task_tracker` are left alone. The run then estimates the
resent size again (the measured prefix plus the elided history at that rate,
which includes the paused step's own output), and buys the summary only if
elision did not bring it at least 30% of the budget below the threshold. A
summary that still runs is written from the history as it stood before this
pass's stubs (a result stubbed at an earlier pause is a preview by then). The
stubs are carried in the history from then on, written at the moment the
compaction already rewrites it, so they cost no extra prompt-cache miss.
Assistant text, tool-call inputs, the pinned head and any summary are never
changed, and every result keeps its call ID. Each elision emits
`fleet.context_compacted` with `trigger: "elision"`, `elision_trigger`,
`elided_results`, `elided_bytes`, `estimated_tokens_after` and
`history_token_rate`, plus the firing trigger's own fields, and writes a
`[context_elided]` session-log breadcrumb. Like a proactive compaction, it
marks the floor for re-measurement and does not count toward the
consecutive-compaction cap. It is held back, so the pause buys the summary,
while the run's self-audit is pending (asked for, no `confirm_audit` accepted
yet: the audit re-reads the evidence a stub would hide), and for the rest of a
run that re-ran a call whose result it had stubbed. Such a run also gets three
times the resend budget from then on, and so does one that re-ran a call whose
bulky data a resend-budget summary had dropped, whether or not elision is
enabled; that does not stop elision. The raise is capped at 30% of the budget
short of the model's input limit (no raise where that leaves less than 30% of
the budget to add): the re-run is a sign it needs more of its data at once
than the budget holds, and with the plain budget each re-fetch had sent it over
again, and the next summary dropped other results for it to fetch again. A
`[context_budget_raised]` breadcrumb records the raise; the floor rule is still
judged against the configured budget. A repeat that was not about missing data
(a file viewed again after an edit) raises the budget too.
`FLEET_CONTEXT_ELIDE_BEFORE_SUMMARY=0` turns it off. An interactive chat turn
never elides. Details:
[SCHEDULED-COMPACTION-CHECKPOINTS.md](SCHEDULED-COMPACTION-CHECKPOINTS.md#stale-tool-results-before-the-summary-1742).

**Scheduled runs summarize for real.** The scheduled driver now wires a
`CompactionSummarizer` (the same governed LLM summary the chat path uses,
metered into the run, with an addendum for unattended work: keep every
completed step's concrete result, every identifier the task still needs, and
which writes already succeeded), bought from the model the run is currently
driving (the fallback after a swap). Before this the scheduled path wired none, so
every compaction — window pressure, resend budget, reactive recovery — replaced
the oldest half of a run's history with a one-line placeholder that carried
none of its findings.

**The summary call is governed (#1118).** The summarizer fires exactly when a
run is already large, so its own model call meters into the run's usage/cost
accounting (the same counters the ceilings and the chat cost chip read), and
it pre-checks the run's cost/token ceiling first: at or over budget it skips
the model entirely and inserts the deterministic placeholder — truncation
instead of an unmetered paid summary.

**The summary is structured and iterative (#990, borrowed from Prime Agent's
compaction).** The interactive summarizer prompt demands a fixed section
skeleton — Goal / Constraints & Preferences / Progress (Done · In Progress ·
Blocked) / Key Decisions / Next Steps / Critical Context — instead of freeform
prose, and the Critical Context section explicitly records file paths and
variable names because the sandbox workspace and any persistent Python session
survive the summarization that hides the messages that created them. On a
**repeat** compaction (the droppable middle contains a previous
`[context compaction` summary) the prompt switches to an **update** variant:
treat the previous summary as the baseline, preserve everything the newer
messages do not supersede, move Progress items forward, keep exact paths and
error messages — so early facts stop eroding a little further on every
compaction round.

**The summary never outranks the task prompt.** The summarizer sees only the
droppable middle; the pinned opening message (a scheduled run's task prompt)
stays in front of the agent but is never shown to the summarizer. Its prompt
therefore forbids reporting on that unseen request — no "recipient missing",
"not confirmed" or "not authorized" because something does not appear in the
middle — and a scheduled summary is inserted behind a one-line preamble that
says the task prompt still governs where the two conflict. Both exist because
a summary that called a task prompt's own recipient list "not confirmed" made
a scheduled report (TWC, 2026-10-08) skip its mandatory send. Chat summaries
carry no preamble: a later user turn may legitimately overrule the first.

**Every summary is in the stored transcript.** Each compaction path writes the
summary it inserted into the session log as a user-role message with
`message_type: "compaction_summary"`, after the `[context_compacted]`
breadcrumb when the path writes one, so an operator can read exactly what the
run continued from.

**The task plan is re-announced after compaction (#990).** The `task_tracker`
plan is host-side state — it survives the compaction that just rewrote the
history, and `checkFinishEnforcement` keeps enforcing it — but the summary may
not have preserved it. Both compaction paths (proactive and the reactive
`context_length_exceeded` recovery) therefore insert a bounded
`[plan state after compaction]` message right after the summary whenever the
tracker has open items, so the model continues from the plan it is being held
to instead of having to rediscover it via `task_tracker view`. Repeated
compactions keep at most one live copy (a stale copy in the kept slice is
dropped when the fresh one is inserted); a completed plan is not re-announced.

---

## The one server-name keying rule (Optional opt-in ↔ prompt roster, #1272)

Every server-keyed MCP gate is keyed by **manifest (spec) server name**, but the
name a server actually **registers** under is `<server>_<account>` for a
named-account seat (the `_` variant convention), and the system prompt sees a
flattened `mcp_<server>_<tool>` roster name. One rule bridges all three, and
every layer resolves through the same helper
(`agentcore.longestServerKey`, surfaced as `OptionalServerFor` /
`OptionalServerForToolName`):

> A key `K` governs a name `N` iff `N == K`, or `N` begins with `K_`.
> When several keys qualify, the **longest** one wins.

Consequences worth stating plainly:

- **A variant seat is opt-in gated by its own key when the bundle declares one,
  and by its base server's key when it does not.** So with only `jira` marked
  `optional: true`, the `jira_prod` seat is withheld until `jira` is opted in —
  it is not a silently-always-on server.
- **The rule is applied identically at registration and in the prompt.**
  Gate-1 (`buildFantasyTools`) and the system-prompt roster filter
  (`Manager.activeMCPToolNames`) call the same helper, so a tool can no longer
  be registered-and-callable while hidden from the model, or advertised while
  absent from the roster. Before #1272, Gate-1 did an **exact** map lookup on
  the registered name: a base-only Optional key missed the variant seat
  entirely, and the seat registered unconditionally while the prompt (which has
  always prefix-matched) hid it. Gate-1 now fails closed.
- **Longest-wins is what keeps it deterministic**, which is why it is also a
  prompt-cache concern: the roster feeds the cacheable prefix, and a
  map-iteration-order winner would silently bust it
  (see [`PROMPT-CACHE-CONTRACT.md`](PROMPT-CACHE-CONTRACT.md) and #1125).
- Gate-2's per-server tool allowlist (`mcpAllowlist.toolsFor`) resolves through
  the same helper, so a variant seat is filtered by its manifest server's
  allowlist exactly like the default seat. A narrowed roster is the one
  exception (next bullet).
- **A narrowed roster does not use the keying rule (#1603).** A scheduled task
  whose `EXECUTION REQUIREMENTS` sets `"roster":"required_tools_only"` runs with
  an allowlist built from its `required_tools` (entries keyed by registered
  server name), and with Gate-2 **exhaustive and exact**
  (`RunConfig.MCPRosterNarrowing`, `mcpAllowlist.gateEntry`): a server is
  governed only by an entry under its own registered name. The driver gives
  every server of the dispatch roster an entry: a server with no required tool
  gets an explicit deny entry. A server without an entry registers nothing: a
  `<server>_<account>` seat loaded mid-run with `mcp_load_servers(client=…)`,
  or a configured server whose name extends a narrowed one (`pages_archive`
  after `pages`). The catalog cannot tell an account seat from an independent
  server that shares a prefix, so no server inherits: a seat keeps only the
  tools `required_tools` names in the seat's own full form or by bare name.
  - `confirm_audit` refuses a critical action, typed or legacy, naming an MCP
    tool the run did not register and that no registered tool stands in for (a
    same-server alias twin or approved substitute; a `deal_ids` batch takes an
    alias only), before registering anything, since nothing could discharge
    that approval. An accepted stand-in is named in the confirmation. The check reads the live roster
    (`recordNarrowedRoster`), refreshed at the first tool build and every
    mid-run MCP rebuild.
  - The run log carries one `[roster] required_tools_only: N mcp tools
    registered` breadcrumb. A call to a tool the narrowing removed is refused,
    and its result says the run's tools are narrowed (#1744).
  - Roster order is unchanged (catalog order, as the prompt-cache contract
    requires).

The whole-name (`N == K`) branch applies only to **registered server names** — a
registered name can legitimately *be* a declared server. It is deliberately off
for roster names, whose trailing `_<tool>` segment means a whole-name hit would
be a server+tool coincidence: `mcp_jira_search` is server `jira`'s `search`
tool, never a server named `jira_search` (that server's roster names all carry a
further `_<tool>`).

---

## Per-task credential allowlist (least-privilege MCP)

A scheduled task's MCP selection (`mcp_selection`) controls *which servers* it
sees; the **credential allowlist** (#184) additionally scopes *which
`(server, account)` credential pairs* it may call — Gate-3, after the server
opt-in (Gate-1) and per-server tool allowlist (Gate-2):

- `credential_allowlist: null` (the default) → **inherit global**: any server in
  `mcp_selection` is permitted (unchanged behaviour).
- `credential_allowlist: []` → **deny all** MCP calls.
- `credential_allowlist: [{"server":"github","account":"client-a"}, {"server":"sendgrid"}]`
  → only those pairs. A `{"server":"sendgrid"}` entry (no account) matches **only
  the default seat**; a named account must be enumerated explicitly.

A call to a non-permitted pair is **denied before it executes**: the tool is
advertised but every invocation returns a governance message to the model (a
tool result, not a transport error) and records an audit entry
(`credential_allowlist_denied`). The allowlist stores pair **names** only —
credential values never enter the database (they live in the host env file; see
[`internal/creds`](../internal/creds)).

Set or clear it with the admin CLI (the task must be pending/scheduled):

```sh
fleet sched task set-credentials <task_id> --allow github:client-a --allow sendgrid
fleet sched task set-credentials <task_id> --clear   # revert to global inherit
```

---

## Remote MCP transport hardening (TLS pinning + mTLS, #280)

A manifest HTTP MCP server may opt into per-server TLS hardening under a `tls:`
block — pin the trusted CA, present a client certificate (mTLS), and/or pin the
server's public key. It defends a sensitive connection (internal API, credential
store) against CA-substitution MITM, beyond default system-root verification:

```yaml
mcp_servers:
  - name: internal_api
    type: http
    url: https://mcp.internal.example
    tls:
      ca_cert: /etc/fleet/mcp/internal-ca.pem      # pin trust to this CA bundle
      client_cert: /etc/fleet/mcp/fleet-client.pem # mTLS client cert (+ key)
      client_key:  /etc/fleet/mcp/fleet-client.key
      pinned_sha256: 9b8e…                          # hex SHA-256 of the server SPKI
      server_name: mcp.internal                     # SNI / verified-name override
```

The public-key pin is checked **in addition to** normal chain verification, so a
substituted certificate is rejected even if it chains to an otherwise-trusted
CA. fleet never disables verification — a self-signed server is reached by
supplying its certificate as `ca_cert`. Compute a pin with:

```sh
openssl x509 -in server.pem -pubkey -noout |
  openssl pkey -pubin -outform der | openssl dgst -sha256
```

Every field is optional; omitting the block keeps default system TLS. See
[ADR-0015](adr/0015-remote-mcp-tls-pinning-mtls.md). (Per-user OAuth remote
servers below are not covered — they dial through the SSRF-safe client.)

---

## Per-user remote MCP servers (OAuth login, #443)

The bundle's MCP servers are operator-provisioned. fleet also lets each **user**
add a **remote (hosted) MCP server** from the GUI and log in to it via the MCP
OAuth handshake (spec revision 2025-06-18: OAuth 2.1 + PKCE S256, RFC 9728/8414
discovery, RFC 7591 dynamic client registration, RFC 8707 resource indicators).
The connected server's tools then participate in that user's chat turns **and**
their scheduled tasks. In chat they appear in the Tools picker as toggleable,
default-on entries (gated per conversation exactly like a bundle Optional
server, so they count against the tool ceiling only when selected); scheduled
runs use all of the owner's connected servers. Local stdio servers are
unchanged. See [ADR-0009](adr/0009-per-user-remote-mcp-oauth.md) for the OAuth
rationale and [ADR-0040](adr/0040-child-owned-remote-mcp-runtime.md) for the
production process boundary.

The feature is **off until configured** and fails closed:

- `FLEET_MCP_OAUTH_ENCRYPTION_KEY` — base64 of 32 random bytes
  (`openssl rand -base64 32`). Encrypts the per-user tokens / client secret at
  rest (AES-256-GCM, AAD-bound to `(email, canonical server URL)`). Unset → the
  feature is disabled and the endpoints report it.
- `FLEET_PUBLIC_BASE_URL` — the externally-reachable web origin
  (e.g. `https://fleet.example.com`). The OAuth redirect URI is derived from it
  (`<base>/api/oauth/mcp/callback`) and must be byte-stable; it is **never**
  reconstructed from request headers. Required.
  `scripts/bootstrap.sh --enable-web --domain fleet.example.com` writes this
  value and the encryption key into the backend environment automatically;
  `fleet update` reconciles existing installs from the web tier's persisted
  public-origin stamp before restarting the backend.
- `FLEET_REMOTE_MCP_ALLOW_INSECURE_HTTP` — dev only; permits `http://` servers.
  Default false (https required).

How the invariants hold:

- **Credentials stay host-side (ADR-0003).** Tokens live only in the fleet
  process + chat Postgres (encrypted) and reach a server only as the
  `Authorization` header the host-side MCP client writes — never the sandbox,
  model context, or logs.
- **No forked governance (ADR-0001).** A user's servers are wired as a *per-run
  overlay* `mcp.Client` (built with a freshly-refreshed bearer) composed with the
  shared/bundle client via a `compositeBroker`. The shared long-lived client is
  never mutated with per-user secrets, so concurrent users can't cross-pollute.
  Chat and scheduled use the same overlay + refresh path.
- **One identity, two URLs.** The connection URL is the canonical form of what
  the user typed (scheme and host lowercased, default port and fragment
  dropped, the path kept exactly as typed — a percent-escaped segment such as
  `/tenant%2Fone/mcp` included, since decoding it would name a different
  route) — the MCP endpoint fleet dials, the DB key, the encryption AAD and
  the broker routing name. The RFC 8707 `resource` indicator the
  authorize, exchange and refresh requests carry is what the server's
  protected-resource metadata declared, when it shares that origin
  (`remote_mcp_servers.resource`, '' = same as the URL). They usually
  coincide. Slack declares its bare origin while serving MCP at `/mcp`, and
  its origin root answers with a redirect the SSRF client refuses — so
  adopting the declared value as the connection URL made every Slack mount
  fail (#1006).
- **SSRF guard.** User-supplied URLs are dialed through a client that rejects
  private/loopback/link-local/metadata IPs at connect time (DNS-rebinding safe)
  and refuses redirects.
- **Authorization-server metadata is looked for where both specs put it.**
  An issuer with a path component (`https://access.stripe.com/mcp`,
  `https://mcp.datadoghq.com/v1/mcp`, GitHub's `/login/oauth`) may publish
  its document at RFC 8414 §3.1's *inserted* location
  (`/.well-known/oauth-authorization-server/mcp`) or at OpenID Connect
  Discovery's *appended* one (`/mcp/.well-known/openid-configuration`).
  `mcpoauth.authServerMetadataCandidates` tries, in the MCP spec's order,
  RFC 8414 inserted, OIDC inserted, OIDC appended, then the appended RFC 8414
  form fleet historically asked for; a failed Add names every location it
  tried. Before this, only the appended forms were tried and thirteen
  official catalog vendors could not be added at all (#1006 audit).
- **Protected-resource metadata is asked for the way a client would, and a
  server without any still connects.** Discovery probes the MCP URL with a
  GET and then with an unauthenticated JSON-RPC `initialize` POST, taking the
  `resource_metadata` pointer from whichever 401 carries one (Uptime Robot
  answers the GET with 404 and points only from the POST). Without a
  pointer it tries RFC 9728 §3.1's path-inserted well-known form, then the
  path-appended form, then the origin root — all built from the URL's path
  alone, never its query. When no document exists at any of those (every
  location answers 404 or 410), or the document names no authorization server
  (`authorization_servers` is optional
  in RFC 9728; its other fields — scopes, resource — are kept), the MCP spec's
  backwards-compatibility rule applies: the server's own origin is the
  authorization server, its RFC 8414 / OIDC document is fetched there, and the
  typed URL is the resource (`Discovered.LegacyOrigin`). A location the server
  itself advertised on the 401 and then could not serve, a well-known
  location that answered 5xx, timed out or returned malformed JSON, a probe
  that got no answer at all, or a document that names no authorization server
  *and* lacks a `resource` fleet can canonicalize (absolute, http(s), a host,
  no userinfo — the same bar every stored resource passes, deliberately looser
  than RFC 9728's https-only, fragment-free rule so development servers work),
  is an error, never a fallback —
  that is a modern server failing or misbehaving, not a legacy one. (A
  document that does name an authorization server is handled as before,
  whatever its `resource` says.) The probe reads only status and headers,
  so an event stream a server holds open is closed, not drained. The
  probe's `initialize` announces the same protocol revision as fleet's real
  transport (pinned by a test), and a session it happens to open is
  terminated before discovery moves on.
  Intercom, Plaid, Cartesia and GoCardless publish only that shape
  and could not be added before (#1006 catalog audit).
- **A document that names another issuer is accepted only when every
  endpoint in it is vouched for.** Five official vendors (DocuSign,
  ZoomInfo, Sprout Social, OVHcloud, Chargebee) name the MCP host as the
  authorization server and serve, from that host, a document whose `issuer`
  is another URL — a copy of the real server's metadata, a proxy in front of
  Okta, or a hybrid — so RFC 8414's issuer check refused all five.
  `mcpoauth.confirmProxiedIssuer` runs only as a last resort, after every
  metadata location failed the strict check, and accepts the document when
  each endpoint it names (authorization, token, registration, revocation) is
  either confirmed equal by the claimed issuer's own metadata or, when the
  resource named a bare host, on that host itself. Endpoint URLs compare the
  way URLs do — scheme and host case-insensitively, path and query
  byte-for-byte **with one documented exception: a single trailing slash is
  tolerated**, so `/token` and `/token/` are the same endpoint while `/token//`
  is not — so a "confirmed" endpoint cannot differ from the vouched-for one in
  casing alone. An endpoint must also be an absolute `http(s)` URL with a
  hostname: a relative one parses without error and normalizes to an empty
  origin, so two of them would confirm each other. An endpoint embedding
  userinfo is refused outright — `net/http`
  turns URL userinfo into a Basic `Authorization` header when the request sets
  none itself, so confirming one would dial it with authentication fleet never
  chose to send. An authorization server scoped to one tenant — by a path
  (`https://as.example.com/tenantA`), a query, a fragment or userinfo — gets
  neither leg on another tenant's terms: the only document that may vouch for
  it is its own ORIGIN-level one, the measured Chargebee shape — and only for
  a PATH-scoped one: the well-known lookup keeps just scheme, host and path, so
  a query-, fragment- or userinfo-scoped server would have its scoping dropped
  before any fetch, let an origin document self-confirm, and be silently
  replaced by the unscoped issuer; those get no fallback at all. A sibling
  tenant is self-consistent too, and accepting it would send the user through
  the wrong tenant's authorization endpoint. "Scoped" is read off the
  **escaped** path, so an issuer path of `/%2F` — which `url.Parse` decodes to
  `//` — stays a tenant rather than reading as a bare origin. Origins compare
  canonically throughout (lowercase scheme and host, the scheme's default port
  dropped, an IPv6 literal's brackets kept so the host/port boundary stays
  unambiguous), so a PRM or a copy spelling a host in mixed case or with an
  explicit `:443` still matches the endpoints it vouches for; paths and
  queries compare byte-for-byte, but for that one tolerated trailing slash. When the token endpoint turns out to be the claimed
  issuer's own, that issuer's document supplies
  `token_endpoint_auth_methods_supported` — a copy saying `none` against an
  endpoint whose owner requires a secret would otherwise open a secretless
  client — and fills in `scopes_supported` and `mfa_challenge_endpoint` where
  a trimmed copy left them out, since losing either costs the connection the
  refresh token the `offline_access` rule below exists to secure. A populated
  list is never overwritten (a proxy may offer fewer scopes than the issuer
  behind it), and a proxy's token endpoint is its own, so there the document's
  own values stand. The validated
  document's endpoints are what fleet dials (a proxy's registered clients only
  work with the proxy's endpoints), and its `Issuer` is recorded as the
  identity the vendor asserts. An endpoint belonging to neither party — a copy
  that borrows a real issuer's name but points the token endpoint elsewhere —
  is still refused (#1006 audit).
- **Dynamic registration asks to be a public client, and retries once as a
  confidential one if refused.** Of the official servers whose metadata lists
  no `none` method, the two met live registered fleet anyway — one returning
  a secret fleet stores and uses. A server that instead answers RFC 7591's
  `invalid_client_metadata` gets one retry with `client_secret_basic` (or
  `client_secret_post`) if it lists one — and with `client_secret_basic` when
  it advertises no list at all, which RFC 8414 §2 defines to mean exactly
  that, the same default the token endpoint already applies. The retry must
  come back with a `client_secret`: a confidential registration without one
  cannot authenticate at the token endpoint, so it is refused at add time
  rather than after a consent screen. RFC 7591 §3.2.1 also lets the server
  substitute the metadata it granted, so when the response names an effective
  `token_endpoint_auth_method` that is what fleet stores for the client — a
  server advertising both Basic and Post may register this client as post-only,
  and choosing Basic off the advertised list would 401 every exchange and
  revocation. A `none` echo does not narrow it, since fleet asks to be public
  first and a server may echo `none` while returning a secret anyway, and a
  granted method fleet cannot perform at all (`private_key_jwt`, an mTLS
  method) is refused at registration rather than falling back to the advertised
  list and failing the exchange after consent. The secret comes back encrypted
  at rest like any other.
- **Auth0 is asked for `offline_access`, like Entra.** An Auth0 tenant
  (recognized by its proprietary `mfa_challenge_endpoint`, or an
  `*.auth0.com` issuer) issues a refresh token only for that scope, which the
  resource's own scope list omits (Checkly). `Discovered.RequestedScopes`
  appends it when the server advertises it. Not generalized to "advertises
  `offline_access`": GitHub advertises it and refreshes without it.
- **Rotation-safe refresh.** Tokens are refreshed under a `SELECT … FOR UPDATE`
  row lock with a post-lock expiry re-check, persisting any rotated (single-use)
  refresh token in the same transaction. A dead refresh token marks the
  connection `needs_reauth` and the server is skipped — the run still completes.
  So does an access token that expires with **no** refresh token to renew it:
  the row used to stay `connected` while every turn skipped the server as
  "token unavailable" (#1006).
- **Google is asked for a refresh token; nobody else needs asking.** Most
  authorization servers issue a refresh token by default. Google issues one
  only when the authorize request carries `access_type=offline`, and only on
  the first consent for a (user, client) pair unless `prompt=consent` forces
  the consent screen — without both, a Google Workspace connector lived one
  hour and had to be reconnected by hand. `mcpoauth.FlowConfig.AuthCodeURL`
  adds both when the discovered issuer is `accounts.google.com`, and to no one
  else: `prompt` is an OpenID Connect parameter whose values another server may
  validate. A vendor with its own refresh-token contract gets its own clause
  there, keyed on the issuer.
- **Microsoft Entra ID: a templated issuer, and `offline_access`.** Entra's
  multi-tenant metadata (`login.microsoftonline.com/{common,organizations,
  consumers}/v2.0`) says `issuer: https://login.microsoftonline.com/{tenantid}/v2.0`
  — the literal template — because the tenant is only known after sign-in.
  The mix-up check (`mcpoauth.issuerMatches`) accepts exactly that shape:
  same https Entra host, same path, the template standing in for one of the
  three multi-tenant aliases. A tenant GUID in the PRM's issuer, another
  host, or the template anywhere else stays a mismatch, and the stored
  issuer is the PRM's real URL, never the template. Entra also issues a
  refresh token only when `offline_access` is requested, so
  `Discovered.RequestedScopes` appends it for Entra issuers that advertise
  it (the Microsoft-hosted Azure DevOps MCP server declares only its
  `.default` scope). Measured for #1006: without the first fix Azure DevOps
  could not be added at all; without the second it would have lived one hour.
- **A refused mount is recorded, not just skipped.** When the vendor's server
  answers the per-turn connect with HTTP 401 — a revoked grant, GitHub's
  "Revoke all user tokens", a key rotated on the vendor side — the connection
  is marked `needs_reauth` with the status in its detail, so Settings →
  Connections shows "Sign-in needed" immediately instead of after the
  token's natural expiry (eight hours, measured for #1006). Only a 401 marks:
  a 5xx, a timeout or a TLS failure says nothing about the credential. The
  transport reports such answers as the status plus the body's first line
  (`mcp.HTTPStatusError`) rather than a JSON decode error — unless the body is
  itself a JSON-RPC response, which wins at any size the 2xx path would accept
  (Google's Drive MCP server answers `tools/list` with HTTP 403 and a complete
  result when the project has not enabled `drivemcp.googleapis.com`; the mount
  succeeds, one log line notes the disagreement, and the tool calls that follow
  carry Google's real "the caller does not have permission").
- **Connections mount concurrently, and the result does not depend on who answers
  first** (`internal/agent/remote_mcp_mount.go`). Choosing seats and applying the
  8-connection cap stay sequential; only each connection's token, `initialize` and
  `tools/list` run at the same time, so a slow vendor delays a turn's first token
  by its own time rather than everyone's. Outcomes are recorded in connection
  order and the catalog is sorted by server name, so the tool list keeps the same
  bytes for the prompt cache. A connection that fails frees its slot for the next
  in line, in a second wave. One that fails, hangs or panics costs only itself,
  and a cancelled turn stops them all. Scheduled runs' connect retries overlap
  too: the shared allowance (`mcp.MaxConnectRetryBudget`) is charged for elapsed
  time, once.
- **A Microsoft 365 sign-in refused during a call is renewed there**, or ends in
  `needs_reauth`, a breaker for the rest of the run and a card in the chat:
  [`MS365-MCP.md`](MS365-MCP.md#a-sign-in-microsoft-refuses-during-a-call).
- **Refresh failures are classified, not lumped together.** The split decides
  whether the user is asked to do something, so it errs toward *not* bothering
  them (`mcpoauth.IsTerminalRefreshError`):
  - **Terminal** — `invalid_grant` (refresh token revoked/expired/already
    rotated), `invalid_client` (the AS no longer recognizes our client
    credentials), `unauthorized_client` (this client may not use the
    refresh grant) — plus GitHub's own spellings, `bad_refresh_token` and
    `incorrect_client_credentials`, which GitHub returns with **HTTP 200**;
    the token-endpoint parser reads an `error` member on a 2xx body too, so
    those classify instead of surfacing as an opaque "no access_token" that
    was retried every turn. Re-issuing the same request can never succeed, so the
    connection is marked `needs_reauth` with a reason naming the actual cause
    (`mcpoauth.ReauthDetail`, rendered in Settings → Connections) and the user
    reconnects — which re-runs DCR through the normal connect flow.
  - **Recoverable in place** — `invalid_target` retries without the RFC 8707
    `resource` parameter; `invalid_scope` retries once **without `scope`**.
    fleet stores the scopes it *requested* at connect time, and an AS may grant
    a narrower set; RFC 6749 §6 forbids refreshing a wider scope than was
    granted and defines an omitted `scope` as "identical to the scope originally
    granted". Without that retry a narrowed grant wedges the connection forever.
  - **Transient** — network failures and 5xx. The transaction rolls back and the
    next call retries; the connection is left connected, so a blip never costs
    the user a manual reconnect.

Scheduled tasks resolve the **task owner's email** (the orchestrator username)
to look up that user's connected servers, so a headless run reaches them with no
user present — as long as a valid refresh token exists. A headless run can't
re-prompt the user to log in, so a needs-reauth server is skipped AND surfaced
to the owner: a notice naming the unavailable connectors is prepended to the run
(visible in the task transcript) so the agent doesn't silently rely on missing
tools and the owner knows to reconnect.

---

## Tool-dispatch panic containment (#795)

fleet is a single-host process running interactive chat, scheduled tasks,
sandboxes, and workers together, and fantasy executes streamed tool calls in
unsupervised goroutines (a coordinator goroutine plus per-tool goroutines for
parallel calls) with no `recover`. So a panic in ANY tool — native, loader,
direct-MCP, or deferred-MCP — or in a policy gate, an output
guardrail, or an Observer callback would escape and terminate the whole
process; `internal/safe`'s per-goroutine recover in the runner/httpapi callers
is goroutine-local and cannot catch it.

Every tool fleet hands fantasy is wrapped in an **outermost** panic-containment
wrapper (`panic_containment.go`). A panic becomes exactly **one in-band tool
error result** — `err == nil`, so fantasy pairs one result to the call id and
the round continues instead of aborting the stream. Logs, Sentry, and
`panic_events` receive only an opaque incident id, a value-free panic class,
and non-content tool/run attribution; the recovered value and stack are
discarded before telemetry. The model sees only the incident id and a
**possibly executed** marker. Contained tool panics continue to suppress in-round
provider re-drive under ADR-0035/ADR-0065, even after the step finished.

Invocation-local phase state attributes policy/output failures and marks a
`RecordToolResult` attempt before calling it. Before-call, execution, and output
panics therefore receive one failed logical-tool policy record (including deferred MCP), while a
panic in the record hook itself is never retried. The run wraps its Observer
once, disables it after its first panic, and returns an ordinary opaque run
error only after Fantasy's tool goroutines settle. See
[ADR-0037](adr/0037-agent-tool-panic-containment.md) for the complete boundary.

---

## A stopped run starts no more tool calls

When a model step asks for several tool calls, fantasy dispatches all of them
(one after another, or in a goroutine each for a tool marked parallel, at most
five at a time) and checks the run's context only once the whole step has
returned. A **Stop**, the turn or task time limit, a lost lease or a shutdown
that lands while the step's first call runs therefore used to leave the rest
to run anyway. Calls that reach the sandbox or an MCP server failed on the
ended context, but in-process tools did their work regardless (`sleep`
recorded its park, a memory or note was written, a card was staged), so what a
Stop mid-step left behind depended on timing.

The first gate of `runGovernedToolCall` (`refuseAfterRunEnded` in
`tool_call_framing.go`, whose comment records why it sits there) now answers
every call that starts after the run's context has ended with a fixed error
result, `agentcore.NotRunRefusal`:

> Not run: the run ended before this call started, so it did nothing.

- **A scheduled run's own park counts.** `sleep` and `wake_on_event` end the
  run that called them: the runner's wake handler cancels the claim's context
  (`runner.wakeHandlerFor`). So a call after one of them in the same step is
  not run either, and the run parks once.
- **Paired, not dropped.** It is an in-band result like every other refusal,
  so each call still has exactly one result: in the turn's saved history, the
  session log and the chat stream, on both the interactive and the scheduled
  path. In chat, the next turn's model reads from that history that those
  calls did nothing.
- **Flagged, not matched by text.** The result carries a structured not-run
  flag: `RunEntry.NotRun`, `"not_run": true` on the `tool.result` frame (the
  `stopped-mid-step.sse` contract recording), `not_run` on the saved chat row
  (`agent.ToolResultContent`), on the run log's message (`LogMessage`), and on
  the Operations Center's live and replayed `tool_result` frames. Clients key
  on the flag. The text is only a fallback for a record without it
  (`web/src/app/shared/lib/notRun.ts`); transcripts keep it, so a change to
  the text adds a line there rather than replacing one. Crash recovery flags
  a call the same way when the turn journal shows it never dispatched, or
  holds this refusal as its outcome (a run that ended during the gates,
  below), and the stream shows no answer for it (or only this one). A call
  a gate answered during the turn (a hook or policy block, a validation
  refusal) never dispatched either, but it stays the failure it read as
  then.
- **Seen by nothing else.** No `pre_tool_use` or `post_tool_use` hook runs, the
  policy neither admits nor records the call (it uses no tool budget), and the
  journal writes no intent or outcome for it. The run ends cancelled as before,
  so the refusal does not feed the tool-error streak. Its `tool.call` span is
  marked `fleet.tool.not_run` and is not a `tool_error`.
- **Or ended during the gates.** A run can also end while a call's gates run:
  its `pre_tool_use` hooks (a sandbox exec the Stop kills), the policy gate,
  validation, or the journal's intent write. `runGovernedToolCall` checks
  again after the hooks and just before the call, and such a call is not run
  either, with the same flagged result, whatever the hooks decided (a hook the
  Stop cut short is not a hook block). The gates it reached have seen it: its
  `pre_tool_use` hooks ran, and past them the policy admitted it and the
  journal holds its intent. So the policy hands back what it reserved (an
  identical `send_email` is not refused as one already running) and records
  no result, the journal records the refusal as the intent's outcome (else
  crash recovery would pair the intent with "may have run"), and no
  `post_tool_use` hook runs. An intent write that the run's end itself cut
  short is the run's end, not an unavailable journal: the call is not run in
  the same way, rather than refused with the journal's failure text.
- **Or ended while a gate staged it.** The chat stager writes a card, a
  notify-mode record or an Autonomous receipt on the turn's context, so a
  Stop that lands while it writes fails the write. The gate used to answer
  with its stage-failure text ("could not stage it for user approval
  (context canceled). Ask the user what to do.") and log an error, so the
  next turn's model read a failure to report. Now the gate notes that the
  run's end caused it (`noteStageFailure`), logs it at info, and the framing
  answers the call as not run. A card that was staged before the Stop is
  pending, and the call keeps the text that says so.
- **A record the gates wrote is corrected.** Some admissions write a record
  before the call runs: a notify-mode tool's record, and Autonomous mode's
  receipt (`RecordedSentinel`) from the send, bash, browser,
  connector_studio, chat_patrol or critical-tool gate. Each says the action
  is running without asking: a `chat.approvals` row resolved approved, its
  outcome not recorded yet and its text opening "Running without asking"
  (`ResolveApprovalAsRunningRecord`), a live card that says so, and an entry
  waiting for the call's result (`notifyRecordedCalls`). Its result or its
  refusal settles it; a record still running when the process stopped is
  settled at the next boot as outcome unknown, never ran
  (`RecoverStrandedApprovals`).
  Undoing an admission used to hand back only the `send_email` payload held
  in flight, so a call refused after admission left the record saying it
  ran. Now every refusal after admission (the run's end, the tool's argument
  check, a failed intent write, a later gate in the chain, a panic in any of
  these before the call ran) tells the record,
  by tool call id, tool and input, with the text the model reads
  (`ActionRefusalRecorder`, `releaseAdmittedToolCall`,
  `releaseGateAdmission`), and drops the waiting entry. The gate chain
  undoes the admission of any gate that wrote a record, not only the send
  gate's (`runGateChain`): each recording gate says whether it wrote one for
  this call (`toolGate.record`), so a parallel call under the same id that
  writes its own record meanwhile cannot make the chain think this call
  wrote one. The gates count the admissions that wrote
  a record per exact call (id, tool and input), and a call that starts takes
  its count, so only a call whose own admission wrote a record has one
  corrected: a provider that reuses a call id cannot have a later call's
  refusal rewrite the record of one that ran.

  The chat stager names its records by the same id, tool and input, so a
  refusal rewrites the row of its own call and no other. It rewrites that
  row once (`SetApprovalRecordRefused`: `is_err` set, no history appended,
  on a context the turn's end does not cancel) and tells the live card
  (`tool.action_record_settled`). The row's text becomes `"Approved without
  asking. "` and the refusal: the approvals table has no mode column, so
  that prefix keeps it a record for every reader (`isNotifyRecordResult`; a
  display marker, not proof, as docs/APPROVAL-CARDS.md says), and its card
  keeps the record's muted chrome. A row whose text is exactly that prefix
  and `NotRunRefusal` carries `not_run` in its outcome flags, so the card
  says **not run** (an email's says **Not sent**); any other refusal reads
  as the failure it is. The row keeps status `approved`, the consent the
  mode gave; the outcome flags say what happened.

  A recorded call that runs is settled by its own result: the framing hands
  the result over by call id, tool and input (`recordPolicyToolResult`,
  `handOverRecordResult`, deferred so a panic in the policy's own record
  still settles it once), with the policy's reading of it
  (`classifyActionResult`, the one `recordToolResult` accounts the call
  by). A success is marked ran (`SetApprovalRecordRan`, the text now
  opening "Ran without asking", and `tool.action_record_ran` to the live
  card). A failure, including a clean answer whose payload reports one, is
  marked failed, the text saying it ran (`SetApprovalRecordFailed`). An
  outcome the policy cannot read as either (a transport failure after the
  request may have gone out, a provider 5xx, a timeout marker, a contained
  panic in the call: `callOutcomeUnknown`) is left unrecorded (`is_err` NULL,
  `SetApprovalRecordOutcomeUnknown`), its text opening "Ran without asking,
  outcome unknown", and reads as `execution_unknown`: no ✓, and not
  "failed", since a retry could act twice. The markers are read as the send
  guard reads them for an email tool. For any other tool, a bundle server's
  unknown-outcome code (`*_outcome_unknown`, `*_ambiguous_transport`) and a
  create's "the record may exist" answer (`ambiguousCreateOutcome`) are read
  anywhere in the result, and the timeout and dropped-connection words
  wherever they end a word, so `upstream_timeout` is unknown and an argument
  error naming `timeout_seconds` is a failure. A panic in fleet's own checks
  before the call ran (`recordRecoveredToolFailure` in the policy phase) is
  accounted as a plain failure (with `NotRunCheckFailedRefusal` as its
  result, so a send held in flight is handed back rather than kept as "may
  have been sent"), and the record this call's own admission wrote is told it
  was not run (`releaseUnrunCall`): one whose count is still there, or that
  the call took when it started (`admittedCallRuns`, noted on the panic
  state). Another call under the same id, tool and input keeps its record.

  A record row the turn's end (or a store error) left unresolved is
  declined rather than left as a pending card anyone could approve
  (`abandonRecord`), flagged `not_run` on reload, so the web and API
  clients read it as not run rather than as a person's decline (the terminal
  and ACP clients do not show resolved record rows). When the write that left it
  unresolved had in fact committed, the decline finds nothing pending, and
  the row is rewritten as refused instead (not run). The gate holds the
  orchestration lock while the stager writes, as it does while any card is
  staged. Each settling write is bounded at 10 seconds
  (`recordWriteTimeout`), and `abandonRecord`'s decline and fallback share
  one such bound, so a slow database can hold the turn's other gates for up
  to 10 seconds after the failed write itself.
- **Drawn as not run.** The web chat draws such a call's chip as a neutral
  chip tagged **not run** rather than in the danger colour, live and after a
  reload. The Operations Center log shows the step as **Not run**, neither
  ringed in the step strip nor counted under **Errors**; the admin chat
  transcript, `fleet chats show`, the terminal client, the chat's Markdown
  and HTML exports, a run's Discuss digest and the transcript a "save to the
  prompt library" draft is written from say "not run" too.
  ACP has no such state, so an editor sees the call as failed.
- **Not an interrupt.** A call that had already started is not cut short: it
  sees the ended context and stops as its own code allows (the sandbox kills
  its exec, the broker abandons its send, an in-process tool finishes).

### A call that was running keeps its result

A call that was running when its run ended has run, and its result is kept:
in the turn's history, the session log, the stream and the turn journal, and
in chat the next turn's model reads it. So what settles that result after the
call returns does not run on the ended context. It runs on one that keeps the
call's values but not the run's cancellation (`settleContext` in
`settle_context.go`, whose comment records why).

On a live run each step keeps the time limit it had:

| Step | Time limit on a live run |
|------|--------------------------|
| The workspace guardrail's screen of the output | the detector's 5 s (`guardrail.CheckTimeout`) |
| `post_tool_use` hooks, one after another | each hook's `timeout_seconds` (30 s by default) plus 5 s |
| The screen of the hooks' fragment | 5 s |
| Staging an over-limit result as a workspace artifact | none of its own: the run's, and each sandbox file op's |
| The turn journal's outcome write (chat only) | the chat writer's own: three tries of 5 s; agentcore adds 20 s as a backstop |

Once the run has ended, the first four steps also share **one budget of
10 s** for the call (`afterRunSettleBudget`, twice the detector's limit),
each step still within its own limit. It is counted from the later of the
run's end and the call's return, so a call that returns long after a Stop
still gets all of it. The journal's outcome write is outside it: a lost
write fails the turn's terminal commit, so it keeps its own limit. The
other steps after a call take no context, or use only its values: secret
and PII redaction, the policy's result record, the span's end, the
`tool.result` frame and the chat's `tool_call_log`.

What that adds, at most, for each call, after the call itself returns:

- **On a live run:** 5 s, plus the post_tool_use hooks' limits added up
  (35 s each by default), plus 5 s, plus the staging, plus in chat the
  journal write (about 15 s if every try times out). This is unchanged; only
  the context it runs on is new.
- **Once the run has ended:** 10 s, plus in chat the journal write. Only the
  calls already running settle: the rest of their step is not run (above),
  and calls of a parallel tool settle side by side, so a step adds that once.
- **At shutdown:** after `FLEET_SHUTDOWN_GRACE_SECONDS` the runner pool
  force-cancels its in-flight tasks and waits for them without a limit of
  its own (`runner.Pool.Run`), and fleet asks systemd for the grace plus
  30 s (`stopNotifyPayload`). A force-cancelled task's running call ends as
  its own code allows (the sandbox kills its command, the broker abandons
  its MCP call, an in-process tool finishes), then settles within the 10 s.
  Scheduled runs write no turn journal.

Before this, the passes that call out ran on the ended context and failed on
it (the chat journal writer already ignored the context and bounded its own
writes; it now gets one the run's end does not cancel, so the contract no
longer depends on that):

- **The guardrail.** The detector failed, so in `block` mode the result became
  `[BLOCKED: workspace content guardrail]` with `is_err` set. A write that had
  completed then read as failed everywhere at once: the policy recorded a
  failure (a critical write stayed undischarged, and a `send_email` that went
  out was not recorded as sent), the journal stored the notice, and the next
  turn's model could retry a write that had already happened. A call that
  failed lost its own error the same way, including the "(not sent)" an MCP
  error carries.
- **The hooks.** `post_tool_use` hooks did not run, so a hook that audits
  every call missed one that ran, and its `hook.decision` event read as a
  timeout.
- **The artifact.** An over-limit result was not staged, so its envelope told
  the model to re-run the tool instead of naming the file with the full
  output.

What did not change:

- Every result is still screened. A detector that fails on its own, with an
  error or by running past its limit, still blocks the text in `block` mode
  and lets it through in `observe` mode. Only the run's end is no longer read
  as a detector failure.
- **No new sandbox for a run that is over.** A Stop that kills a command
  running in the run's sandbox poisons the sandbox (#796): the call's own
  `bash`, `run_python` or file operation, a `download_url`'s streamed write,
  or another call's or hook's command (a call of a tool not marked parallel
  can run while parallel ones still do). Within a run, a poisoned sandbox is
  replaced by a fresh one for the next call, but never for a run that has
  ended: the settle context tells the sandbox which run the work is for
  (`sandbox.WithRunContext`), and `backend` refuses then, as it does for a
  caller whose own context is done. So after such a Stop every call still
  settling has its `post_tool_use` hooks fail at once (their `hook.decision`
  events read as exec errors), and an over-limit result keeps the envelope
  without an artifact. A `download_url` whose stream failed aborts its
  partial file the same way (a later streamed write sweeps it), and
  `TestNoDetachedContextReachesTheSandboxWithoutItsRun`
  (`internal/sandbox`) refuses a detached context handed to the sandbox
  without its run.
- The gates before a call (`pre_tool_use`, the policy, the journal intent)
  still run on the run's context, and a call whose run ends before or while
  they run is not run (above).
- These steps run on their own context always, not only after the run has
  ended, so a Stop that lands while one of them runs does not change the
  result either.

Tests: `internal/agentcore/run_ended_refusal_test.go` (sequential, parallel,
a call waiting for a parallel slot, a scheduled `sleep` after a stop, a call
after the run's own park, the span, the framing directly, and a run that ends
during each gate), `internal/agent/stop_mid_step_test.go` (the chat Manager
and the scheduled Agent), `internal/agentcore/run_ended_settle_test.go` (a
call that ran: its result through `Run` in both modes, a native error, an MCP
answer and an MCP call that was not sent, the guardrail's fail modes, a
`post_tool_use` hook, an over-limit artifact, the shared budget, when it
starts, and the live-run limits), `internal/sandbox/poison_test.go` (no
replacement for a run that has ended) and `internal/store/turn_journal_test.go`
(crash recovery of a journaled not-run outcome).

### The run's end is not a step's failure

The same rule holds before the first call and around the loop: a step that
the run's end cut short is reported as the run's end, never as the step's
own failure, and counts no failure in metrics or logs.

- **The ingress guardrail.** A Stop (or a time limit, a lost lease, a
  shutdown) that lands while the detector screens the run's messages ends
  the detector's request. That error used to be judged like a detector
  outage: in `block` mode the run failed as a guardrail block
  ("detector unavailable"), which a scheduled run wrote into its transcript
  as its fatal error and the runner could report as an application failure,
  and in either mode a `detector_error` was counted and logged as an error.
  Now `screenSeedMessages` reads a detector error on an ended context as the
  run's end, and `Run` returns the cancel every other end of the run returns
  (`cancelledBeforeStart`). A detector that fails while the run is live still
  blocks in `block` mode. The screen of a call's output keeps its own rule
  (above): it runs on the settle context, and only its own deadline counts.
- **`user_prompt_submit` hooks.** A Stop kills the hook's command, and an
  enforce hook cut short failed closed, so the run failed as a hook block.
  It now ends cancelled whatever the hooks decided.
- **Hook audit.** A hook whose command failed because the context it runs on
  ended records `error_class: run_ended`, not `timeout`. Its outcome is still
  a failure (an enforce hook fails closed); the callers that gate on it check
  the run's end themselves.
- **The end-of-run verifier.** A scheduled run stopped while the verifier
  judged it is not a verifier outage: the call is not retried, spends no
  check, logs no error and sends no "could not produce a valid verdict"
  repair nudge, and the run ends cancelled. Before, the check was spent and
  the nudge went into the transcript.
- **The finalize hook** (the interactive forced summary) cut short by a Stop
  is logged at info, not as a hook error; the turn ends cancelled as before.
- **Autonomous receipts.** A receipt the turn's end stopped the stager from
  writing is logged at info, not as a failed record.
- **The last round's finish gate.** A finish gate the run's end cuts short
  refuses the finish (a verifier stopped mid-judgement answers "not done").
  In any round but the last, the next round's top then ends the run
  cancelled. In the last one the loop ended there and failed the run as
  having used up every enforcement round (`ErrMaxEnforcementRounds`, a
  "[fatal] … exceeded" line). The round cap now checks the run's context
  first (`roundCapResult`) and ends the run cancelled.
- **Scheduled `[fatal]` lines.** An error `Execute` returns once the run's
  context has ended (the terminal structured-output call a Stop cut short,
  for example) is still returned, but it writes no `[fatal]` transcript line
  and no error log: the runner reports the run's end, as chat's
  `failedTurnResult` does a turn.

What is unchanged: a failure while the run is live (a detector outage, a
hook timeout, a store error, a verifier outage) is the failure it always was,
and a scheduled run's error on a live context still writes its `[fatal]`
line. A failure the run's end causes later, outside these steps, is left to
the driver: a chat turn whose context has ended ends as stopped whatever
error `Run` returned (`failedTurnResult`), and the scheduled runner
attributes a run whose context ended to the Stop, the time limit or the
shutdown before it reads the error.

Tests: `internal/agentcore/run_end_misreport_test.go` (a Stop during the seed
screen in both modes and in `observe` mode, during the `user_prompt_submit`
hooks, during a stage write, a proposal's stage and an intent write, and in
the last round's finish gate; a recorded call, a send or a bundle critical
tool recorded as an Autonomous receipt or a notify-mode record, refused after
admission by the run's end, its argument check, the journal or a later gate),
`internal/agentcore/notify_mode_gate_test.go` (every record is handed its
call's result), `internal/agent/verifier_run_end_test.go` (the verifier and
the `[fatal]` line), `internal/httpapi/approval_record_refused_test.go` (the
record row, the reload's flags and the live event on the real store, for a
refusal and a failure; a record row left unresolved; records under a reused
call id) and `internal/store/approval_record_refused_test.go`.

---

## The `send_email` duplicate guard

Within one chat turn, or one scheduled run, fleet refuses a `send_email`
(any `send_email` or `*_send_email` tool) whose payload is identical to one
it has already handled. "Identical" means the same fingerprint: normalized
recipients, subject, body and attachment set, or the raw arguments when
those fields are missing. The guard keeps three records:

- **Sent.** A payload is recorded as sent after its call came back cleanly
  and reported no failure: no error payload, no `"success": false`, and no
  provider `status_code` outside 2xx. A server that answers without a
  `status_code` counts. In chat, an identical call after that is refused with
  `identical send_email payload already sent in this turn`. In a scheduled
  run it is refused with the duplicate-send suppression text, which also
  counts the send as done for the run's audited commitments.
- **Running.** A payload the gates let through is held as running until its
  result is recorded. An identical call made while it runs is refused with
  `an identical send_email is already running`, and the refusal says this
  call sent nothing. This is what stops two identical calls made at once (a
  bundle can list its send tool in `parallel_safe_tools`) from both sending.
  It applies to every way a send runs without a card: session pre-approval,
  conversation auto-approve, an Autonomous-mode self-addressed send, a
  transport with no approval UI, and an audited scheduled send.
- **May have been sent.** Any failed send that fleet does not treat as not
  delivered (below) is held as "may have been sent". That covers a transport
  error after the request may have reached the server (a timeout, a dropped
  connection, a server that died mid-call, including one whose restart then
  failed), a provider `status_code` of 500 or above (a 502 or 504 from a
  gateway, say), a result carrying an unknown-outcome or timeout marker
  (`*_outcome_unknown`, `*_ambiguous_transport`, fleet's `outcome is UNKNOWN`,
  `timeout`, `timed out`, a reset or aborted connection), and a contained
  tool panic. An identical call is refused for the rest of the turn or run.
  The refusal says the earlier email may have been sent or may have failed
  before sending, that this call was not sent, and not to send it again or
  reword it to look different. In chat it asks the model to tell the user to
  check their inbox, the sent folder or the Outbox: if nothing arrived, the
  user asks again in a new message, and the next turn starts without the
  record. A scheduled run cannot ask, so the refusal tells it to say in its
  answer that delivery is uncertain and, if the send is still owed, to end
  with `confirm_audit(success=false, …)` saying so. The refusal counts
  nothing as done. Finish enforcement stops demanding one owed `send_email`
  for each send in doubt, and still demands any further owed email, whose
  content differs: it asks for the rest of the owed work and then that
  abort. An aborted email-last run whose summary email is in doubt is not
  pushed to send another one. A new run of the task starts without the
  record.

A failed send that fleet treats as not delivered leaves no record, so an
identical retry in the same turn goes out. That is:

- a provider that answered with a refusal: a 4xx `status_code` in the
  result, or an error payload or is-error answer with none of the markers
  above;
- an MCP server that received the call and refused it with an HTTP 4xx
  (422 invalid arguments, 429 rate limited, …): the HTTP transport's typed
  status marks the error refused, the out-of-process credential broker
  carries that mark across its boundary, and the model sees
  `Error calling <tool> (refused by the server): …`. A 5xx from the server
  stays "may have been sent";
- an MCP call fleet knows never reached its server. The code that knows marks
  the error where it is raised, and only that mark counts; no error text is
  read for it, since an HTTP server's error body can say anything. Marked
  this way: a stdio write that failed before the call's deadline, a stdio
  transport already poisoned by an earlier cancelled call, a server that was
  not found or had been retired, a tool not found, a call cancelled or out of
  time while it waited for the server, a stop before send, and, in the
  out-of-process credential broker, a closed scope or a request frame that
  was never written. The model sees these as
  `Error calling <tool> (not sent): …`. A stdio write the deadline
  interrupted counts as "may have been sent": part or all of the request may
  have reached the server. A restart's own failure never makes the tool
  request count as not sent;
- a call refused before dispatch (`MCP call not sent: …`, an attachment that
  could not be prepared);
- a call refused after the gates but before it ran: one whose arguments fail
  the tool's own check, or whose intent could not be written to the turn
  journal.

A call staged as an approval card has not run in the turn and holds nothing
either. The gates after the send gate never refuse a send
(`TestGateChains_LaterGatesPassEmailThrough`); if one did, the running
record would be handed back.

The limit of three sends per turn (per run when scheduled) is separate and
unchanged: it counts sends whose provider answered with a 2xx `status_code`.

What it does not do: the records live in memory for the turn or run. Only
`send_email` is covered; `send_template_email` is not deduplicated. Leaning
towards "may have been sent" can refuse a retry that would in fact have been
safe, for the rest of the turn: it leans towards refusing a retry rather
than risking a second send.

---

## Per-persona tool allowlist (least-privilege by role)

Different personas have different roles and risk surfaces. A `code-reviewer`
persona that can send email, or an `executive-assistant` that can run arbitrary
shell commands, violates least privilege. The **per-persona tool allowlist**
(#294) lets the bundle manifest declare, per persona, which tools that persona
may see — Gate-4, layered on top of the server opt-in (Gate-1), the per-server
tool allowlist (Gate-2), and the per-task credential allowlist (Gate-3).

Declare it in the manifest's `personas:` block (the persona `name` matches the
basename of its `personas/<name>.yaml` file; a chat or task that names the
persona as `code-reviewer.yaml` or `sub/code-reviewer` gets the same entry,
since both load that file):

```yaml
personas:
  - name: code-reviewer
    tool_permissions:
      allow:
        - bash
        - run_python
        - mcp:filesystem/*
      deny:
        - mcp:email/*
        - send_email
  - name: executive-assistant
    tool_permissions:
      deny:
        - bash
        - run_python
```

Pattern syntax (matched against the fantasy tool name — a native name like
`bash` or the `mcp_<server>_<tool>` form discovered MCP tools register under):

| Pattern | Matches |
|---|---|
| `bash` | the native tool named `bash`, exactly |
| `mcp:server/tool` | one MCP tool (→ `mcp_<server>_<tool>`) |
| `mcp:server/*` | every tool from one MCP server |
| `prefix/*` | any tool whose fantasy name has that prefix |
| `*` | every tool |

Resolution rules:

- **No `tool_permissions` block (or both lists empty)** → no narrowing; the
  persona sees every tool the earlier gates already permit (backward compatible —
  the generic bundle ships no `personas:` block, so behaviour is unchanged).
- **`allow` non-empty** → default-deny: only matching tools are offered.
- **only `deny`** → default-allow: every tool except matching ones is offered.
- **Deny takes precedence** when a tool matches both lists.

**This gate can only NARROW, never widen.** The filter runs over the tool list
that already survived Gates 1–3, so a tool a persona's `allow` names but that the
server or credential gates already dropped never reappears — the allowlist
subtracts from, but can never add to, what the run was already permitted to
offer. Enforcement is at **tool registration, before the first LLM call**: a
suppressed tool never enters the model's tool list (a tool the model cannot see
cannot be hallucinated into a call). Each suppressed tool emits a
`persona_tool_blocked{persona, tool, reason}` observer event for the audit
trail. **Credentials are unaffected** — they stay host-side, brokered
out-of-process; this gate only decides which tool *schemas* are advertised.

---

## Scheduled execution: sealed by default

A scheduled task's `bash` / `run_python` execution sandbox runs with **no
outbound network egress** (`--network=none`) by default — the same seal the
interactive lockdown path applies. Unattended runs have no human on the loop, so
the safe posture is the default: a scheduled task cannot fetch arbitrary URLs,
`pip install`, reach host-local services, or exfiltrate unless you opt it in.

To let a specific task's sandbox reach the network, set `allow_network: true`
on the task (the **Allow network egress** toggle in the task-create form, or the
`allow_network` field on `POST /tasks`). The default is `false` (sealed); the
opt-in is per-task, so one task needing egress does not open up the rest. This
governs only the execution sandbox's `--network`; it never affects credential
brokering, which always stays host-side.

---

## Dead-letter queue (#253)

A scheduled task retries on transient failures up to its `max_retries` budget
(the backoff curve + which failure classes retry come from the per-task
`retry_policy`, #201). Once that contract reaches a **terminal** failure — either
a transient failure with the retry budget exhausted, or a non-retryable
(deterministic) failure — the runner routes the task to a distinct
`dead_lettered` terminal status instead of bare `error`, so the exhausted task is
**reviewable and replayable** rather than silently failing. The row records when
it was quarantined (`dead_lettered_at`), the final attempt's failure message
(`dead_letter_reason`), and the total attempts made (`dead_letter_attempts`). The
runner is the only writer of this status; a self-reporting worker cannot set it.

`error` is preserved for the **non-final** failure cases it always covered —
per-attempt failures that will retry, an interrupted run (shutdown grace
expired), and a panic during execution.

Review and replay are operator actions on the box, via the admin CLI:

```sh
fleet sched dlq list [--tag <tag>] [--limit N] [--offset N] [--json]
fleet sched dlq replay <task_id>   # reset to pending; the scheduler re-runs it
fleet sched dlq replay --prompt-file <file> <task_id>   # the same, with a corrected prompt
```

A replay whose prompt has a malformed EXECUTION REQUIREMENTS line is refused
(exit 1, a refused write), because it would dead-letter again. `--prompt-file`
replaces the prompt
(validated) in the same reset, which is how a chain parked by such a line resumes
(ADR-0073).

`replay` resets the same task to a fresh pending slate (`attempt_count = 0`, the
dead-letter columns cleared) and the normal claim path re-runs it. If the task
is **recurring**, dead-lettering does **not** end the schedule (ADR-0070): the
next occurrence is spawned after the quarantine commits, the same way a
success or error does. Two consecutive dead-lettered occurrences park the
chain instead — `recurrence_parked_at` is stamped, no successor is
inserted, and replay is how it continues. Replay of a row that already
spawned (not parked) keeps the spawn credit claimed so the replayed run
cannot fork a second chain.
Cancel still ends the chain. This spawn applies to dead-letters **after**
the upgrade; existing `dead_lettered` rows are settled at migrate time and
are not auto-resumed. A chain parked before the upgrade continues only if
an operator replays it.

Lease recovery dead-letters two more kinds of row: a task that crashed the
process on every attempt past its retry budget (the crash-loop guard), and a
run that finished but whose outcome never reached the row (the database was
unreachable, or the server stopped first). That run is not run again,
because its side effects may already have happened; see
[MAINTENANCE.md](MAINTENANCE.md#when-a-runs-outcome-cannot-be-written).

Entry into the DLQ also increments the
`fleet_dead_letter_queued_total{reason}` counter. The reason is a bounded
class: `retry_exhausted`, a non-retryable failure's class, `lease_recovery`
(the crash-loop guard) or `outcome_unrecorded`. It is deliberately not a
per-task label, to avoid unbounded metric cardinality. Dead-lettered tasks
are **not** subject to the automatic retention sweep — quarantine is for
review, so a DLQ task persists until it is replayed (or explicitly removed).

---

## Published output artifacts (#204)

A scheduled run's agent can mark files it produced in the workspace as **named
output artifacts** via the `publish_artifact` tool — a *curated* manifest of
deliverables (the report, the processed dataset, the rendered document),
distinct from the raw per-run workspace the file-browser endpoints already
expose. The agent writes a file, then publishes its workspace-relative path with
an optional description; the tool validates the path stays inside the workspace
(no traversal / symlink escape) and names an existing regular file, then records
`{name, path, description, size}`. It never reads, copies, or moves the bytes —
the file stays in the workspace.

The tool is **scheduled-only** (assembled beside `create_task` / the metadata
tools) and **ungated**: it can only record files in the run's own workspace,
which the operator can already browse, so it grants no new access. A per-run cap
bounds the manifest; re-publishing a path updates it in place.

The manifest is persisted on the run's **success path**, under the held lease,
just before the terminal transition (riding a running-status update like the
structured-output capture, #244) into a nullable `artifacts` JSONB column. The
column is deliberately excluded from the task upsert, so a later status update
cannot clobber it. `GET /tasks/{id}/artifacts` returns the manifest (404 when the
run published none; 409 while non-terminal); each entry's path is downloadable
via the existing workspace file endpoint. Because the manifest indexes the
creator-private workspace (#287), the endpoint is gated to the task's **creator
or an admin** — the same ownership check as the workspace file endpoints, not the
looser task-visibility used by `/output`. A re-run (lease recovery) clears the
prior attempt's manifest, so a task only ever serves the artifacts of its
latest, successful attempt.

---

## Conversation memory auto-indexing (#234)

fleet's long-term memory grows when the agent calls
`propose_memory` (only when the user asks for something to be remembered), when a user `POST`s a memory, or through the post-turn
memory auto-indexer. With
**`FLEET_MEMORY_AUTOINDEX_ENABLED=true`** (default **true**), the message a user
typed is mined after the turn for **durable, reusable facts** — preferences,
identity, standing rules — by a short-lived cheap-model call
(`FLEET_MEMORY_MODEL`, defaulting to the metadata/title-model chain), the same
host-side pattern as auto-titling. `FLEET_MEMORY_AUTOINDEX_ENABLED=false` or the
Admin → Features toggle turns it off.

It **writes no memory live**, except a preference, standing rule or identity the
person stated, saved with an Undo unless they turned that off ([ADR-0128](adr/0128-a-person-may-let-fleet-save-their-own-preferences.md)).
Extracted facts are surfaced as memory **proposals** through the exact seam the `propose_memory` tool uses — a
`memory.proposed` SSE card the user Saves or dismisses — so the human stays on
the loop. Extraction runs on the already-detached post-turn goroutine (its own
LLM-call budget, errors swallowed).

It reads the user's message only, never the assistant's reply or tool output,
and only on turns a person typed: webhook, patrol, approval-resume and
administrator turns and `show_ui` form submissions are not mined. Each fact must
quote the message, which fleet checks. Facts already saved, suggested or
dismissed are not suggested again, a person can turn suggestions off for
themselves, and there are limits per turn and per
conversation, checked before the model call. The rules and their limits are in
[MEMORY.md](MEMORY.md#automatic-suggestions).

---

## The self-audit protocol is named only when the bundle ships it

The finish nudge ("Before finishing: read protocols/self-audit.md and audit
…"), the `BLOCKED: … requires audit first` text and the typed-declaration
rejections point the model at the bundle's self-audit protocol. That reference
is now resolved per run from the filesystem: the chat manager and the
scheduled runner call `agent.AuditProtocolRef(protocolsDir)`, which returns
`protocols/self-audit.md` when the bundle's protocols directory contains
`self-audit.md` and `""` otherwise, and hand it to the policy
(`SetAuditProtocolRef`). Without the file the texts still demand the audit and
`confirm_audit(...)`, just without naming a file — a bundle that shipped none
had a run's fallback model take the old wording literally, look for the file,
find nothing, and abort a finished report as FAILED / INCOMPLETE. Embedders that never set it keep the default
wording.

## The scheduled end-of-run verifier

**Which model judges.** The verifier judges with the run's own model (the one
trusted to do the work), or with `FLEET_VERIFIER_MODEL` when an operator sets
one. The task's fallback model is only the retry for a verifier call that
produced no verdict (#1602's one retry), and only when it differs from the
judging model. Until 2026-10 the verifier judged with the fallback model: a
model picked per task for availability, so a run's pass/dead-letter verdict
came from whatever model its author chose to fail over to. When the verifier
runs is unchanged: a run with a fallback model (the task's or
`FLEET_TASK_FALLBACK_MODEL`) or a `FLEET_VERIFIER_MODEL` is verified; a run
with neither is not. The aux-usage record names the model that actually
judged.

Scheduled runs layer an extra host-side LLM re-check on top of the shared
audit/finish enforcement. When the scheduled policy clears a run, the
`runEndOfRunVerifier` runs on the run's own model — or on `FLEET_VERIFIER_MODEL`
when an operator sets one — (host-side creds — the verifier's model call is just
another host LLM call) over three inputs — the
original task text, the bounded redacted tool-execution summary, and the run's
**final response** (the closing assistant message) — and returns any missing
required actions, which the loop turns into a repair round before it
is allowed to finish. The final response matters because a task step phrased
"report/summarize/state X" is fulfilled in that closing message, not in a tool
call: without it the verifier can never see the report, re-demands it on every
check, and a run that did the work and said so still dead-letters as
`ErrCompletionUnverified`. The core hands the policy the closing text of the
round that just ended before each `CanFinish` consultation (the
`RoundFinalTextReceiver` seam), because the session log only gains the closing
message after `agentcore.Run` returns. The policy judges the run's *answer*:
when a model gate sends an answered round back for repair, that round's text
stays part of the answer and the repair round's text is appended, and the
policy hands the same composition back as the run's final text
(`RunAnswerProvider`), so the gates judge exactly what the task result
carries. A round the audit/finish enforcement refused is superseded, never
appended. For tasks with an output
schema this is the round's free-form closing text: the terminal
structured-output phase runs after the gates and the JSON it persists is
schema-validated there, not judged by the verifier (the draft is what carries
the prose the task asked to be reported). The text is bounded (8,000
chars, head+tail) and presented
as evidence, never instructions, and when a run leaves no assistant text an
explicit `(no final response text)` marker stands in so a genuinely missing
report stays flaggable. Tool-backed deliverables (email send, deal creation,
page write, file upload, ...) still require their tool call — a prose report
never substitutes for one. Repairs are checked again, up to three verifier calls in
total — the cap counts every verification, including the re-check a
reviewer-forced repair triggers, and a repair that cannot be re-verified
within the cap ends the run unverified rather than extending it. Missing
actions keep completion blocked; the third check that still reports them
returns `ErrCompletionUnverified` through the core without asking the model to
abort. A verifier call that produced no verdict is retried once after a short
pause (#1602). If the retry fails too:

- **An outage** (timeout, provider failure), after this run's own
  `confirm_audit` passed, with at least one critical tool that executed
  successfully and no failed critical attempt that a later success did not
  supersede. A failure is superseded only by a later *success* (a failed retry
  proves nothing): of the same tool, unless its records (`deal_id` /
  `deal_ids`) provably miss one the failed call targeted, or of a declared
  alias twin on the same server (`critical_tool_aliases`), so a failed inline
  create of a deal followed by a successful upload of that same deal counts as
  landed. Later successes resolve a failure once they have written every
  record it targeted, in one call or several (a batch retried piecewise). A
  twin counts only when it proves its records: both calls' recorded
  arguments must be complete (nothing dropped from the verifier's evidence),
  and both must name their records through the record-binding keys the audit
  gate uses (`deal_id` and its siblings, or a `deal_ids` set).
  Agreeing on other arguments (a `dry_run` flag, a page slug) proves nothing,
  so a twin that names no such record, or whose evidence is incomplete, or a
  tool exposed under its bare suffix with no server prefix, leaves the failure
  standing. The same twin on another server or client variant is a different
  action. Page twins addressed only by slug never supersede each other, by
  decision: fleet trusts only the record-binding contract, and does not
  special-case one server's identifier.
  The run succeeds with a `completion_unverified_verifier_error` warning,
  recorded in the session log and at the head of the task's terminal message,
  instead of dead-lettering audited work on the verifier's own outage.
- **Anything else** keeps the old semantics: the check is spent, and the third
  ends the run `ErrCompletionUnverified`. That covers a malformed or empty verdict
  (the verifier answered, but not with a verdict), a failed critical call, a
  run in which no critical call landed, and a
  policy in which no audit was confirmed. Partial work and completed critical actions remain recorded, and the
transcript identifies the verification failure without claiming external actions
were rolled back. Tool evidence is read from complete
redacted records, before UI preview truncation. So core
governance — per-tool policy, audit, finish enforcement, MCP credential
brokering, usage/cost, **and the end-of-run verifier** — applies to
every scheduled run, with one declared exception. A task whose
`EXECUTION REQUIREMENTS` carries a `completion.any_succeeded` clause is complete
once the audit/finish enforcement clears and a successful execution of a listed
tool is on the record. The verifier is then skipped, with a
`[completion_predicate] satisfied by <tool>` breadcrumb and a
`fleet.completion_predicate` event, and no verifier call is metered. The audit
gate is never skipped, and a task without the clause is verified as before
([ADR-0072](adr/0072-deterministic-completion-predicate.md)). An explicit
terminal audit abort skips the verifier and remains a failed
result. Conditional task branches are
verified using bounded structured result evidence, not tool names alone; see
[Conditional scheduled tasks](CONDITIONAL-TASK-COMPLETION.md).

The verifier's own spend does not debit the run's cost/token ceilings (it is a
host-side extra around the loop), but it is recorded per call in the session
log's labeled `aux_usage` ledger (#1118) — see
[`docs/AUX-MODEL-CALL-METERING.md`](AUX-MODEL-CALL-METERING.md).

### Round-cap exhaustion keeps its partial transcript (#1125, #1271)

The enforcement loop is bounded: if the finish gates (audit → verifier) never
clear within **20 enforcement rounds**, `agentcore.Run`
gives up and returns a hard error wrapping **`ErrMaxEnforcementRounds`**
(message unchanged: `max enforcement rounds (20) exceeded without task
completion`). Scheduled is the only mode that can reach the cap — the
interactive policy can finish at round 1.

Those rounds were **paid for**, so the failure carries real work back: `Run`
returns the accumulated `Result` — transcript entries, rounds, `FinalText` and
usage — alongside the error (#1125), and the scheduled driver now **persists
it** instead of discarding it on the way out (#1271). The session log ends up
with a `[truncated]` notice naming the rounds burned and the spend, then the
partial assistant text, both stamped `message_type: round_cap_truncated`, then
the usual `[fatal]` line. The tool calls, enforcement nudges and token/cost
counters were already written live (by the scheduled Observer and the
orchestration accounting) — the assistant text was the half an operator could
not see.

To be plain about what did **not** change: the run still **failed**. It reports
the same error, classifies as the same `terminal` failure class, and retries and
notifies exactly as it always did. Only transcript visibility improved — a
round-capped task is never recorded as success or partial success.

### Iterative verification loops

A scheduled task with a `loop_config` (#179) runs as a bounded
**worker → verify → retry** loop instead of a single pass: each iteration runs
the worker agent to completion, evaluates an exit condition, and — if it fails
and budget remains — re-runs the worker with the prior output fed forward, up to
`max_iterations` (default 5). A task with no `loop_config` is an ordinary
one-shot run (unchanged).

The exit condition (each iteration is judged by exactly one):

- `shell:<cmd>` — run `<cmd>` in the worker's sandbox; exit 0 = pass.
- `regex:<pattern>` — match `<pattern>` against the worker's last assistant message.
- `llm` — ask `verifier_model` (defaults to the task's fallback model) the
  `verifier_prompt`; a reply beginning with `YES` = pass. Its spend is not
  counted toward the iteration cost / `max_cost_usd` (the worker session is
  the accounting unit), but each call is recorded in the worker session's
  `aux_usage` ledger (#1118). One caveat: for a multi-iteration loop only
  the surviving (last) worker session persists — pre-existing session
  handling — so earlier iterations' verifier records survive as host log
  lines only.

Two ceilings stop a runaway loop, **checked before each iteration** so
already-accrued cost counts: `max_cost_usd` (accumulated across iterations) and
`time_budget_seconds` (absolute wall-clock). Each iteration is the **same
governed worker pass** an ordinary scheduled task uses (the loop adds only the
verify/retry control around `agentcore.Run`), so the sandbox, policy, audit, and
cost gates apply per cycle — "governance is one core" holds. Per-iteration
telemetry (status, exit result, cost, tokens) is recorded to `task_iterations`
and embedded in the `GET /tasks/{id}` response for a looped task.

---

## Git worktree isolation (scheduled tasks)

A scheduled task with a `worktree_config` (#180) runs each occurrence in its own
git **worktree + branch**, so two tasks targeting the same repository can't
corrupt each other's working tree (dirty files, colliding checkouts). A task with
no `worktree_config` works in its **own per-job directory** under the workspace
root (below); it does not get a git checkout.

### Per-job workspaces (#1543)

Every non-worktree scheduled run used to work directly in the shared workspace
root — one directory holding every job's and every client's leftovers. In the
field that meant ~80 root entries, other jobs' scripts that later runs picked up
and executed, another job's `render_email.log` naming recipients this task never
had, and stale status files that the end-of-run audit then treated as evidence
about *this* run and aborted on.

A run now works in `<workspace-root>/tasks/<lineage_id>/`. `lineage_id` is the
key every run of one **job** shares: a task created fresh is its own lineage,
and the clone recipe carries it to recurrence occurrences, re-runs and clones —
so a daily job still finds its own previous downloads and nobody else's. The
directory is created on first use under the workspace root, the supporting-doc symlinks (`protocols/`,
`skills/`, `shared/`, …) are seeded into it exactly as they were into the root,
the file browser and `publish_artifact` see it as the run's workspace
(`workspace_path`), and the per-run MCP directories (`mcp-runs/`) and the
reserved `${FLEET_WORKSPACE_ROOT}` token are unaffected (the per-job directory
is under the root, so a connector allowlisting the root still reads it).

**The sandbox mounts only the job's directory (#1897).** The run's sandbox
bind-mounts `tasks/<lineage_id>/` read-write instead of the whole root, plus
the read-only supporting docs, the shared file library and — when one of its
MCP servers uses `${FLEET_WORKSPACE}` — its own `mcp-runs/task-<id>/`. Other
jobs' directories, chat conversation directories and other occurrences' MCP
run directories do not exist inside the container, so `bash` and `run_python`
cannot list, read or write them (the file tools were already confined). The
take always cold-starts, on both sandbox backends. Every sandbox that still
mounts the whole root (chat, worktree runs) gets `tasks/` and `mcp-shared/`
read-only, so it can read a job's files but not change, rename or replace
them. Worktree runs and
`FLEET_SCHEDULED_SHARED_WORKSPACE=1` keep the whole-root mount. See ADR-0097
and [`SCHEDULED-SANDBOX-SCOPE.md`](SCHEDULED-SANDBOX-SCOPE.md).

`FLEET_SCHEDULED_SHARED_WORKSPACE=1` restores the shared root — working
directory and mount — for every job (the pre-#1543 behaviour). A job that must
start from another job's output cannot read it by path from its sandbox: share
it through the shared file library, or run both jobs with the shared root. See
ADR-0069.

```json
{
  "worktree_config": {
    "enabled": true,
    "base_branch": "main",          // empty = repo HEAD
    "branch_prefix": "fleet/task-", // empty = "fleet/task-"
    "auto_cleanup": true,           // remove worktree + branch after the run
    "cleanup_delay_seconds": 0      // delay before removal (0 = immediate)
  }
}
```

The task's workspace must be the **root of a git repository**; a non-repo (or a
non-root subdirectory) is rejected at task creation. Each run gets a deterministic,
unique branch `"<branch_prefix><task_id>-<run_id>"` and a worktree checkout, so
concurrent runs never collide and no locking is needed. For a looped task (#179)
the worktree is created **once per task** and reused across iterations, so
filesystem state accumulates the way it does for a shared-workspace loop.

**Where the worktree lives — and why it is NOT `/tmp`.** The worktree is created
as a subdirectory of the workspace root (`<workspace>/.fleet-worktrees/<task>-<run>`),
*not* at a standalone `/tmp` path. A git worktree's `.git` is a file pointing back
to `"<mainrepo>/.git/worktrees/<name>"`; git only resolves it when **both** the
worktree and the main repo are reachable at their host absolute paths inside the
sandbox. The sandbox bind-mounts the workspace root at the same absolute path, so
a subdir of it satisfies that linkage — a lone `/tmp` worktree would break git
inside the container because the main repo would be unmounted. The subdir is kept
out of the main tree's `git status` via `.git/info/exclude` (a local, never-committed
exclude). The run is scoped into the worktree by two complementary host-side
seams: the per-run sandbox's default working directory and a per-run forced
working directory threaded into the in-process tool layer. Together they scope
**bash, run_python, and the relative-path file tools** into the worktree — git
operations (driven through bash, the point of the feature) are isolated.

**Cleanup.** With `auto_cleanup: true` the worktree and its branch are removed
after the run (optionally after `cleanup_delay_seconds`); with `false` the branch
is left in place for inspection or a manual push. Orphans from a crashed run (the
process died between worktree creation and cleanup) are reclaimed by an operator
with `fleet worktree prune --older-than <dur>` (and `fleet worktree
list` lists the per-run worktree directories under `.fleet-worktrees` with
what fleet can prove about their records).

**The root repository: no host git, read-only mounts (ADR-0118).** The
workspace repository is written from sandboxes, so the host runs no git in it.
fleet registers the worktree itself (`worktree.CreateWorktree`): it writes the
record under `.git/worktrees` (`gitdir`, `commondir`, an unborn `HEAD` on the
run's branch, with a `locked` file while it does) and the checkout's `.git`
file, through directories opened without following a link — both directories
are read-only to every sandbox; a name already taken fails the run and is
left alone. The run's first worker pass runs
`git -c core.hooksPath=/dev/null switch --no-track --create <branch> <base>`
in its sandbox (base `main-worktree/HEAD` unless `base_branch` is set), so
the base is resolved, and the branch and the checkout are written, there.
`--create` never resets an existing branch of that name (the run fails,
naming it); `--no-track` keeps a remote-tracking base such as `origin/main`
from writing an upstream into the read-only `.git/config`; and the
repository's hooks are off for this one command, so a failing hook (a
git-lfs `post-checkout` without git-lfs in the image) cannot fail the run —
the run's own git commands run hooks as usual. A base that does not name a
commit fails the run with the base named ("the workspace repository has no
commits" for the default base on an empty repository). The sandbox image
needs git 2.23 or later (`git switch`); the version is checked first and an
older one is named in the run's error. The run's cleanup deletes the branch
only when this checkout created it, and removes the record and branch only
after the checkout is fully gone: a worktree the run locked
(`git worktree lock`), or whose checkout cannot be removed completely,
keeps its record and branch. A directory the run made read-only or
unsearchable in the checkout or its record does not stop the removal
(`rmtree.RemoveAll`); one the server's user may not change does. A
`base_branch` of `HEAD`, `@` or a pseudo-ref such as `FETCH_HEAD` means the repository's. Listing, removing and reclaiming
worktrees and deleting the run's branch also run no git: `internal/worktree`
deletes the checkout, its record (by the id the run's setup gave it, or, in
the sweep, only when the checkout and the record name each other) and the
branch's loose ref and reflog through no-follow `os.Root` handles, rewrites
`packed-refs` under its lock, and reads only regular files that are not
links, with non-blocking opens. fleet acts only on the `.git` the root had at
startup (`worktree.PinAtStartup`), and only while it points nowhere else (no
`commondir`, no alternates, real `worktrees`/`logs`/`objects/info`, no
reftable): a root not recorded or made a repository later, a replaced `.git`,
a gitfile or symlinked `.git`, or a reftable repository gets no worktree
tasks, and the doctor says so. On the sandbox side, when the root is a
repository at boot, `.git` and `.fleet-worktrees/` are their own read-only
bind mounts in every whole-root sandbox; a worktree run's sandbox
(`sandbox.Pool.TakeWorktree`, always a cold start) additionally gets its own
checkout and record and `.git/objects`, `.git/refs`, `.git/logs` and
`.git/lfs` writable, with `objects/info` read-only — enough for commits,
creating branches, fetches, pushes and, when git-lfs is in the sandbox
image, downloading LFS objects into the default `.git/lfs` storage
(`git lfs pull`; a repository whose `lfs.storage` points elsewhere cannot
store LFS objects in a run, and `fleet doctor` notes it), while config, hooks, `HEAD`, `packed-refs` and other
worktrees stay read-only. Git in the run prints
`error: Unable to create '…/packed-refs.lock': Read-only file system` after
most ref updates and still succeeds; deleting or renaming any branch,
`git gc` / `pack-refs` and `git config` writes fail, so `git push -u` cannot
record an upstream, a branch made from a remote-tracking ref needs
`--no-track`, and submodules cannot be initialised (`.git/config` and
`.git/modules` are read-only). In a shallow clone, ordinary fetches work but
fetches that change its depth (`--depth`, `--deepen`, `--shallow-since`,
`--shallow-exclude`, `--unshallow`) fail creating `.git/shallow.lock`;
unshallow the repository on the host for full history (`fleet doctor` notes
a shallow repository). The run's task prompt says so. Worktree runs share the repository's refs: a run can move or
delete `main` or another run's branch, which changes the next run's base.
In a whole-root chat sandbox, git commands that write to the root
repository (commit, stash, switch, branch) fail; the root's files are not
read-only. A persistent conversation sandbox does not mount the root.
fleet's only host-side git — `fleet update --check` and the client-bundle
residue note, on the operator's own checkouts — goes through
`internal/hostgit`, which keeps the operator's credential helpers and
transports, switches off hooks and fsmonitor, bounds each command to two
minutes, and clears the variables that would point git at another
repository; it runs in the checkout the operator configured and does not
itself check where that lies (keeping operator checkouts out of the
workspace root is the operator's to do; a separate change adds checks for
the operator commands). A guard test fails on any other process start that runs git. Operator-authored host
commands (a task's `run_if` gate, the scripts `fleet update` and
`fleet doctor` run) are outside it by design.
