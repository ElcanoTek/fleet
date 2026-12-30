# Fleet web — LIVE Playwright e2e (real backend, fake LLM)

These specs run against a **fully real fleet stack** — everything except the LLM
is genuine. The product owner dislikes mocked-only tests; this is the answer.

| Layer | Real? | Notes |
| --- | --- | --- |
| Postgres (chat + sched DBs) | ✅ | local instance or `$E2E_DATABASE_DSN`; fresh DBs per run |
| Go chat listener (`/chat`, SSE) | ✅ | real auth, real streaming |
| Go orchestrator listener (`/tasks`, logs) | ✅ | real scheduler + worker pool |
| Podman sandbox (`bash`, `run_python`) | ✅ | per-turn container, hardened rootless flags |
| Browser tier (SPA + `/api`, `internal/webui`) | ✅ | `vite build`, embedded in the fleet binary, served on `:$WEB_PORT` |
| Slack's Web API, the Microsoft services behind a Teams bot, and an email connector | ❌ stand-ins | `support/outside.mjs`, written from Slack's and Microsoft's published references; it records the messages and emails that reach it, for specs to read |
| **LLM** | ❌ **STUBBED** | the wire-compatible fake `cmd/fake-llm`, reached via `OPENROUTER_BASE_URL` |
| **Outgoing mail** | ❌ **STUBBED** | `cmd/fake-mail`, a stdio MCP server the boot script adds to the run's bundle: it writes each email, with its attachments, to `$E2E_ENV_FILE.mail.jsonl` |

Only the LLM, outgoing mail and Slack are replaced. The fake LLM speaks the OpenRouter
chat-completions wire format (SSE streaming + assistant `tool_calls`). The real fantasy provider,
SSE parser, tool loop, scheduler and sandbox all run unchanged. Specs steer the
fake deterministically by embedding a `[[scenario:NAME]]` marker in the prompt; a
`[[quote:TEXT]]` marker makes it repeat the earlier line that holds TEXT, to
check what the model was sent; a `[[mail:ADDRESSES]]` marker makes the turn send
one email to them.

## Run it locally

```bash
cd web
npm ci
npx playwright install --with-deps chromium

# Boots the whole stack via scripts/e2e-boot-server.sh, then runs the live project.
npm run test:e2e:live:real
# == E2E_LIVE=1 playwright test --project=live
```

