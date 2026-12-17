# Building on fleet: the API as your automation substrate

fleet isn't only a chat app with a scheduler — it's a **programmable agent
runtime with an HTTP API**. Anything that can send an HTTP request (a cron job,
a CI pipeline, a Slack bot, another fleet task, your own CLI) can enqueue
governed agent work, watch it run, and consume machine-readable results. Every
job you kick off still flows through the one governed core: mandatory sandbox,
cost/token ceilings, audit, host-side credentials.

The full API surface is specified in [`openapi.yaml`](openapi.yaml) (kept
honest by a route-parity CI test) and versioned per
[`api-versioning.md`](api-versioning.md) (the `/v1` prefix + `X-Fleet-API-Version`).
This page is the practical tour. Getting a request **to** the API from another
machine — which paths the TLS front routes, which store a key must land in,
the free connection test — is [`API-CLIENTS.md`](API-CLIENTS.md). Every
`$FLEET` below is the versioned base, `https://<domain>/v1`: the bare paths
(`/tasks`, …) are reachable only from the box itself.

## 1. Mint a scoped API key

Typed keys (#190) carry their access class in the token itself —
`fleet_task_…` can create/view tasks, `fleet_readonly_…` can only read,
`fleet_webhook_…` can only fire its named triggers:

```sh
sudo fleet sched apikey create ci-bot --type task
# key store: /var/lib/fleet/data/api_keys.json (the fleet.service store …)   ← must be the service's store
# → prints fleet_task_<base58> exactly once — store it in your caller's secrets
```

Run it **on the box** so it writes the store the service reads (the CLI
announces which store it used and warns when an env override points it
elsewhere). Optionally rate-limit the key (`--rate-limit-per-minute N`).
Authenticate with the `X-API-Key: <key>` header — that is the one path the
TLS front lets through from outside (`Authorization: Bearer` is accepted only
for on-box legacy user tokens). `POST $FLEET/tasks/estimate` is a free,
read-only check that the key works.

**Run logs are scoped to the key that submitted the task.** A key reads the
transcript of the tasks it created (`/logs/{id}`, its `/history` siblings, and
`/tasks/{id}/stream`) and 403s on anyone else's — so a `fleet_readonly_…` key,
which creates nothing, reads no transcripts at all. A fleet-wide log reader is
an explicit grant, not a key type: mint it with the `view_all_logs` permission
(`POST /keys` with `{"permissions": ["view_tasks", "view_logs",
"view_all_logs"]}`), or use an admin key. See
[ADR-0043](adr/0043-per-task-run-log-scoping.md). `view_all_logs` grants
reading: such a key cannot edit, re-run, clone, wake or answer a task it did
not create, even when it also holds `create_task`, and it does not read
workspace files. The one exception is cancelling: a key that also holds
`cancel_task` can cancel any task it can read, but only the task's creator or
an admin can permanently delete it
([TASK-OWNERSHIP.md](TASK-OWNERSHIP.md#5-reading-is-not-acting)).

## 2. Kick off a job

```sh
curl -s -X POST "$FLEET/tasks" \
  -H "X-API-Key: $KEY" -H "Content-Type: application/json" \
  -d '{
    "prompt": "Pull yesterday'\''s signup numbers from the warehouse and write a 5-line summary.",
    "model": "anthropic/claude-opus-4-8",
    "priority": 30,
    "mcp_selection": {"servers": ["warehouse"]},
    "recurrence": "0 8 * * 1-5"
  }'
# → the Task JSON, including its id
```

Useful create-time fields (see `TaskCreate` in openapi.yaml for all of them):

| field | what it buys you |
| --- | --- |
| `recurrence` | 5-field cron; omit for one-shot (`scheduled_for` for a delayed one-shot) |
| `priority` | 0–100, lower = more urgent; anti-starvation promotion built in |
| `mcp_selection` | which catalog connectors this task may use (least privilege) |
| `output_schema` | bounded JSON Schema → success requires atomically committed, schema-valid machine output |
| `sandbox_limits` | per-task memory/cpu/pids override, bounded by operator ceilings |
| `allow_network` | unseal the sandbox's egress for this task (default sealed) |
| `files` | uploads (`POST /upload`) the run gets as inputs; a non-admin key names only uploads it staged itself or that are on a task it created |
| `carry_context` | recurring runs start with the prior run's final answer |
| `private_emails` | every email the task's runs send stays out of the team Outbox (`_meta["fleet/private_emails"]` on each MCP call) |
| `expected_duration_minutes` | SLA warn/fail tracking |
| `allow_task_creation` | let the run enqueue follow-up tasks (agents scheduling agents) |
| `max_retries` / `retry_policy` | class-selective whole-task retries with backoff |

Batch up to 100 at once with `POST /tasks/batch` (`atomic: true` for
all-or-nothing), estimate cost first with `POST /tasks/estimate`, and version
your job definitions in git via `fleet task export` / `import` (JSON or YAML).
`POST /tasks/batch` runs the same checks as `POST /tasks` on every task, and
`POST /tasks/import` on every task it creates or replaces: validation, the
admin-only rules for `run_if` and for a `max_cost_usd` / `max_total_tokens`
above the deployment ceiling, your key's priority ceiling, the connector
check, and your key's hourly request limit. Your budget applies when they
create tasks; an import that only replaces or skips is not budget-checked (a
replace edits an existing task, as `PUT /tasks/{id}` does). A batch of N tasks
counts as N requests. An import counts at least one request: one per record
it creates or replaces, and records `conflict=skip` leaves alone add nothing.
An import dry run (`?dry_run=true`) writes nothing and counts as one request;
it checks each record's structure, duplicate and existing names, the two
admin-only rules and the uploads each record to create names, but not
validation, the budget, the priority ceiling or the connector check.

## 3. Watch it run, consume the result

```sh
curl -s "$FLEET/tasks/$ID" -H "X-API-Key: $KEY"            # status / metadata
curl -s "$FLEET/tasks/$ID/stream" -H "X-API-Key: $KEY"     # live SSE: tool calls, results, progress
curl -s "$FLEET/tasks/$ID/output" -H "X-API-Key: $KEY"     # the schema-validated JSON (when output_schema was set)
curl -s "$FLEET/tasks/$ID/artifacts" -H "X-API-Key: $KEY"  # files the run produced
curl -s "$FLEET/tasks/$ID/error-analysis" -H "X-API-Key: $KEY"  # LLM failure diagnosis on terminal failure
```

The stream is live while a run is in flight, and replays the stored log once
the run has ended (the task finished, or the run parked itself to sleep); its
last frame is a `status` naming how the run ended: `succeeded`, `failed`,
`stopped`, `sleeping` or `paused`. A task with no run in flight that has not
ended answers `404`: one still pending or scheduled, a retry waiting out its
backoff, a run that has not opened its stream yet, or a running row after a
restart, until its lease is recovered. Read `GET /tasks/{id}` for its status,
and open the stream again once it is running.

`output_schema` + `GET /tasks/{id}/output` is the composition primitive: your
caller gets **validated JSON**, not prose to re-parse — pipe it into the next
system (or into the next task). This is fail-closed: the JSON and terminal
success are one lease-checked database commit, and success notifications fire
only afterward. Invalid/missing model output gets two terminal-only correction
attempts with no ordinary tools available; exhaustion or persistence failure is
a non-success outcome. `GET /output` returns `409` while pending or after a
structured contract failure, and `404` only when no schema was declared. See
[`STRUCTURED-OUTPUT.md`](STRUCTURED-OUTPUT.md) for provider behavior, limits,
retry classes, and recurrence semantics.

## 4. Let events kick off work (instead of polling)

- **Inbound webhook → task**: register a trigger (`fleet sched trigger create`),
  then any system that can POST with the HMAC secret (GitHub, Stripe, CI) fires
  `POST /triggers/{slug}` and a task run spawns from its template. Email-driven
  triggers ride the same machinery (`docs/EVENT-TRIGGERS.md`).
- **Inbound webhook → conversation**: a signed `POST /webhooks/{slug}` on the
  chat server starts an interactive conversation from a template
  (`docs/WEBHOOKS.md`).
- **Outbound notify**: task completion/failure fires the configured notifier —
  webhook (HMAC-signed, `docs/WEBHOOK-SIGNING.md`), email, and browser Web Push
  (`docs/PUSH-NOTIFICATIONS.md`) — so your ecosystem reacts instead of polling.

## 5. Patterns that fall out

- **Nightly report bot**: cron `recurrence` + `output_schema` + a webhook
  notifier posting the validated JSON to Slack.
- **CI agent**: a `fleet_task_` key in CI; on red main, POST a task whose prompt
  carries the failing job URL; consume `/output` to decide whether to open an
  issue automatically.
- **Fan-out pipelines**: a parent task with `allow_task_creation` enqueues
  per-item children.
- **Your own frontend**: everything the bundled Operations Center does goes
  through this same API — build your own.

## Boundaries to respect

- Keys are secrets: scoped keys can't mint keys, and `fleet sched apikey list`
  never re-prints a raw key. Rotate with `apikey rotate`.
- A task's power is bounded at create time (`mcp_selection`, `allow_network`,
  priority caps on the key) — prefer narrow grants and let the audit trail stay
  boring.
- The governed core is not bypassable via the API: ceilings, sandbox, and
  approval gates apply to API-created work exactly as to chat.
