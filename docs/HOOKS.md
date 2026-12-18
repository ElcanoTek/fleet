# Governed lifecycle hooks (#788)

A client bundle can declare **hooks** — commands that run at fixed points in an
agent run, inside the per-turn sandbox, to enforce organization checks, run a
formatter/validator, or observe lifecycle events. Hooks are a *governed* seam:
they can only observe or **narrow** authority, never widen it. See
[ADR-0038](adr/0038-governed-lifecycle-hooks.md) for the trust boundary.

## Schema

In the bundle `manifest.yaml`:

```yaml
hooks:
  version: 1
  entries:
    - id: block-secrets-in-bash        # unique, stable, shown in audit events
      event: pre_tool_use              # when it runs (see Events)
      matcher: "bash"                  # which tools (pre/post_tool_use only)
      command: "jq -e '.tool_input | test(\"AWS_SECRET\") | not'"
      timeout_seconds: 15              # default 30, clamped to [1,120]
      enforce: true                    # true = fail-closed; default advisory
    - id: gofmt-after-edit
      event: post_tool_use
      matcher: "edit_file"
      command: "/opt/hooks/gofmt-check.sh"
```

`matcher`: `""` or `*` = all tools; a trailing `*` is a prefix glob
(`mcp_*`); otherwise an exact tool name. It is only valid on `pre_tool_use` /
`post_tool_use`.

Adopting `hooks:` requires a fleet release that understands the schema — strict
YAML decoding rejects an unknown key on older binaries (additive-first). The
generic `config/default` bundle ships **zero** hooks. **Hooks install at
startup; changing them requires a restart** (the MCP hot-reload path does not
re-read them).

## Events

| Event | Fires | Outcomes honored |
|-------|-------|------------------|
| `user_prompt_submit` | after the ingress guardrail, before the first model call | block (fails the turn), additional_context (appended) |
| `pre_tool_use` | before a tool executes, before fleet's own policy gates | block (tool not executed), continue |
| `post_tool_use` | after a tool's output is governed, before it is recorded | additional_context (appended to the result) |
| `turn_end` | on normal turn completion | observational only (audited, not enforced) |

`turn_end` does **not** fire on a cancelled or budget-stopped run (the run
context is already dead, so a sandbox exec cannot run).

