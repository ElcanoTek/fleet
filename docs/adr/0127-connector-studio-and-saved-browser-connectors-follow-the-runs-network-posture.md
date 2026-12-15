# ADR-0127: connector_studio and saved browser connectors follow the run's network posture

- **Status:** Accepted
- **Date:** 2026-12-15
- **Deciders:** fleet maintainers
- **Amends:** [ADR-0126](0126-host-network-tools-follow-the-runs-network-posture.md)
  (extends its rule to the host-side paths it listed as not covered)
- **Relates to:** [ADR-0036](0036-sandboxed-file-tools-and-host-io-exceptions.md),
  [ADR-0042](0042-child-side-mcp-scope-authorization.md)
- **Design note:** [`UNATTENDED-BUILTINS.md`](../UNATTENDED-BUILTINS.md)

## Context

ADR-0126 bound `web_fetch`, `download_url` and `playwright_browser` to the
run's network posture (`tools.HostEgress`: sealed, allowlisted or open) and
left two other host-side network paths unchanged:

- `connector_studio`: `probe_http` fetches from the fleet process,
  `probe_browser` drives a host-side Chromium, and `start_copilot_session`
  opens a live one. None took a posture, so a Lockdown chat (or a
  `FLEET_LOCKDOWN_ONLY` server, or fleet-wide lockdown) was still offered the
  tool, an approved card ran with no posture check, and on an allowlisted
  deployment a probe or live session reached any host.
- Saved browser ("playwright") connectors (`internal/mcp/custom_connector.go`):
  their tools drive the same host-side Chromium with no posture, in chat,
  scheduled runs and approved calls alike. In production they run in the
  out-of-process MCP broker child, which knew nothing of the run's posture.

## Decision

1. **The roster.** A sealed run is not offered `connector_studio`, like
   `web_fetch` and `playwright_browser`. The tool is built with the run's
   `HostEgress` and hands it to the handler with every call
   (`tools.ConnectorStudioHandler` takes it); an instance built sealed
   refuses on its own, so a mis-wired roster fails closed.
2. **The handler** applies `tools.ConnectorStudioEgressRefusal` before any
   work: sealed refuses every action; allowlisted refuses a `probe_http`
   URL, and a `probe_browser` or `start_copilot_session` URL or `goto` step,
   that is not HTTPS to an allowlisted host, and a `probe_browser` on a live
   session that started without the allowlist. It then holds the work itself
   to the posture: `probe_http` checks the validated URL and every redirect;
   `probe_browser` runs and `start_copilot_session` sessions get
   `HostEgress.BrowserHostPolicy()` on their guard proxy, which checks every
   connection the browser opens (a session keeps it for its whole life, the
   user's live-view input included).
3. **An approved `connector_studio` card** runs under the conversation's
   posture as it is when approved, like an approved browser card; without a
   sandbox pool, or with a conversation that cannot be resolved, it fails
   closed. The approval stager applies the same refusal, so a doomed card is
   refused inline instead of staged.
4. **Saved browser connectors** follow the posture of the run that calls
   them. `agent.RemoteMCPSelection` carries `Egress`, whose zero value is
   sealed; every overlay opener sets it: an interactive turn from
   `Manager.TurnHostEgress`, a scheduled run from `scheduledHostEgress`, an
   approved hosted-connection call (a saved connector's test call included)
   from the conversation's posture when approved (sealed when that cannot be
   read), and `test_custom_tool` from the call's own. The mount turns it into
   `mcp.PlaywrightEgress`: sealed refuses every call before a browser starts;
   otherwise the guard proxy gets the browser policy.
5. **The broker wire** carries the posture as plain data
   (`mcpbroker.RemoteScopeSpec.HostEgress` and `HostEgressAllowlist`, from
   `HostEgress.Posture`). The child rebuilds it with
   `tools.HostEgressFromPosture`; an absent or unknown posture is sealed.

## Consequences

- A Lockdown chat cannot build, probe or test connectors, and its saved
  browser connectors refuse. A scheduled task's saved browser connectors need
  **Allow network egress**, as `playwright_browser` does.
- On an allowlisted deployment, connector probes, Co-Pilot live sessions and
  saved browser connectors reach only allowlisted HTTPS hosts; a page whose
  scripts or images come from unlisted hosts renders without them.
- A live session started under the allowlist stays held to it. The refusal
  to drive a session that started without one (ADR-0126) is now a defence in
  depth: with this change every restricted caller starts restricted sessions.
- The broker child applies the posture the parent sends. It holds no
  network mode of its own to intersect it with, so the parent is trusted for
  the posture as it already is for `playwright_browser`, which runs in the
  parent. A missing posture fails closed.

## Not covered

- **Saved `http_tools` connectors, `connect_mcp` and remote MCP servers**
  keep their behaviour: they are connectors, host-brokered in every posture
  (ADR-0036), each saved or connected under its own approval card, and they
  reach only the URLs their saved definition names. Holding them to the
  allowlist would be a separate decision about every connector, not about
  the host-side browser.
- `browserbase_live_view` and `smart_search` call fixed vendor APIs, as in
  ADR-0126.
