# Hosted MCP connectors — operator runbook

How to connect a hosted (official, per-user OAuth) MCP server to fleet, what
each vendor needs before the Connect button works, how to tell a fleet
problem from a vendor problem, and what to do when a connection stops. Every
statement here was measured against the vendor in the #1006 OAuth pack; the
per-vendor results are in [`MCP-CATALOG-STATUS.md`](MCP-CATALOG-STATUS.md).
The design behind the mechanics is in [ADR-0009](adr/0009-per-user-remote-mcp-oauth.md)
(per-user OAuth), [ADR-0050](adr/0050-remote-mcp-seats.md) (seats),
[`REMOTE-MCP-MULTI-LOGIN.md`](REMOTE-MCP-MULTI-LOGIN.md) and
[`CONNECTION-SHARING.md`](CONNECTION-SHARING.md); the directory itself in
[`MCP-CATALOG.md`](MCP-CATALOG.md) and [`CONNECTOR-ONBOARDING.md`](CONNECTOR-ONBOARDING.md).

## Before the first connection

- **The callback URL is derived, not configured.** fleet advertises
  `FLEET_PUBLIC_BASE_URL` + `/api/oauth/mcp/callback` and logs it at boot
  (`remote MCP OAuth: ENABLED … redirect …`). `FLEET_PUBLIC_BASE_URL` must be
  the browser's origin for the **web tier**, not the chat-server port. Every
  vendor that asks for a redirect URI gets exactly that string.
- **Some vendors refuse plain-http callbacks.** Slack requires HTTPS. Microsoft
  Entra allows `http://` only for `localhost` (not `127.0.0.1`) and ignores the
  port there. Single-box installs sit behind Caddy with TLS by default. A chart
  deployment reaches the web tier however the operator exposes it — the chart's
  optional Ingress (disabled by default, `ingress.tls` empty) or something in
  front of it — and whatever the path, the public callback URL must be HTTPS or
  HTTPS-only vendors (Slack) reject it; a local dev rig needs a tunnel for Slack.
- **`FLEET_MCP_OAUTH_ENCRYPTION_KEY` is the connection.** Tokens, client
  secrets and registration tokens are sealed with it, bound to (owner, URL).
  Lose or rotate it and every hosted connection must be reconnected by its
  owner. Keep `FLEET_MCP_OAUTH_ENCRYPTION_KEY` in a separate access-controlled
  secret store, never in the same backup set as the database; both artifacts
  are required for recovery, so document where each lives.
- **Three shapes of Connect.** *One-click* — the vendor registers fleet as a
  client itself (Notion, Linear, Stripe, Grafana Cloud, Uptime Robot, Plaid,
  Globalping, …): the user clicks Connect and signs in. *Bring your
  own client* — the vendor has no self-registration for a hosted callback: an
  admin creates an OAuth app at the vendor with fleet's callback URL. If the
  operator sets the app's client ID and secret on the server (`<STEM>_MCP_CLIENT_ID`
  + `<STEM>_MCP_CLIENT_SECRET` or `FLEET_OAUTH_CLIENT_ID_<STEM>` +
  `FLEET_OAUTH_CLIENT_SECRET_<STEM>` in `/etc/fleet/fleet.env`, e.g.
  `SLACK_MCP_CLIENT_ID` and `SLACK_MCP_CLIENT_SECRET`, or `oauth_client_id` /
  `oauth_client_secret` on the manifest entry), the card becomes **one-click**
  for every user on the box and injects the client credentials server-side;
  otherwise users paste the client ID and, where the directory says
  **required**, the secret (GitHub, Slack, the Google Workspace servers, Azure
  DevOps, Sage Intacct, Cartesia — whose server self-registers only a loopback
  or native-app callback, so its entry is a manual client everywhere, a
  developer box included, …). *Tenant* — the
  URL carries the customer's org or host; the form asks for it, then one of
  the two flows above follows.
- **Why both a client secret and a login.** The secret identifies fleet, the
  application, to the vendor; the login identifies the user whose data the
  tools will act on. Vendors without self-registration need the first done by
  hand; the second is always per user.

## Per-vendor notes (measured)

- **GitHub** — OAuth App (not a GitHub App) with fleet's callback as the
  Authorization callback URL; the secret is mandatory — without it GitHub
  answers `incorrect_client_credentials` with HTTP 200. Tokens live 8 hours
  with a refresh token; `bad_refresh_token` means the user must reconnect.
  "Revoke all user tokens" on the app is noticed at the next mount (401 →
  *Sign-in needed*). No revocation endpoint: sign-out clears fleet's copy.