A run that ends (a Stop, a time limit, a lost lease, a shutdown) while its
`user_prompt_submit` hooks run ends cancelled, whatever they decided: the end
kills the hook's command, and an enforce hook cut short is not a block. It
used to fail the turn as a hook block ("hook timeout"). See
[AGENT-RUNTIME.md](AGENT-RUNTIME.md#the-runs-end-is-not-a-steps-failure).

Neither `pre_tool_use` nor `post_tool_use` fires for a tool call fleet does
not run because its run had already ended when the call came up (a Stop, a
time limit, a lost lease, a shutdown, or a scheduled run's own `sleep`): the
call gets a fixed "Not run" result and nothing else happens. An audit built on
these hooks sees no event for such a call. A call whose run ends while its
`pre_tool_use` hooks run, or after them while fleet's own gates run, is not
run either and gets the same result, whatever the hooks decided: its
`pre_tool_use` hooks have already fired (a hook the Stop cut short has its
`hook.decision` event like any other), and no `post_tool_use` hook fires. See
[AGENT-RUNTIME.md](AGENT-RUNTIME.md#a-stopped-run-starts-no-more-tool-calls).

A call that was already running when its run ended has run, so its
`post_tool_use` hooks do fire, each within its own `timeout_seconds` (plus a
5 s grace), on a context the run's end does not cancel; together with the
rest of the call's settling they then get 10 s at most. An audit built on
these hooks sees every call that ran, with one exception: when the Stop
killed a command running in the run's sandbox (the call's own `bash`,
`run_python` or file operation, or another call's, or another hook's), the
sandbox is retired and fleet starts no new one for a run that has ended, so
the hooks of every call still settling fail at once and their
`hook.decision` events read as exec errors.
Before, their sandbox exec failed at once for every such call, and the
`hook.decision` event read as a timeout. See
[AGENT-RUNTIME.md](AGENT-RUNTIME.md#a-call-that-was-running-keeps-its-result).

## The stdin/stdout contract

Each hook receives a single bounded JSON object on **stdin**:

```json
{"hook_api_version":1,"event":"pre_tool_use","mode":"scheduled","label":"...",
 "tool_name":"bash","tool_call_id":"...","tool_input":"...","tool_input_truncated":false}
```

All text fields are secret-redacted and byte-capped (tool input 8 KiB, result
preview 4 KiB). The payload never contains environment variables, credentials,
hidden reasoning, or a full transcript.

The hook prints its decision as a JSON object on **stdout** (the last parseable
JSON-object line wins, so diagnostics printed earlier are fine):

```json
{"decision":"continue","additional_context":"lint clean"}
{"decision":"block","reason":"policy X forbids this"}
```

- `reason` is capped at 1 KiB; `additional_context` at 4 KiB per fragment, with
  a 32 KiB per-run budget (over-budget fragments are dropped and audited).
- `additional_context` is itself run through fleet's output governance (secret
  scrubber, optional PII pass, workspace guardrail) before it enters the model
  context or the transcript — a hook fragment cannot bypass that choke point.
- The fragment is appended to what the model, the transcript and the turn
  journal see. Fleet's own accounting of the call reads the tool's result
  without it: whether an email was sent, refused or may have gone out,
  critical-action and commitment discharge, a batch's per-record results and
  the task tracker. Fleet's own date-window notes on MCP results are kept out
  of that accounting the same way. The end-of-run verifier reads the
  transcript, so it reads the tool's result in front of the fragment instead.
  A fragment therefore does not change how a result is classified, unless it
  pushes the result past the model-visible output limit: the transcript then
  holds a truncation envelope with only a preview of the result, and the
  verifier judges from that.
- A hook that exits nonzero, times out, or prints no valid decision (including a
  JSON line that carries none of `decision`/`reason`/`additional_context`) is a
  **failure**: an `enforce: true` hook **blocks**; an advisory hook is audited
  and the operation **continues**. A hook's *last* decision-bearing JSON line
  wins, so a verdict followed by a diagnostic line still applies (a trailing
  non-decision line never downgrades a block).
- **Only `pre_tool_use` and `user_prompt_submit` can block.** A `block` decision
  from `post_tool_use` or `turn_end` is audited but not enforced — the tool has
  already run / the turn has already completed, so those events are
  observe-or-annotate only.

## Audit

Every invocation emits a `hook.decision` observer event (`hook_id`, `event`,
`tool_name`, `tool_call_id`, `decision`, `reason`, `duration_ms`,
`error_class`, `enforce`) — visible in the chat SSE stream and the scheduled
run's captain's-log, the same audit trail as every other governed decision.

`error_class` is empty for a hook that answered, and otherwise names how it
failed: `exec_error` (the command failed), `timeout` (it ran past its
`timeout_seconds` plus the 5 s grace), `malformed` (its output was not the
JSON contract), `marshal` (its payload could not be encoded), `panic`, or
`run_ended`: the context it ran on ended first, so the run's end cut it
short, not its own limit. For a `pre_tool_use`, `user_prompt_submit`
or `turn_end` hook that context is the run's; for a `post_tool_use` hook it is
the call's settle context, which ends only once the 10 s a call settles in
after its run has ended are spent. A `run_ended` hook still counts as failed
(an enforce hook fails closed), but the run's end decides what happens next:
the call is not run, or the run ends cancelled. Before, such a hook read as a
`timeout`.

## What hooks are NOT

Hooks are **not an authority-expansion mechanism**. A hook runs inside the
sandbox with no credentials and cannot add tools, network, filesystem roots,
budget, or approval authority. Fleet's existing host policy, approval,
credential, persona, and budget gates all evaluate **after** hooks on the
**same unmodified** tool input — so a hook can only refuse or annotate, never
approve one payload and execute another. Argument rewriting is deliberately not
supported.

## Deferred

`pre_compact`/`post_compact` events; argument rewriting
and an "ask" outcome; hook config hot-reload; `turn_end` on interrupted runs;
and multi-source hook discovery (fleet has one trusted source — the bundle).
