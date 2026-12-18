# Prompt-injection guardrails (#702)

Fleet can optionally screen untrusted text before it enters the model context.
The check runs host-side, outside the sandbox and agent loop, so a persona,
skill, tool, or model cannot disable it.

It covers user and scheduled-task messages before the first provider request,
plus native, MCP, HTTP, file, and other tool output at the shared tool
result boundary. The operator-trusted system prompt is not screened or mutated,
which preserves the prompt-cache prefix contract.

## Configure

Deploy an HTTP detector on loopback or a private network. Fleet sends:

```json
{"profile":"prompt-injection","source":"user_message","text":"..."}
```

The endpoint returns:

```json
{"flagged":true,"score":0.98,"reason":"instruction override"}
```

Configure it from Settings → Admin → Feature settings, or with:

```text
FLEET_GUARDRAIL_URL=http://127.0.0.1:8790/v1/check
FLEET_GUARDRAIL_MODE=observe
FLEET_GUARDRAIL_PROFILE=prompt-injection
```

`off` is the backward-compatible default. `observe` passes content and records
flagged verdicts or detector outages without logging the content. `block`
withholds flagged content; it also fails closed when the detector is unavailable.
The admin-only `POST /admin/guardrail/test` endpoint checks the live detector
with a fixed synthetic injection sample.

## Security scope

A classifier is probabilistic and can false-positive or miss an attack. It is
defense in depth, not an authorization boundary and not a replacement for the
mandatory sandbox, host-side credential broker, approval cards, egress policy,
or run ceilings. Blocked tool text is replaced before it can reach the model or
turn history. Seed-message blocks happen before any provider call.

The detector receives raw text. Keep it in Fleet's trust domain and protect its
transport accordingly: `FLEET_GUARDRAIL_URL` must be `https://` unless the host
is loopback (`127.0.0.1`, `::1`, `localhost`), where plain `http://` is
accepted. Fleet records source, profile, mode, score, and outcome, never the
screened text.

Tool output is screened as a bounded sample — the first and last portions of
the text up to 256 KiB total, with an elision marker between them — rather than
the whole result. Screening runs before the model-output cap, so without the
bound a multi-megabyte bash log would time out the 5 s detector call and, in
`block` mode, replace benign output with the `[BLOCKED]` marker. The sample
covers where an injection payload has to sit to survive the model-output cap;
the tool result the model sees is unchanged by the sampling. The detector
client also refuses any single request over 1 MiB rather than time out on it.

A tool call that was already running when its run ended (a **Stop**, a time
limit, a lost lease, a shutdown) keeps its result, so its output is still
screened, on a context that the run's end does not cancel, within the same
5 s (and within the 10 s all of that call's settling then shares). The run's
end is not a detector outage. Before, in `block` mode, such a
call's output, a completed write included, was replaced with the `[BLOCKED]`
marker and marked as an error. A detector that fails or runs past its 5 s on
its own still blocks in `block` mode and lets the text through in `observe`
mode. See
[AGENT-RUNTIME.md](AGENT-RUNTIME.md#a-call-that-was-running-keeps-its-result).

The same holds for the screen of a run's own messages before its first model
call. A run that ends while the detector checks them ends its request; that
is the run's end, not a detector outage. The run ends cancelled, as it would
anywhere else, and no `detector_error` is counted or logged. Before, in
`block` mode, such a run failed as a guardrail block ("detector
unavailable"), and a scheduled run's transcript recorded that as its fatal
error. A detector that fails while the run is live still blocks the run in
`block` mode. See
[AGENT-RUNTIME.md](AGENT-RUNTIME.md#the-runs-end-is-not-a-steps-failure).

## Honest scope

- Policy is workspace-global; there are no task/persona exceptions in v1.
- Images are not decoded or OCR-screened. Their accompanying text is screened.
- The detector contract supports named profiles, but the admin surface starts
  with the deployment-wide `FLEET_GUARDRAIL_PROFILE`.