- **Google Workspace (Drive, Gmail, …)** — a Google Cloud OAuth client (Web
  application) with fleet's callback; secret required. Enable the Workspace
  MCP APIs on the project. fleet asks for `access_type=offline` and
  `prompt=consent`, without which Google issues a one-hour token and no
  refresh token. **The Workspace MCP servers are a Developer Preview**: a
  personal Gmail account connects but every tool call answers
  `The caller does not have permission`. Test with a Workspace account that is
  enrolled.
- **Slack** — create an internal workspace app at `https://api.slack.com/apps`
  from a manifest (below) or by hand; under *Features → Agents & AI Apps* turn
  on **Model Context Protocol** (without it the server answers `App is not
  enabled for Slack MCP server access`); redirect URL must be HTTPS; secret
  required. Set `SLACK_MCP_CLIENT_ID` and `SLACK_MCP_CLIENT_SECRET` in
  `/etc/fleet/fleet.env` so every user in the workspace gets a **one-click
  Add** button in `Settings → Connections` (each user still signs in with their
  own Slack account and mints their own user token). The user token has no
  expiry and no refresh token; no revocation endpoint. The vendor's metadata
  names its bare origin as the resource while serving MCP at `/mcp` — fleet
  keeps the typed URL.
  ```yaml
  display_information:
    name: Fleet MCP
    description: Personal Slack MCP connection for Fleet
  oauth_config:
    redirect_urls:
      - https://<your-fleet-domain>/api/oauth/mcp/callback
    scopes:
      user:
        - channels:history
        - channels:read
        - chat:write
        - files:read
        - groups:history
        - groups:read
        - im:history
        - im:read
        - im:write
        - mpim:history
        - mpim:read
        - mpim:write
        - reactions:read
        - reactions:write
        - search:read.files
        - search:read.im
        - search:read.mpim
        - search:read.private
        - search:read.public
        - search:read.users
        - users.profile:read
        - users:read
        - users:read.email
        - canvases:read
        - canvases:write
  settings:
    org_deploy_enabled: false
    socket_mode_enabled: false
    token_rotation_enabled: false
  ```
- **Notion, Linear** — one click. Linear publishes a revocation endpoint, so
  sign-out revokes at the vendor; Notion does not.
- **Azure DevOps** — the org must be connected to a Microsoft Entra tenant
  (a standalone personal-account org is refused by Microsoft). In that
  tenant: confirm the *Azure DevOps MCP* enterprise application exists (or
  `az ad sp create --id 2a72489c-aab2-4b65-b93a-a91edccf33b8`), create an app
  registration on the **Web** platform with fleet's callback, add a client
  secret, add the *Azure DevOps MCP* delegated permission and **grant admin
  consent**. Sign in with a **work account native to the tenant**: a personal
  Microsoft account, even one made a tenant Member during Azure sign-up, loops
  at Microsoft's account picker on the `organizations` endpoint fleet is
  directed to. That user must have opened `dev.azure.com/<org>` once, or every
  tool call answers `Identity … has not been materialized`. Tokens live about
  70 minutes with a rotating refresh token; no revocation endpoint.
- **Stripe** — one click. Every API tool needs `stripe_context` (the account
  id) and `livemode`; the model gets them from `list_available_accounts_or_orgs`
  first. Calls made without them answer HTTP 422.
- **Grafana Cloud, Uptime Robot** — one click. Uptime Robot's server returns a
  client secret at registration although fleet asked to be a public client;
  fleet stores and uses it.
- **Plaid, Intercom** — no protected-resource metadata; connect worked on the
  2026-09-14 build. `main` currently refuses them at Add (their MCP path
  answers 401 under every sub-path, which the discovery code reads as a
  server failure). Known and deliberately not fixed at the time of writing.
- **Square, Smartlead** — SSE-only endpoints, which fleet's hosted-connector
  transport does not speak. Both were removed from the built-in directory in
  #986 Phase 4 (2026-09-25); a connection row from before that keeps its URL
  and still cannot connect. Re-add either from the vendor's docs when it
  offers streamable HTTP.

## Running with connections

- **Chat.** A connection mounts only when it is enabled in the conversation's
  Tools picker. The web UI pre-enables the default set; an API client must
  send `enabled_optional` naming the connection, or nothing hosted mounts and
  the model reports "no MCP tools".
