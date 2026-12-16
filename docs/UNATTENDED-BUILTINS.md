# Built-in tools in unattended runs

What a scheduled (unattended) run gets of fleet's own host-side built-ins, and
how a deployment narrows it, plus the network rule the host-side network
tools follow in chat too. Decision records:
[ADR-0094](adr/0094-unattended-runs-host-fetch-follows-the-sandbox.md),
[ADR-0126](adr/0126-host-network-tools-follow-the-runs-network-posture.md),
[ADR-0127](adr/0127-connector-studio-and-saved-browser-connectors-follow-the-runs-network-posture.md).

## What shipped

- **The host-side network tools follow the run's network posture**
  (ADR-0126). `web_fetch`, `download_url` and `playwright_browser` fetch from
  the fleet process, outside the sandbox, so each is built with the same
  posture as the run's sandbox (`tools.HostEgress`). A scheduled run's
  sandbox is sealed unless the task sets `allow_network` (**Allow network
  egress** in Advanced); an interactive turn's is sealed in a Lockdown
  conversation (or on a `FLEET_LOCKDOWN_ONLY` server); fleet-wide `lockdown` seals
  both.

  | Run | Fleet-wide mode | `web_fetch` | `playwright_browser` | `download_url` |
  |---|---|---|---|---|
  | sealed (task without `allow_network`, Lockdown chat) | any | absent | absent | handles only |
  | networked | `lockdown` | absent | absent | handles only |
  | networked | `allowlisted` | allowlist | allowlist | handles, and URLs on the allowlist |
  | networked | open / unset | unchanged | unchanged | unchanged |

  "Handles only": a `fleet-download://` handle (a bundled connector's brokered
  download: `fast_io`, `explorer` `attachment`/`cached`, `pages` `exports`, or
  `lens`) still resolves, and so does a URL fleet serves in process (the
  Microsoft 365 connector's attachment URL); any other URL is refused before
  a request.
  "Allowlist": the egress proxy's rule, HTTPS on port 443 to an allowlisted
  host, on the first request, every redirect and every HTML-interstitial hop
  (`download_url`); for the browser, its `url` and `goto` steps are checked up
  front and its guard proxy checks every connection the browser opens (page,
  subresources, redirects, clicks, the user's input in a live view) and
  refuses plain HTTP. A live session keeps the rule it started with; under a
  restricted posture `playwright_browser` will not drive a session started
  without one, since that browser's open connections were never checked.

- **`connector_studio` and saved browser connectors follow the same posture**
  (ADR-0127). Sealed: `connector_studio` is not offered (an approved card is
  refused), and a saved browser connector's tools refuse before a browser
  starts. Allowlisted: `probe_http` checks its URL and every redirect;
  `probe_browser` and `start_copilot_session` check their URL and `goto`
  steps up front and run their browser behind the guard proxy's allowlist
  check, which a live session keeps for its whole life; `probe_browser` will
  not drive a session started without the allowlist; saved browser
  connectors' browsers get the same guard proxy check. A saved connector
  takes the posture of the run that calls it (chat turn, scheduled run,
  approved call, `test_custom_tool`), carried to the MCP broker child with
  the remote scope; a scope without one is sealed.

- **An approved `playwright_browser` or `connector_studio` card** runs under
  the conversation's posture when it is approved, like approved bash: in a
  Lockdown conversation it is refused (for the browser, only `close_session`
  runs). A call that would be refused is refused before a card is staged.

- **A bundle can remove built-ins from every scheduled run:**

  ```yaml
  agent_policy:
    unattended_disabled_tools: [create_task, web_fetch]
  ```

  Allowed members are `create_task`, `web_fetch`, `download_url` and
  `playwright_browser` (ADR-0126). A member
  outside that set is ignored with a boot log line and fails
  `fleet validate-config`. The list wins over the task's own grants
  (`allow_task_creation`, `allow_network`).

- **`fleet task run` follows the same rules.** Its task YAML takes
  `allow_network` (default false), and it installs the bundle's
  `unattended_disabled_tools` like the server does
  (`docs/examples/local-task.yaml`).

- **Interactive chat keeps its own gates otherwise**: a person sees every
  turn, and chat's approval cards are the gate there. Only the network rule
  above applies to chat as well.

- **`shared_file_write` writes as the task's owner**
  ([ADR-0114](adr/0114-chat-written-shared-files.md),
  [SHARED-FILES.md](SHARED-FILES.md#files-chats-write)). A scheduled run gets
  the same handler as a chat turn, recorded as written from `task:<id>`. It
  needs no network and no card: it writes only a text row in the shared
  library, refuses admin uploads and Viewer owners, and is off everywhere when
  `shared_files_chat_writes_enabled` is off. When the owner cannot be resolved
  (an API-key-created task), the tool answers that it is unavailable.

## Operator action

Tasks that relied on `web_fetch`, `playwright_browser` or a saved browser
connector without network egress need **Allow network egress** turned on (and, in allowlisted mode, the
sites they read on the allowlist, including any host a page loads its scripts
from). The same goes for `download_url` of an ordinary URL (including an
uncached `source: "live"` link from an inbound email); brokered connector
handles (`fast_io`, `explorer` `attachment`/`cached`, `pages` `exports`,
`lens`) need nothing. Deployments whose scheduled runs read outside email and never need
to spawn follow-ups or read arbitrary pages should set
`unattended_disabled_tools: [create_task, web_fetch]`.

## Deliberately not done

- **No approval card for unattended runs.** Nobody is there to answer one; an
  ask-style pause is possible but would stall every run that reaches it.
- **`download_url` stays available by default.** It is the documented way a
  sealed run downloads Fast.io `fleet-download://` handles; removing it by
  default would break those runs. It has the same SSRF guard as `web_fetch`,
  and a handle's own redirects are not held to the allowlist (the connector,
  not the model, chose that URL).
- **Saved `http_tools` connectors, `connect_mcp` and remote MCP servers are
  not held to the posture:** they are connectors, host-brokered in every
  posture (ADR-0036) and each approved when saved or connected (ADR-0127).
- **`web_search` / `smart_search`** are untouched: they query fixed vendor
  hosts, not model-chosen URLs.
- **Webhook-triggered chat turns and A2A** are not scheduled runs and are not
  covered here.