`make verify-live` (from the repo root) runs the core of this suite (auth +
chat-approval, plus `FLOW=<spec>`) on an isolated stack: free ports, a
database of its own, a scrubbed environment and teardown on every exit. See
[`docs/TESTING.md`](../../../docs/TESTING.md#make-verify-live).

The boot script (`scripts/e2e-boot-server.sh`) builds the binaries, ensures the
sandbox image (builds it if absent), starts the fake LLM, boots fleet (both
listeners) pointed at the fake, builds the web bundle into the binary (fleet serves it), seeds the
test users, health-polls everything (no fixed sleeps), and installs a cleanup
trap. It is also what `playwright.config.ts` launches as the live `webServer`.

## Specs

| Spec | Journey (all real except the LLM) |
| --- | --- |
| `auth.spec.ts` | real password login mints a real session; unauth `/chat` → `/login`; bad password stays on `/login`. |
| `chat-sandbox.spec.ts` | the fake LLM drives a real `bash` + `run_python` loop in the **real Podman sandbox**; the real tool stdout streams over SSE and renders in the execution trail. |
| `scheduled-task.spec.ts` | a task created in the orchestrator UI is leased by the **real worker pool** and run to `success` through the same sandbox (the fake calls `confirm_audit` to clear scheduled-mode enforcement); logs are retrievable. |
| `cross-view.spec.ts` | one real session navigates `/chat` ↔ `/orchestrator` without re-login (the single middleware gates both). |
| `chat-approval.spec.ts` | a plain message gets the fake's reply over real SSE, still there when the conversation is reopened after a reload; a staged `git push` (scenario `approval-card`) shows the real shell-command approval card, and **Approve & run** runs it in the **real sandbox** and the card shows its output. `make verify-live` runs it by default. |
| `edit-email.spec.ts` | an email staged with an attachment is edited on its card (after a refusal by fleet's own check and one by the connector's) and the run's mail connector (`cmd/fake-mail`) gets exactly the edited email with the original file; the reloaded card and the model's next context say it was edited. Also: a draft survives another chat, **Cancel edit** sends the staged email, a card declined in another tab sends nothing and says the changes were not sent, and a designed email at phone width. |
| `approved-action-unknown.spec.ts` | an approved email that the connector takes and never answers reads **Email may have been sent**, is stored with no outcome, starts no turn and was given to the connector once; the assistant is told to look it up. A refused one still reads as failed and continues by itself. |
| `email-grants.spec.ts` | a patrol's email asks once; with **Don't ask again** its next run sends with no card and leaves the receipt, while a second recipient, a Cc outside, a look-alike domain, a line break in the subject, a subdomain and a removed grant each bring the card back. The number of emails `cmd/fake-mail` was given is checked at every step. Also at phone width: a domain allowed for an edited recipient, the Settings list and removing on the receipt. |
| `open-chat-catch-up.spec.ts` | one person, two browsers: a turn sent, and an approval card answered, in one show up in the other when its tab is returned to; a return with nothing new does not read the chat again. With `FLEET_SSE_BUFFER_DURATION=1s make verify-live FLOW=open-chat-catch-up` it first waits until the server has dropped the turn from memory. |
| `message-as-answer-ends.spec.ts` | a message sent while the page is still closing the previous answer's stream, held open by the spec: it appears by itself once the stream closes, or although it never does, streams its answer, and its approval card works. Also eight messages in a row, each sent the moment the reply before it is complete. |
| `patrol-alerts.spec.ts` | the **real scheduler** fires a patrol whose model refuses (scenario `provider-switch`, switched with `PUT /_fake/provider-switch?up=true\|false`): the result and its one alert in Postgres, the emails a local SMTP server received, the red dot and the sidebar's count, the pause after the third failure, **Resume**, and a good run that turns it green. Each run is brought forward by setting its due time in the database (`liveDb.ts`), not by waiting. |
| `slack-approvals.spec.ts` | links an account in Settings with a signed `/fleet` command, has the model stage an email (scenario `email-card`), and answers its direct message with signed presses: Approve sends the email **once** and settles the open tab, Reject sends nothing, another Slack user's press and a badly signed one decide nothing, a decision in the browser takes the buttons off the message, an email edited there shows as it was sent, an edit left open there is kept and marked as not sent when Slack approves, and Unlink ends it. Slack and the mailbox are stand-ins. |
| `teams-approvals.spec.ts` | the same journey in Microsoft Teams: links with a message to the bot, answers its card with presses that carry a signed token, and refuses tokens with a wrong key, channel, audience, issuer, service address, age or tenant. With Slack linked too, an answer in one app settles the message in the other. Microsoft's services and the mailbox are stand-ins. |
| `budget-stops-everything.spec.ts` | a budget that stops everything, at its limit ([BUDGETS.md](../../../docs/BUDGETS.md)): a chat message refused with its text kept in the composer, a queued one held (scenario `slow-reply`), a patrol slot and a recurring task skipped with the reason, one email, what the Budgets page says is held, another person not affected; raising the limit lets each go on, and a budget for new tasks only leaves chat alone. |
| `turn-lifecycle.spec.ts` | `write_file` → `bash` → `view_file` share one **sandbox** workspace both ways (the file tools run through the sandbox FileOp seam, #784); **Stop** ends a stalled turn server-side, so a follow-up message gets its reply instead of queuing; a provider that rejects the request (HTTP 400) fails the turn visibly instead of spinning. |

## Required / notable env (all defaulted by the boot script)

| Var | Default | Purpose |
| --- | --- | --- |
| `E2E_LIVE` | — | set to `1` to select the live project + boot webServer. |
| `OPENROUTER_BASE_URL` | set by boot | points fleet's provider at the fake LLM (the one stub seam). Bare var, honored before the `FLEET_`/`CHAT_`/`CUTLASS_` family. |
| `FLEET_SANDBOX_IMAGE` | `localhost/fleet-sandbox:latest` | the sandbox image; CI pulls from GHCR, else builds locally. |
| `E2E_DATABASE_DSN` | local pg @ 5432 | admin DSN with CREATEDB; the boot makes `fleet_e2e` (schemas `chat` + `sched`). |
| `E2E_WORKSPACE_BASE` | `$TMPDIR/fleet-e2e-<uid>` | sandbox workspace base; **must be world-traversable** (the container runs as uid 1000 and the workspace is bind-mounted at the same host path, so a path under a `0550` `$HOME` like `/root` breaks `run_python`'s chdir). |
| `WEB_PORT` / `CHAT_PORT` / `ORCH_PORT` / `FAKE_LLM_ADDR` | 3100 / 18080 / 18000 / 127.0.0.1:18090 | fixed ports for determinism (`make verify-live` picks free ones). |
| `E2E_OUTSIDE_PORT` | 18095 | the outside services' port. The run's client bundle is `config/default` plus the recording email connector `outbox`. |
| `E2E_DB_NAME` | `fleet_e2e` | the database the run creates; `E2E_DROP_DB=1` drops it on exit. |
| `E2E_PID_FILE` | unset | where the boot script records the server pids (make verify-live's backstop). |
| `E2E_RUN_DIR` / `E2E_PG_THROWAWAY` / `E2E_PG_PORT` | `.e2e-run` / `0` / `55433` | logs + throwaway cluster directory; `1` never reuses a server on 127.0.0.1:5432; the cluster's port. |
| `E2E_FRESH_SERVER` / `E2E_BROWSER_CHANNEL` | unset | `1` refuses to reuse a server already on the port; a Playwright channel (`chrome`) for the live project. |
| `E2E_TEST_EMAIL` / `E2E_TEST_PASSWORD` | `e2e@example.com` / `e2e-test-password` | the seeded test user: one Fleet admin account (`fleet admin add`), so chat and the Operations Center. |
| `ADMIN_API_KEY` / `APP_SESSION_SECRET` / `AUTH_SIGNING_PUBKEY` | throwaway test values | shared secrets; never real. |
| `E2E_CANARY` | `0` | `1` swaps the fake for a REAL model (see the canary note below). |
| `CANARY_MODEL` | empty (Fleet default) | Optional OpenRouter slug override in canary mode; sets the chat default as well as title/task models. |

## Canary (NOT a PR gate)

`e2e/canary/sandbox-smoke.spec.ts` runs the same stack against **Fleet's default
OpenRouter model** instead of the fake (`E2E_CANARY=1`, needs a real
`OPENROUTER_API_KEY`). It is a drift detector run nightly/manually by the
`e2e-canary` workflow, which **skips cleanly** when the key secret is absent.

Leave the workflow's `model` input (or local `CANARY_MODEL`) blank to follow
Fleet's default automatically. Locally, `FLEET_DEFAULT_MODEL` is honored when
no canary override is supplied. With neither set, Fleet resolves its built-in
default; the harness carries no model-version fallback. An explicit override
sets `FLEET_DEFAULT_MODEL`, so it controls the conversation actually tested.
Failure artifacts contain the Playwright HTML report, not backend logs.

## Determinism measures

- Fixed ports; no `reuseExistingServer` in CI.
- Health-gated boot (poll the chat listener's `/readyz`, the orchestrator's `/health`, the
  web listener's `/login`, the fake's `/healthz`) — never a fixed sleep.
- A `sandbox-probe` gate fails the boot early if the container can't run bash +
  python (normal + lockdown) before any spec runs.
- Web-first assertions; bounded `expect.poll`/`toPass` for the worker-pool task
  status; per-test timeouts raised for the cold-container journeys.
- Cleanup trap kills procs and removes sandbox containers by the
  `chat-sandbox-` name prefix.
