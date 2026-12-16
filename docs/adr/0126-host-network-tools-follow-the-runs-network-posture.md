# ADR-0126: Host-side network tools follow the run's network posture, in chat and in scheduled runs

- **Status:** Accepted
- **Date:** 2026-12-15
- **Deciders:** fleet maintainers
- **Amends:** [ADR-0094](0094-unattended-runs-host-fetch-follows-the-sandbox.md)
  (extends its `web_fetch` rule to `download_url` and `playwright_browser`,
  and from scheduled runs to interactive chat and approved browser cards),
  [ADR-0036](0036-sandboxed-file-tools-and-host-io-exceptions.md) (the host
  network / brokered fetch exception class)
- **Amended by:** [ADR-0127](0127-connector-studio-and-saved-browser-connectors-follow-the-runs-network-posture.md)
  (`connector_studio` and saved browser connectors follow the posture too)
- **Relates to:** [ADR-0012](0012-sandbox-egress-allowlist.md)
- **Design note:** [`UNATTENDED-BUILTINS.md`](../UNATTENDED-BUILTINS.md)

## Context

A run's network posture is set on its sandbox: sealed (`--network=none`) for
a Lockdown conversation, a scheduled task without `allow_network`, or the
fleet-wide `lockdown` mode; filtered through the egress proxy's domain
allowlist in `allowlisted` mode; open otherwise. Three built-ins fetch from
the fleet process instead, outside the sandbox: `web_fetch`, `download_url`
and `playwright_browser` (a host-side Chromium). ADR-0094 bound `web_fetch` to
the posture in scheduled runs only. Everywhere else the three kept
unrestricted host egress: a Lockdown chat, or a sealed scheduled run, could
read any public URL or drive a browser to any site with no approval, and an
allowlisted deployment's runs could reach any host through them.

## Decision

1. The native roster is built with the run's posture (`tools.HostEgress`,
   from the same inputs as the sandbox take: `tools.HostEgressFor(sealed,
   mode, allowlist)`). Interactive turns pass the conversation's Lockdown
   flag; scheduled runs pass `!allow_network`; both pass the fleet-wide mode
   and allowlist from the sandbox pool. The zero `HostEgress` is sealed, and
   an unknown mode is sealed.
2. **Sealed:** `web_fetch` and `playwright_browser` are not offered.
   `download_url` stays and resolves `fleet-download://` handles (a
   connector's brokered download, how a sealed run receives a connector's
   file), and refuses every other URL before any request.
3. **Allowlisted:** all three apply the egress proxy's rule (HTTPS, port 443,
   a host `sandbox.DomainAllowed` admits). `web_fetch` and `download_url`
   check the first URL, every redirect and every HTML-interstitial hop.
   `playwright_browser` checks its `url` and `goto` steps up front, and its
   guard proxy, which every browser connection already goes through, checks
   each connection (page, subresources, redirects, clicks, the user's own
   input in a live view) before it dials, and refuses plain-HTTP requests
   outright (the check sees host:port only, so `http://<listed>:443/` would
   otherwise pass). A live session keeps the rule it started with for its
   whole life. Under a restricted posture `playwright_browser` refuses to
   drive (steps, snapshot) a session that started without one, such as
   `connector_studio`'s: its page and the connections its browser keeps open
   were never checked, and a rule applied later would not reach them.
4. **An approved `playwright_browser` card** runs under the conversation's
   posture as it is when the card is approved, like approved bash
   (`takeApprovalSandbox`); with no sandbox pool it fails closed. A sealed
   posture refuses every action but `close_session`. The approval stager's
   precheck applies the same refusal before a card exists, so a call to an
   unlisted host (or one driving a session started without the allowlist)
   is refused inline instead of staged as a card that fails on Approve.
5. Open egress is unchanged.
6. `agent_policy.unattended_disabled_tools` may also name
   `playwright_browser`: a networked scheduled run gets it with no approval
   card, so a bundle can remove it from every scheduled run like `web_fetch`.

## Consequences

- A Lockdown chat no longer reads web pages or drives the built-in browser;
  a scheduled task needs **Allow network egress** for `playwright_browser`,
  as it already did for `web_fetch`. `download_url` of a Fast.io handle keeps
  working everywhere.
- In allowlisted mode, the three tools reach only allowlisted HTTPS hosts. A
  page whose scripts, fonts or images come from unlisted hosts renders
  without them.
- A `fleet-download://` handle is exempt in every posture. A handle is minted
  only from a bundled connector's brokered file response (`fast_io` `download`,
  `explorer` `get_download_link` for `attachment` and `cached` items, `pages`
  `get_page_data` `exports`, and `lens` `get_download_link`; never for a
  user-mounted remote overlay server or an uncached `source: "live"` email
  link), and connectors are host-brokered in every posture (ADR-0036): the URL
  comes from the connector, not the model, so the handle opens no channel that
  connector does not already have. Fast.io handles also allow Fast.io's CDN
  redirects; the single-origin house connectors (`explorer`, `pages`, `lens`)
  exempt only the initial brokered hop and hold any redirect to the run's
  posture.
- A URL fleet serves in process (`netguard.ServedInProcess`: the Microsoft
  365 connector's single-use attachment URL on fleet's own host) is exempt
  too, hop by hop: it never leaves the process, and the file is that
  connector's brokered Graph fetch. A redirect from it to an outside host is
  still checked.
- Not covered (each is a separate host-side path, unchanged here):
  `connector_studio`'s own browser runs and saved browser connectors
  (`internal/mcp/custom_connector.go`) do not pass a posture (since covered by
  ADR-0127);
  `browserbase_live_view` and `smart_search` call fixed vendor APIs; the
  composer's `@url` context fetch is the user's own action.