- **Scheduled tasks** mount every connected connection of the task's owner on
  its default seat, subject to the overlay ceiling. Only connections enabled for
  that user mount; a disabled connection (own or shared seat alike) is omitted
  silently with no notice to the model. The overlay caps mounting at
  `maxOverlayServers = 8` connected servers per user (`maxOverlayServers` in
  `internal/agent/remote_mcp_overlay.go`), applied uniformly to chat,
  scheduled runs, and the broker. Servers the run **names** mount first — a
  scheduled task's `mcp_selection` entries, a chat's seat pins — then the
  rest in connection list order (`internal/remotemcp/resolver.go`'s
  `ConnectedServersForUser`: the owner's own connections newest-first, then
  the ones shared with them). Every server past the cap is recorded as
  skipped with the `overlay_cap` reason and logged once. The prompt notice
  names at most `MaxSkipNoticeNames` (10) per reason and counts the rest, so
  the prompt stays bounded; the full list stays on the overlay, so a pinned
  name past the cap reads as "left out", never as
  "misspelled" (#1656); only a task naming more than 8 connections can have a
  named one cut. A pin to a seat that is not connected skips
  that connector and tells the model; a pin to a server the owner never
  connected dead-letters the task without a model call.
- **Expired tokens refresh headlessly** in both chat and scheduled runs,
  under a row lock. Network errors and 5xx stay transient (the refresh path in
  `internal/remotemcp/service.go`): the connection is skipped for that run,
  remains connected, and is retried on the next call. Only terminal OAuth
  errors (e.g. `invalid_grant`) mark the connection *Sign-in needed*
  (`needs_reauth`). In either case, the run completes without the skipped
  connector.
- **More than 128 tools (by default)** switches the run to deferred mode:
  `disclosureThreshold()` defaults to 128 tools and honours both the
  `FLEET_TOOL_DISCLOSURE_THRESHOLD` environment variable and the live
  `tool_disclosure_threshold` admin setting. Above that threshold, the model
  finds tools with `tool_search`, reads their schema with `tool_describe`
  (which lists the required arguments) and calls them with `tool_call`, which
  refuses a call missing a required argument and names it.
- **Seats and sharing.** One connection name can hold several logins; each is
  a seat with one owner-chosen default. Sharing is per seat, the grantee never
  sees the token, tool calls act as the owner at the vendor, and a revoked
  share takes effect on the grantee's next turn. Share only what you would
  hand over: a grantee gets the seat's full tool surface.

## When something fails

Read `fleet.log` first (one structured line per event — JSON by default, see
[TELEMETRY.md](TELEMETRY.md); every line of a chat turn carries its `conv_id`
and `turn_id`, every line of a scheduled run its `task_id` and `run_id`, and
both carry `trace_id` when tracing is on). The lines that matter, by message:

- `remote-mcp: skipping server — token unavailable` (`reg_name`, `user`) —
  refresh failed. For terminal OAuth failures (e.g. `invalid_grant`), the row is
  marked *Sign-in needed* (`needs_reauth`); have the owner click Sign in. For
  transient network errors or vendor 5xx, the same line is logged but the
  connection stays connected and the next call retries automatically.
- `remote-mcp: skipping server — failed to connect` with
  `reason` … `HTTP 404` —
  the vendor rejected the tools handshake; usually a wrong URL (check the
  vendor's documented MCP path), not a credential problem. The model is told
  the connector "did not respond this turn" and not to ask for a reconnect;
  only a 401 at mount, or a dead refresh token, is announced as needing one,
  and a failure fleet cannot classify (a credential it could not read) is
  announced as exactly that (F10). `RunTurn: remote MCP servers not
  mounted` (`user`, `skipped` = `<name> (<reason>)`) carries the class
  per connector.
- `remote-mcp: the server refused the sign-in during a call; renewed it`
  (`reg_name`) — the built-in Microsoft 365 connector got a 401 and one refresh
  fixed it; nothing to do. `remote-mcp: the connection needs its owner to sign in
  again; refusing further calls this run` — it did not: the row is *Sign-in
  needed* and the owner clicks Sign in (or **Reconnect** on the card in their
  chat). `remote-mcp: could not renew a refused sign-in` (`reason`) — the refresh
  failed for a passing reason; the connection stays connected.
- `mcpbroker: call failed (passed to the caller with a safe message)` with `op="tool call"`,
  `told="…"` and an `err` quoting … `HTTP 422` …
  — the vendor refused the tool arguments, and since F8 the model was told
  the vendor's 4xx or JSON-RPC answer, bounded and scrubbed (`the server
  answered HTTP 422 …: …`; a 403 is passed as what the vendor said, a 401
  only as "the server rejected the stored credential"). The line quotes what
  the model saw and carries the full redacted text.
- `mcpbroker: call failed (masked to the caller)` with `op="tool call"` — a 5xx, a
  transport failure, or any error of a bundle server: the model saw only
  `credential-owner call failed`; the real text is in its `err`.
- `scheduled task: wired remote MCP servers` (`task_id`, `servers`,
  `user`) / `scheduled task: skipped remote MCP servers` (`skipped`) —
  what a scheduled run mounted and what it could not, with the reason class
  per connector.
- `Fantasy tools registered; MCP tools DEFERRED behind tool_search/describe/call (#506)`
  with `mcp_deferred=N` — the run is in deferred mode.

At **Add** time, the error toast names every metadata location fleet tried.
`fetch protected-resource metadata … 404` on every location means the vendor
publishes none; `authorization-server issuer mismatch` means the vendor's
document names another issuer and neither that issuer nor the vendor's host
vouched for its endpoints; `client secret required` means the vendor accepts
no public clients and the form needs the secret.

At **sign-in**, errors starting with `AADSTS` come from Microsoft:
`50011` a redirect URI that does not match the app registration, `65001`
admin consent not granted, `90100` a stale sign-in page (start again in a
private window, or complete the new user's first sign-in at
myaccount.microsoft.com first).

When a sign-in fails after the vendor's page, the browser comes back to
**Settings → Connections** with a code in `?error=`, and a notice at the top
of the page says what happened in the interface language. It stays until it
is dismissed. fleet's own codes:
`missing_code_or_state` (the vendor sent the browser back with neither a code
nor an error), `backend_unreachable` (no chat backend behind the web gateway
to finish the exchange), `remote_mcp_disabled` (hosted connections are not
configured on this server), and `authorization_failed` (fleet refused to
finish: the sign-in was started too long ago or already used, the vendor
refused the code exchange, another account started it, the connection was
removed meanwhile, the account may not change connections, or the server
failed). A vendor's own code is passed on as it sent it, when it is shaped
like a code (a letter, then letters, digits and underscores, up to 64
characters; anything else becomes `authorization_failed`): `access_denied`
reads as access not granted (Entra ID also sends it when the organization
requires an administrator's consent), `server_error` and
`temporarily_unavailable` as the vendor being busy, and `invalid_request`,
`unauthorized_client`, `unsupported_response_type`, `invalid_scope`,
`invalid_target`, `invalid_client` and `invalid_resource` as a problem with
the connection's setup, with the code named for whoever checks it. Any other code is shown
inside a general message. The vendor's `error_description` is not shown.

The reason behind `authorization_failed` is not shown either; `fleet.log`
has it. A database failure is logged as an internal error, and every other
refusal as one warning, `remote-mcp: oauth callback refused`, with `user`
(who was signing in) and `reason`: `flow_expired_or_used` (the sign-in was
started too long ago, or has been finished already), `user_mismatch` (another
account started it), `server_gone` (the connection was removed meanwhile),
`account_gone`, `exchange_refused` (the vendor's token endpoint refused the
code), `exchange_transport` (the token endpoint could not be reached, or did
not answer with a token) or `other`. The two exchange reasons add
`server_id` and `endpoint_host` (the token endpoint's host name, or
`invalid` when it is not one: only letters, digits, hyphens and dots, at
most 253 characters, are written), and `exchange_refused` adds `http_status`
and `oauth_error`: the vendor's code when it is one of RFC 6749's token
errors, `invalid_target`, GitHub's `bad_verification_code`,
`incorrect_client_credentials` or `redirect_uri_mismatch`, or `http_<status>`
for a refusal that named none, and otherwise `other`. The line never
carries the vendor's text: `invalid_client` or `unauthorized_client` points
at the connection's client registration, `invalid_grant` at a code that
expired or was used twice (start the sign-in again).

## Adding a vendor to the directory

The catalog rules are in [`MCP-CATALOG.md`](MCP-CATALOG.md). Before listing a
hosted server, run discovery against it (the Connect button does exactly
that) and record: does it publish protected-resource metadata, does its
authorization server allow public clients (`none` in
`token_endpoint_auth_methods_supported`), and does it self-register. For
OAuth entries, verify that the unauthenticated `initialize` POST answers with
401 and protected-resource metadata rather than 404; `open` and `api_key`
entries must complete `initialize` (200) and `tools/list`. A URL that
discovers but 404s tool calls is the most common catalog error.
