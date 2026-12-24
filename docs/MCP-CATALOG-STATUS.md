# Hosted MCP connector status — the #1006 OAuth pack and the catalog audit

The record for #986 ("test official MCPs and improve the catalog") and its
child #1006 ("test the OAuth flow with official MCPs"). Two kinds of evidence
are kept apart here: **live runs** — a real account, the browser consent
screen, a real tool call from a chat and from a scheduled task, a forced
token refresh, a sign-out — and **discovery probes**, which run fleet's own
`mcpoauth.Discover` and add-time guards against a vendor's published metadata
without logging in. A probe proves a server can be *added*; only a live run
proves it *works*. Dates are when the row was last verified; a row is not
re-verified by later releases. The appendix is the #986 Phase 1 inventory:
every one of the 288 built-in entries with its auth, provenance, category,
Featured flag, whether CI could exercise it, and when it was last verified.

Unless a section says otherwise — the **Real deploy (2026-09-30)** section
below was run on an installed box — everything here was run against a local
rig: one fleet process with the
Postgres pair, the web tier on `http://localhost:3200`, real OpenRouter
models, real vendor accounts. Vendors that need an HTTPS callback (Slack)
were reached through a temporary Cloudflare quick tunnel.

## Live runs (the manual OAuth pack)

Legend — ✓ passed · ✗ failed · — not exercised · n/a the vendor has no such
thing · **fixed by** names the fleet PR that had to land first.

| connector | auth shape | add | consent + token | tools list | tool call (chat) | scheduled task | refresh | sign-out | seats / sharing | verdict | last verified |
|---|---|---|---|---|---|---|---|---|---|---|---|
| GitHub | manual client, **secret required** | ✓ | ✓ | ✓ | ✓ `get_me` | ✓ | ✓ natural + forced (8 h token; dead refresh → `needs_reauth`) | local only (no revocation endpoint); vendor "Revoke all" → `needs_reauth` on the next 401 | 2 seats ✓ | **PASS** — fixed by #1405 #1446 #1449 #1454 #1464 #1465 #1467 | 2026-09-10 |
| Notion | dynamic registration, public client | ✓ | ✓ | ✓ | ✓ | ✓ pinned to the `test` seat | ✓ natural (headless in the scheduled run) | — | 2 seats ✓; share to a second user ✓, revoke ✓ | **PASS** | 2026-09-10 / sharing 2026-09-14 |
| Linear | dynamic registration, public client | ✓ | ✓ | ✓ | ✓ direct and deferred | ✓ | ✓ natural | ✓ real revocation endpoint; reconnect keeps the client id | — | **PASS** — fixed by #1467 (prompt roster) | 2026-09-09 |
| Slack | manual client, **secret required**, HTTPS callback | ✓ | ✓ | ✓ | ✓ deferred | ✓ `search_channels` | n/a — token has no expiry and no refresh token (rotation off) | local only (no revocation endpoint) | — | **PASS** with caveats — fixed by #1471 #1472; app needs the *Model Context Protocol* toggle | 2026-09-10 |
| Google Drive | manual client (GCP), **secret required** | ✓ | ✓ | ✓ | ✗ `The caller does not have permission` | mount + refresh ✓, call ✗ | ✓ forced (1 h token; needs `access_type=offline` + `prompt=consent`) | — | — | **BLOCKED by vendor** — Workspace MCP is a Developer Preview; a personal Gmail account is not eligible. fleet side fixed by #1465 | 2026-09-10 |
| Azure DevOps | tenant URL, manual Entra app, **secret required** | ✓ | ✓ tenant-native user | ✓ | ✓ `core_list_projects`, `repo_repository` | ✓ | ✓ forced (71 min token, rotated refresh token) | local only (no revocation endpoint) | — | **PASS** — fixed by #1481 | 2026-09-13 |
| Stripe | dynamic registration, public client | ✓ | ✓ | ✓ | ✓ four `stripe_api_read` calls in deferred mode | — | — | — | — | **PASS** (connect + tools) — fixed by #1482 (metadata location) and #1483 (required arguments in deferred mode) | 2026-09-14 |
| Grafana Cloud | dynamic registration, public client | ✓ | ✓ | ✓ | ✓ `list_users_by_org`, `list_datasources` | — | — | — | — | **PASS** (connect + tools) — fixed by #1482 | 2026-09-14 |
| Uptime Robot | dynamic registration (vendor returned a secret) | ✓ | ✓ | ✓ | ✓ `list-monitors`, `get-monitor-stats` | — | — | — | — | **PASS** (connect + tools) — fixed by #1485 (pointer only on POST) | 2026-09-14 |
| Plaid | no protected-resource metadata (origin is the AS) | ✓ | ✓ | ✓ | ✓ `list_teams` | — | — | — | — | **PASS on the 2026-09-14 rig build**; on `main` after #1485's final form discovery is refused (the vendor answers 401 under its MCP path). Not fixed — skipped by decision | 2026-09-14 |
| Cartesia | manual client, **secret required** (since #1665); self-registers only on a loopback callback | ✓ (wrong URL, rig) / ✗ (real deploy: registration refused) | ✓ (rig) | ✗ 404 (rig) | — | — | — | — | — | **catalog URL wrong**, corrected in #1501 (`/mcp`, from #1495); on a real deploy the AS refuses dynamic registration for a hosted https callback, so the entry is a manual client since #1665 | 2026-09-14 / add 2026-09-30 |
| Intercom | no protected-resource metadata | probe ✓ | — | — | — | — | — | — | — | discovery only; same `main` refusal as Plaid | 2026-09-14 |
| Fireflies | dynamic registration, public client | ✓ by URL | ✓ two vendor screens: an identity consent, then one naming the callback host and the meeting access granted (read, plus share/move/rename) | ✓ | ✓ `fireflies_get_user` | — | — | — (removed; revocation result not checked) | — | **PASS** (connect + tools) on fleetdev, a real deploy, with a new empty account; the entry was retyped `oauth` on the strength of it | 2026-10-29 |

Cross-cutting checks, all live:

- **Seats** (#988): two GitHub accounts and two Notion accounts on one user; a
  scheduled task pinned to a non-default seat mounts that seat and leaves the
  default untouched; a pin to a seat that does not exist skips the connector
  with a notice; a pin to a server the owner never connected dead-letters the
  task before any model spend.
- **Sharing**: a second rig user given one Notion seat sees only that seat, can
  call its tools from chat and from a scheduled task, and cannot manage it
  (every owner action answers 404); revocation takes effect on the grantee's
  next turn / next scheduled run (access is checked at mount time in
  `ConnectedServersForUser`, so a run already holding the mount finishes);
  grantees cannot see or manage the credential, but a grantee's run can trigger
  the broker-managed refresh of the owner's token row (and a 401 at mount sends
  the owner's row to `needs_reauth`).
- **Headless refresh**: expired GitHub, Google Drive, Notion and Azure DevOps
  tokens were refreshed by scheduled runs with no browser.
- **Deferred mode** (more than 128 tools): tool calls through
  `tool_search`/`tool_describe`/`tool_call` for GitHub, Notion, Slack, Linear,
  Stripe, Grafana Cloud, Uptime Robot.

### Real deploy (2026-09-30)

The table above was measured on a development rig (a dev build on
`localhost:3200`, a Cloudflare quick tunnel for the one vendor that refuses a
loopback callback). #986's acceptance asks for the pack on a **real deploy**, so
the same pack was run against fleet installed the documented way — the
`install.sh` one-liner with `--enable-web --domain`, release build from `main`,
systemd units, local Postgres, Caddy with a Let's Encrypt certificate — on a
throwaway 4 vCPU / 8 GB Fedora 44 cloud box with a public sslip.io hostname
(`https://fleet-oauth.<ip>.sslip.io/api/oauth/mcp/callback` as the callback).
Everything the rig never exercised was exercised here: the release binary, the
unit's hardening, Caddy/TLS, a stable public callback, the sealed key in
`/etc/fleet/fleet.env`.

| connector | add | sign-in | tools | tool call (chat) | scheduled task | refresh | sign-out → reconnect | remove | seats / sharing |
|---|---|---|---|---|---|---|---|---|---|
| GitHub | manual client ✓ | ✓ | ✓ | ✓ `get_me` | — | ✓ forced expiry, renewed (8 h) | ✓ | — | — |
| Notion | dynamic registration ✓ | ✓ | ✓ | ✓ `notion-search` | — | — | ✓ | — | ✓ second seat `test` with its own client and token; a turn pinned to it calls `mcp_notion_test_*`, an unpinned turn the default seat |
| Linear | dynamic registration ✓ | ✓ | ✓ | ✓ `list_issues` | ✓ task pinned to `linear`, wired 7 servers, called `list_issues`, 72 s — with four of the owner's 11 connections switched off for the run and restored after; with all 11 on, the pinned task dead-letters (RD5) | ✓ forced expiry, renewed (24 h) | ✓ | — | ✓ shared to a second user: grantee sees no secret material and calls `list_issues` under the owner's login |
| Slack | manual client ✓ | ✓ | ✓ | ✓ `list_user_channels` | — | n/a | ✓ (no refresh token, so only a fresh authorization can reissue) | — | — |
| Azure DevOps | tenant URL + Entra app ✓ | ✓ | ✓ | ✓ `core_list_projects` | — | — | ✓ | — | — |
| Stripe | dynamic registration ✓ | ✓ | ✓ | ✓ `GetBalance` | — | — | ✓ | — | — |
| Grafana Cloud | dynamic registration ✓ | ✓ | ✓ | ✓ `list_datasources` (deferred mode) | — | — | ✓ | — | — |
| Uptime Robot | dynamic registration ✓ | ✓ | ✓ | ✓ `list-monitors` | — | — | ✓ | — | — |
| Bugsnag | dynamic registration ✓ (after F12) | ✓ | ✓ | ✓ `bugsnag_list_projects` | — | — | ✓ | — | — |
| Google Drive | manual client ✓ | ✓ | ✓ | ✗ vendor: "The caller does not have permission" (Workspace preview gating, as on the rig) | — | — | — | ✓ server and token rows both removed; the vendor revocation call failed and was logged | — |
| Gmail | manual client ✓ | ✓ | ✓ | ✗ not completed: the Gmail MCP API was not enabled on the Google project, a setup prerequisite the catalog entry names (not a vendor block) | — | — | ✓ | — | — |
| Cartesia | ✗ dynamic registration refused: `redirect_uris must be a native app URI scheme, loopback http, or an allowlisted https callback` (RD4) | | | | | | | | |
| Plaid | ✗ refused at add (401 under its MCP path; the known decision) | | | | | | | | |

— not re-run: the same mechanism passed on another vendor in this pass. The
sign-out → reconnect column is a sweep the owner did across every connection
except Google Drive, which was exercised by removal instead (its cell is —);
tool calls after it were re-verified on GitHub, Slack, Notion and Stripe.

What the real deploy found that the rig could not (the catalog audit's F
numbering continues as RD):

| # | finding | state |
|---|---|---|
| RD1 | Fedora's `caddy` package ships `/etc/caddy/Caddyfile`; bootstrap's foreign-file check treats the untouched package default as someone else's config and aborts the web tier. The documented `--force-caddy` re-run recovers it, at the cost of a full second bootstrap. | fix in #1663 (issue #1657): the package manager's recorded digest identifies the caddy package's untouched default, which is replaced with a copy kept — unless its `Caddyfile.d/` drop-ins carry sites, when it is refused like any foreign file |
| RD2 | A **bare install cannot start a sandbox on an SELinux-enforcing host**: `fleet.service` runs with `ProtectSystem=strict` and `ReadWritePaths=/var/lib/fleet -/opt/fleet/client`, the bare install points `FLEET_CLIENT_CONFIG_DIR` at the root-owned checkout under `/opt/fleet/src`, and the sandbox's `:z` relabel of the bundle dirs fails with `lsetxattr … read-only file system` on every pool fill. bootstrap deliberately skips chowning the in-repo bundle. Worked around by staging a fleet-owned copy at `/opt/fleet/client`. | fix in #1662 (issue #1655): bootstrap stages a service-owned copy of the generic bundle at `/var/lib/fleet/bundle`, update refreshes it, doctor reports the broken shape with the repair. Boxes have since lost the source checkout altogether (ADR-0132) |
| RD3 | An API chat request that creates a conversation (no `conversation_id`) must send `model`; a follow-up on an existing conversation may omit it and keeps the conversation's stored model. A model-less creating `POST /chat` stores the conversation with an empty model and the turn is refused at model-route resolution; it does not fall back to the workspace default model, which exists (bootstrap leaves `FLEET_DEFAULT_MODEL` unset and the compiled-in default applies). | minor — document, or have the API apply the workspace default; the UI picker always sends a model and is unaffected |
| RD4 | Cartesia's authorization server accepts dynamic registration only for native or loopback redirect URIs; a hosted https callback is refused unless allowlisted. The rig's `localhost` callback is loopback, which is why the rig recorded it as self-registering. | fix in #1665 (issue #1658): the entry is a manual client with the secret required and a setup hint |
| RD5 | A **scheduled task pinned to a hosted connection dead-letters once the owner has more than 8 connections**: the run mounts all of the owner's connections newest-first up to `maxOverlayServers = 8`, the cap records nothing, so a pinned connection past it is neither mounted nor listed as skipped and the run fails as "misspelled or gated-off". Reproduced with 11 connections. The same cap silently drops the surplus in chat. | fix in #1664 (issue #1656): named connections mount first, every cap cut is recorded with its own class and the seat behind it, both notices say so |

## Fleet changes the pack produced

| PR | what it fixed | found by |
|---|---|---|
| #1405 | manual client without a secret sailed into a doomed exchange; `client_secret: required` on GitHub | GitHub |
| #1446 | system prompt claimed "no MCP tools connected" while hosted tools were mounted | GitHub |
| #1449 | connect failures were skipped silently; reason now logged (redacted) | GitHub |
| #1454 / #1464 | a vendor 401 at mount now marks the row `needs_reauth`; non-2xx bodies surfaced | GitHub revoke-all |
| #1465 | Google offline access; GitHub's 200-status OAuth errors; expired token without a refresh token marked | Google, GitHub |
| #1467 | live tool registry in the prompt built from the real roster | Linear |
| #1471 | Slack's resource indicator is its origin while the endpoint is `/mcp` | Slack |
| #1472 | `client_secret: required` on every manual entry whose metadata allows no public client | catalog sweep |
| #1481 | Entra's templated issuer; `offline_access` for Entra | Azure DevOps |
| #1482 | authorization-server metadata at RFC 8414's path-inserted location | audit (13 vendors) |
| #1483 | `tool_describe` shows required arguments; `tool_call` refuses a call missing one | Stripe |
| #1485 | servers with no protected-resource metadata; pointer only on POST | audit (Plaid, Uptime Robot, …) |
| #1488 | proxied authorization-server documents; registration retry as a confidential client; Auth0 `offline_access` | audit (DocuSign, ZoomInfo, Sprout Social, OVHcloud, Chargebee, Checkly) |
| #1495 | seven catalog entries with a wrong URL, auth type or docs link | audit |

## The catalog audit (2026-09-13, re-run 2026-09-14)

All 231 official entries with `auth: oauth`, `tenant` or `open` were probed
with fleet's own discovery. The per-entry appendix below is the re-run on the
code in `main` plus #1488 and #1495. Findings and their disposition:

| id | finding | disposition |
|---|---|---|
| F1 | metadata only at RFC 8414's path-inserted location (13 vendors) | fixed, #1482 merged |
| F2 | no protected-resource metadata; origin is the AS | fixed, #1485 merged; `main`'s final form refuses a vendor that answers 401 under its MCP path (Plaid, Intercom) — **skipped by decision** |
| F3 | metadata pointer only on the POST reply | fixed, #1485 merged |
| F4 | document names another issuer (copy / proxy / hybrid) | fixed, merged (#1488) |
| F5 | registration always asks for a public client | two vendors accepted it anyway; retry on refusal in #1488 |
| F6 | `offline_access` not requested where the vendor needs it | Entra (#1481) and Auth0 (#1488); IdentityServer, Keycloak, Ory unverified |
| F7 | `tool_describe` hid the required-argument list | fixed, #1483 merged |
| F8 | the broker masked a vendor's 4xx argument error as "credential-owner call failed" | **fixed** (ADR-0075) — a hosted vendor's 4xx (other than 401) or JSON-RPC answer now crosses the broker bounded and scrubbed, so the model sees "the server answered HTTP 422 …: Missing required parameter …" and corrects the call; a 401 arrives as a value-free credential rejection; 5xx, transport failures and every bundle-server error stay masked (`mcpbroker.describeCallError`) |
| F9 | `tool_search` ranks other connectors above the one named in the query | observation |
| F10 | a connect failure was announced to the model as "needs re-authorization" | **fixed** — the hosted overlay records a reason class per skipped connector (a 401 at mount or a dead refresh token → reconnect; a vendor that did not answer → "did not respond this turn, do not ask for a reconnect"; a pinned seat not connected → connect that account; a failure fleet cannot classify → said so, asserting nothing about the login), carries it over the broker wire, and both the chat prompt notice and the scheduled-run notice group the names by it |
| F11 | fleet has no legacy HTTP+SSE transport; Square and Smartlead document SSE-only endpoints (Smartlead's `/sse` confirmed live and SSE-only on 2026-09-25; Square answers 403 to everything from the audit network) | **resolved in Phase 4 — both entries removed** from the shipped directory: a listing fleet cannot connect to is advertising, not onboarding. Re-add either when it offers streamable HTTP |
| C1–C9 | seven catalog data errors (Expensify, Cartesia, Octagon, Globalping, Zerodha Kite (its `login` tool session is per-turn only; no scheduled-run auth), Sage Intacct, OpenRouter); Square, Smartlead untouched | landed in #1501 (superseded #1495) |
| F12 | Bugsnag's 401 points at its metadata over plain `http://`; the vendor redirects to https, fleet's client refuses redirects, and since #1485 a failed advertised pointer is fatal (it fell through to the well-known locations before) | **fixed** — a pointer that names the server's own host over plain `http://` is raised to `https://` before the fetch (`upgradeAdvertisedPointer`; the server must be https, the pointer plain http on the same host; another host is fetched as spelled). Verified by a credential-less probe on the rig 2026-09-29 (Bugsnag adds and lands in `login_required` with `oauth.bugsnag.com` as the issuer and a registered client), then by a real-account sign-in and tool call on the 2026-09-30 real deploy, which is what the inventory row now records |
| F13 | Saved connections retain their original URL and auth across catalog corrections until removed and re-added. | **surfaced** — a row keeps what it was added with by design (a user may have typed their own URL under a directory name; an OAuth login is bound to the old resource and a key to the old header, so nothing can be carried over silently), and the connection list now reports `catalog_drift` (the directory's current URL, auth kind or key placement, only the fields that differ; a `tenant` entry is not compared, and an entry whose URL carries a `{placeholder}` has only its auth compared — so a pre-Phase-4 Composio row is told the entry is now an api key one) and the Connections page badges the row **Directory changed** with the new value and the re-add instruction; the join is the name, so a hand-typed server under a directory name shows the badge too, and the wording says so |
| V1 | 25 entries publish no scopes anywhere | live add needed per vendor |
| V2 | GoCardless answers 403 to every unauthenticated request from the audit network (so did Square, which left the directory in Phase 4 — F11); Adobe and Wrike did so on 2026-09-14 and passed discovery on 2026-09-25 | re-probe from another network before calling it broken |
| V3 | 22 tenant entries have a placeholder in the hostname and cannot be probed | expected |
| F14 | fleet's add-time validation of an api_key connection (initialize + tools/list) **passes an invalid key** at 25 of the 51 api_key vendors measured on 2026-09-16 (53 listed after Phase 4: Perplexity rejects a wrong key; Composio needs a real server id to measure) — they check the key only at the first tools/call, so a wrong key is saved with a "connected, N tools" confirmation and fails in the first turn. The set moves with the vendors: by 2026-09-25 Braintrust rejected a wrong key and Vultr accepted one — still 25 | **fixed** — the add-time probe now follows the handshake with one read-only tool call (a definite credential rejection fails the add) and a control probe with an invalid key (only a vendor that answers it differently counts as verifying the key); measured live 2026-09-28: a wrong key is refused at 38 of 51 vendors (was 26) and the other 13 are told in the confirmation notice that the key is checked on the first call. `docs/MCP-CATALOG.md`, api-key section |
| F15 | 20 entries that were api_key at the audit also publish OAuth protected-resource metadata on the 401 (`resource_metadata` pointer): Braintrust, Brevo, Buffer, Censys, Coda, fal.ai, Fireflies, Instantly, Kong Konnect, Mollie, Paddle, PagerDuty, Parallel, Raygun, Razorpay, Tavily, Upsun, Vultr, Whop, and Perplexity (added in Phase 4) | **resolved (#1669)** — Fireflies was retyped `oauth` on 2026-10-29 after a live add on fleetdev; on 2026-11-08 the remaining 19 were probed on fleetdev (`POST /api/remote-mcp-servers` + `/authorize` with the hosted callback `https://fleetdev.elcanotek.com/api/oauth/mcp/callback` and browser navigation to the consent/sign-in screen): **11 more are now `auth: oauth`** (`braintrust`, `censys`, `coda`, `fal-ai`, `paddle`, `parallel-task`, `perplexity`, `raygun`, `razorpay`, `vultr` — URL updated from redirecting `vultrmcp.com` to `mcp.vultr.com` — and `whop`), while **8 stay `api_key`** (`tavily` and `pagerduty` are armed nightly key fixtures in `TestCatalogLiveAPIKeyFixtures`, plus PagerDuty publishes no `registration_endpoint`; `brevo`, `buffer`, `instantly`, `kong-konnect`, `mollie`, and `upsun` refuse unauthenticated or non-allowlisted dynamic client registration on a hosted callback) |
| C10 | Composio's documented URL (`…/v3/mcp/{SERVER_ID}?user_id={USER_ID}`) answers 307 to `…/v3/mcp/{SERVER_ID}/mcp?user_id=…`, which fleet refuses to follow; and Composio's own docs require an `x-api-key` header on every MCP request (the default for new organisations) with no OAuth, so the entry's `tenant` shape could never have connected | **fixed in Phase 4** — retyped `api_key` with `api_key_header: x-api-key` on the URL the vendor redirects to (the guided form collects the placeholder values and the key together). Not live-tested: it needs a real Composio server id. The built-in shape test, which had forbidden a placeholder on an api_key entry although the product supports it, now allows it |
| C11 | Synter Ads (community, hidden by default) listed `https://syntermedia.ai/mcp`, which serves the vendor's HTML page to an MCP initialize | **fixed in Phase 4** — the server is at `https://mcp.syntermedia.ai` (answers initialize; rejects a wrong `X-Synter-Key` with 401); `setup_url` now points at the developer portal |
| V4 | `docs_url` answers 403 to a plain GET from the audit box for Coda (Leonardo.Ai's 500 on 2026-09-16 was transient — 200 since); ZoomInfo's was a real 404 | Coda looks like a bot wall, re-check from a browser; ZoomInfo's link replaced with the vendor's current page (the docs moved to its GTM AI rebrand, `docs.gtm.ai`) alongside the nightly smoke |
| C12 | three hosted endpoints missing from the directory, each verified with fleet's discovery on 2026-09-25: **Perplexity** (`api.perplexity.ai/mcp`, api_key as bearer, rejects a wrong key at the handshake), **LaunchDarkly** (`mcp.launchdarkly.com/mcp/launchdarkly`, OAuth, dynamic registration, public client), **CircleCI** (`mcp.circleci.com/v1/mcp`, OAuth, dynamic registration, confidential client via #1488, no scopes published). Zendesk's per-tenant server (`https://{subdomain}.zendesk.com/api/mcp`, OAuth + dynamic registration, scopes read/write) was verified live on Zendesk's own subdomain but held back: Zendesk documents only its MCP *client* feature, and the directory lists nothing without a vendor page to send users to | **added in Phase 4** (Perplexity, LaunchDarkly, CircleCI); Zendesk pending a vendor documentation page. Brave, Discord, MongoDB Atlas, Qdrant and Weaviate were checked and offer no connectable hosted endpoint (self-hosted, or a service-account proxy) |

### The remaining 57 entries (2026-09-16)

The 2026-09-14 probe covered the official OAuth, tenant and open entries. The
other 57 — 51 `api_key`, the four third-party platforms (Composio, Make,
Smithery, Zapier) and the two community self-hosted templates — were swept
on 2026-09-16 to complete the inventory below. An api_key entry has no
discovery to run, so each was asked three things: an MCP `initialize`
without any key; the same with an obviously invalid key attached exactly the
way fleet attaches a real one (`Authorization: Bearer <key>` by default, the
raw key under the entry's `api_key_header`, or the entry's `api_key_query`
parameter); and fleet's own add-time validation — the same code path Connect
runs, `initialize` + `tools/list` over the SSRF-safe client — with that
invalid key. The third-party OAuth entries went through `mcpoauth.Discover`
like the official ones; `docs_url` was fetched for all 57.

Results: every one of the 51 api_key endpoints is alive and speaks MCP,
except Synter Ads, whose URL serves an HTML page (C11). 26 vendors reject the
invalid key at the handshake (HTTP 401/403/400, or a JSON-RPC error that
fleet surfaces), so a mistyped key fails the add with the vendor's message,
as `docs/MCP-CATALOG.md` describes. **25 do not** (F14): they answer
`initialize` and `tools/list` to any bearer, so fleet's add-time check at the
time saved the wrong key with a "connected, N tools" confirmation and the
failure surfaced only at the first tool call (since fixed: F14). 19 of the 51 also advertise OAuth
protected-resource metadata (F15) and could be one-click entries. Zapier and
Make discover cleanly (Make lists no `none` auth method and publishes no
scopes — V1; #1488's confidential retry covers the registration). Smithery's
authorization server lives at its origin and is found once a real `{server}`
is filled in; Composio's documented URL redirects (C10). The two self-hosted
templates have a placeholder hostname and cannot be probed. No api_key entry
is missing a `setup_hint` or `setup_url`.

### Re-check (2026-09-25)

Every entry was probed again nine days later — the same discovery probe for
the 231 official OAuth, tenant and open entries, the same three handshake
checks for the other 57, the bogus-key replay of the add-time validation for
the 51 api_key entries, and the link lint over all 288 `docs_url` — and the
result was diffed against the inventory. The catalog itself had not changed.
281 of 288 rows kept their verdict. What moved: Adobe Creativity and Wrike,
which had answered 403 to everything from the audit network, now complete
discovery (V2 is down to GoCardless, Square having left the directory in Phase 4); Braintrust started rejecting
a wrong key at the handshake and Vultr started accepting one (F14 stays at
25); Leonardo.Ai's documentation page answers 200 (V4 is down to Coda). The
links were otherwise identical: 275 OK, the same 12 warnings, ZoomInfo's
still dead until its corrected URL lands. Rows touched by the re-check carry
`2026-09-25 probe` as their last-verified date; the rest keep the date they
were last actually checked.

### Phase 4 — the directory changes (2026-09-25)

From the findings above and nothing else. Removed: Square and Smartlead
(F11 — SSE-only endpoints fleet cannot speak to). Fixed: Synter Ads (C11 —
the real server, at the `mcp.` host, was hiding behind the vendor's web
page) and Composio (C10 — retyped from `tenant` to `api_key` with the
`x-api-key` header its docs require, on the URL its server redirects to; the
built-in shape test that had forbidden a key entry with a placeholder URL
was wrong about the product and now allows it). Added, each after fleet's own
discovery probe, and for Perplexity the bogus-key replay of the add-time
validation as well: Perplexity, LaunchDarkly and CircleCI (C12). Held back:
Zendesk, whose per-tenant server is live and discoverable but undocumented
by the vendor. The count goes from 288 to 289 (two out, three in); the
Featured shelf is untouched at 20, none community. No entry lacks a
`setup_hint` or `setup_url` where the loader requires one, and no stdio-only
package is listed.

## Appendix — the inventory: every built-in entry (#986 Phase 1)

All 290 entries of `internal/clientconfig/builtin_remote_catalog.yaml` as of
the Phase 4 changes on 2026-09-25 (Fireflies retyped 2026-10-29, Sigma added 2026-11-02, Salesforce made a manual client 2026-11-04, 11 more F15 entries retyped `oauth` 2026-11-08), one row each, sorted by name. Columns follow the plan in
#986: **featured** (★) is the Featured-shelf flag; **can CI hit?** says what
an automated smoke (Phase 2) could do with the entry without a human —
`yes` the endpoint answers `initialize` with no credentials (open); `key-fixture`
it needs a vendor key held as a CI secret (every api_key entry, plus the three
open entries that carry the key in the URL) — no such fixture exists yet;
`oauth-manual` the browser consent step cannot run in CI; `tenant` the URL has
a `{placeholder}` only a customer can fill; `dead-suspect` the endpoint does
not speak MCP. **last verified** is `live` for a real account — on the rig
(the table at the top) or, dated 2026-09-30, on the real deploy (its own
section; Fireflies, 2026-10-29, on fleetdev) — `probe` for a credential-less check — the 2026-09-14
discovery probe (fleet's `mcpoauth.Discover` plus the add-time guards, run on
`main` plus #1488 and #1495; "discovery ✓" means Connect would reach the
vendor's consent screen and says nothing about tool calls) or the 2026-09-16
handshake sweep described above — and `—` when nothing could be checked
(31 tenant entries with a placeholder in the hostname, the two self-hosted
templates, and Render, whose hostname resolves to 127.0.0.1 on the audit box
while public DNS is fine). A row is not re-verified by later releases.

Counts — can CI hit?: yes 11 · key-fixture 42 · oauth-manual 197 · tenant 40 ·
dead-suspect 0. Auth: oauth 197 · tenant 39 · api_key 41 · open 13.
Provenance: official 283 · third_party 5 · community 2. Featured: 21. Last
verified: live 15 · probe 2026-09-14 180 · probe 2026-09-16 33 · probe
2026-09-25 7 · probe 2026-11-02 1 · probe 2026-11-04 1 · probe 2026-11-08 18 · probe 2026-11-11 1 · not probeable 34. These totals are derived from the table
and pinned to it and to the catalog by `scripts/check_catalog_status_test.go`.

| entry | auth | provenance | category | featured | can CI hit? | last verified | probe verdict | notes |
|---|---|---|---|---|---|---|---|---|
| adobe-creativity | oauth | official | design-media | ★ | oauth-manual | 2026-09-25 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); advertises `offline_access`; refresh unverified; third-party authorization server host: ims-na1.adobelogin.com; answered 403 to everything on 2026-09-14 (V2) |
| ahrefs | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| airbyte | oauth | official | data-analytics |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); no scopes published (V1) |
| airtable | oauth | official | productivity | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| airwallex | oauth | official | commerce-payments |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| aiven | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| alchemy | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); no scopes published (V1) |
| algolia | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| alloydb | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| alpha-vantage | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| amazon-ads | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, public client ok |
| amplitude | oauth | official | data-analytics |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; advertises `offline_access`; refresh unverified |
| apify | oauth | official | web-search |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| apollo-io | oauth | official | crm-sales |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| asana | oauth | official | productivity | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| atlassian | oauth | official | productivity | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| attio | oauth | official | crm-sales |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| audioscrape | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| avalara-avatax | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); advertises `offline_access`; refresh unverified |
| aws-knowledge | open | official | knowledge-docs |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| aws-mcp | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| axiom | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| azure-devops | tenant | official | cloud-infrastructure |  | tenant | 2026-09-13 live | live PASS; discovery ✓ | manual client, secret |
| better-stack | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| black-forest-labs | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; advertises `offline_access`; refresh unverified |
| box | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret; no scopes published (V1) |
| braintrust | oauth | official | observability |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `braintrust.dev/signin` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scope `mcp`; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| brevo | api_key | official | marketing-social |  | key-fixture | 2026-11-08 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key; OAuth discovery ✓, registration ✗ on fleetdev (`status 400`) | add-time check rejects a bogus key (HTTP 401); publishes OAuth protected-resource metadata (F15) but dynamic client registration fails (`status 400`) on a hosted callback, so kept `api_key` (#1669) |
| brex | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| bright-data | tenant | official | web-search |  | tenant | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| browserbase | api_key | official | web-search | ★ | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (6 tools listed; the key is checked only at tools/call) (F14) |
| browserstack | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| buffer | api_key | official | marketing-social |  | key-fixture | 2026-11-08 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key; OAuth discovery ✓, registration ✗ on fleetdev (`invalid_client_metadata: Invalid public MCP client registration request`) | add-time check rejects a bogus key (HTTP 401); publishes OAuth protected-resource metadata (F15) with `token_endpoint_auth_methods_supported: ["none"]` yet refuses public client registration, so kept `api_key` (#1669) |
| bugcrowd | api_key | official | security |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (HTTP 401) |
| bugsnag | oauth | official | observability |  | oauth-manual | 2026-09-30 live | live PASS on the real deploy (sign-in, `bugsnag_list_projects`, sign-out → reconnect); discovery ✓ — the 401 names the metadata over plain http; raised to https (F12); registration ✓ | self-registering, confidential client (`client_secret_post`); scopes `api openid profile` |
| buildkite | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| cal-com | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| calendly | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| canva | oauth | official | design-media | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| cartesia | oauth | official | ai-ml |  | oauth-manual | 2026-09-30 live | discovery ✓; add ✗ on a real deploy — dynamic registration refused: `redirect_uris must be a native app URI scheme, loopback http, or an allowlisted https callback` (the rig's localhost callback is loopback, which is why it self-registered there) | entry now `client_registration: manual` + `client_secret: required` with a setup hint (#1665); AS lists no `none` |
| cast-ai | api_key | official | cloud-infrastructure |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (JSON-RPC error on the initialize reply) |
| censys | oauth | official | security |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `accounts.censys.io/login` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scopes `censys.api offline_access`; removes the F14 bogus-key pass on the key path; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| chargebee | tenant | official | commerce-payments |  | tenant | 2026-09-14 probe | discovery ✓ | manual client, public client ok |
| checkly | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| checkout-com | oauth | official | commerce-payments |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| chroma-package-search | api_key | official | databases |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (3 tools listed; the key is checked only at tools/call) (F14) |
| chromatic | tenant | official | development |  | tenant | — | tenant — not probeable without a real tenant value |  |
| chronosphere | tenant | official | observability |  | tenant | — | tenant — not probeable without a real tenant value |  |
| circleci | oauth | official | development |  | oauth-manual | 2026-09-25 probe | discovery ✓ | added in Phase 4 (C12); self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); no scopes published (V1); no revocation endpoint (sign-out clears locally only) |
| clickhouse | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| clickup | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| close | oauth | official | crm-sales |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| cloudflare | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| cloudflare-docs | open | official | knowledge-docs |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| cloudinary | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| cockroachdb | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| coda | oauth | official | productivity |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `coda.io/signin` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scope `mcp:all`; docs_url answers 403 to a plain GET (bot wall?); a connection saved with a key keeps it and shows **Directory changed** (F13) |
| coingecko | open | official | finance |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| coinmarketcap | api_key | official | finance |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 200 with a bogus key | **add-time check passes a bogus key** (14 tools listed; the key is checked only at tools/call) (F14) |
| composio | api_key | third_party | automation |  | tenant | 2026-09-25 probe | not probeable — `{placeholder}` in the URL; the route answers 404 "MCP server not found" for a made-up server id | retyped in Phase 4 (C10): `api_key` with an `x-api-key` header and the URL the vendor's own server redirects to (`…/{SERVER_ID}/mcp?user_id=…`); not live-tested with a real server id |
| confluent | api_key | official | data-analytics |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (HTTP 401) |
| contentful | oauth | official | knowledge-docs |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| context7 | open | official | development |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| coralogix | tenant | official | observability |  | tenant | — | tenant — not probeable without a real tenant value |  |
| craft | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| crisp | api_key | official | customer-support |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (26 tools listed; the key is checked only at tools/call) (F14) |
| cube | tenant | official | data-analytics |  | tenant | — | tenant — not probeable without a real tenant value |  |
| customer-io | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| databricks | tenant | official | data-analytics |  | tenant | — | tenant — not probeable without a real tenant value |  |
| datadog | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| dbt | tenant | official | data-analytics |  | tenant | — | tenant — not probeable without a real tenant value |  |
| deepwiki | open | official | development |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| devin | api_key | official | development |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (22 tools listed; the key is checked only at tools/call) (F14) |
| digitalocean | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| docusign | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| doordash | oauth | official | travel-local |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, public client ok |
| dropbox | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| dune | oauth | official | data-analytics |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| dynatrace | tenant | official | observability |  | tenant | — | tenant — not probeable without a real tenant value |  |
| egnyte | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); no scopes published (V1) |
| elastic-agent-builder | tenant | official | observability |  | tenant | — | tenant — not probeable without a real tenant value |  |
| etherscan | api_key | official | finance |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 200 with a bogus key | **add-time check passes a bogus key** (21 tools listed; the key is checked only at tools/call) (F14) |
| exa | api_key | official | web-search |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (2 tools listed; the key is checked only at tools/call) (F14) |
| expensify | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| expo | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| fal-ai | oauth | official | ai-ml |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `fal.ai/login` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scopes `openid profile email offline_access`; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| fellow | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| fibery | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| figma | oauth | official | design-media | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| financial-datasets | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| firecrawl | api_key | official | web-search |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (3 tools listed; the key is checked only at tools/call) (F14) |
| fireflies | oauth | official | communication |  | oauth-manual | 2026-10-29 live | live PASS on fleetdev (added by URL, sign-in, `fireflies_get_user`, remove); discovery ✓; registration ✓ | retyped from `api_key` on 2026-10-29 (F15): the vendor's MCP page now names OAuth as the way to connect; self-registering, public client ok, PKCE S256, scopes `profile email`; the revocation endpoint lists only `client_secret_post`, so sign-out may clear locally only; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| firefly | api_key | official | cloud-infrastructure |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (JSON-RPC error on the initialize reply) |
| freshdesk | tenant | official | customer-support |  | tenant | — | tenant — not probeable without a real tenant value |  |
| front | oauth | official | customer-support |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| galileo | api_key | official | observability |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (9 tools listed; the key is checked only at tools/call) (F14) |
| gamma | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| github | oauth | official | development | ★ | oauth-manual | 2026-09-10 live | live PASS; discovery ✓ | manual client, secret |
| gitlab | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| globalping | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| gocardless | oauth | official | commerce-payments |  | oauth-manual | 2026-09-14 probe | discovery ✗ — 403 to every unauthenticated request from the audit network (V2) |  |
| google-calendar | oauth | official | productivity | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| google-chat | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| google-cloud | tenant | official | cloud-infrastructure |  | tenant | — | tenant — not probeable without a real tenant value |  |
| google-docs | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| google-drive | oauth | official | productivity | ★ | oauth-manual | 2026-09-10 live | live — tool call BLOCKED by vendor (Developer Preview); discovery ✓ | manual client, secret |
| google-gemini-agent-platform | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| google-gmail | oauth | official | communication | ★ | oauth-manual | 2026-09-30 live | live on the real deploy — sign-in ✓; tool call not completed (the Gmail MCP API was not enabled on the Google project, a setup prerequisite); discovery ✓ | manual client, secret |
| google-maps | api_key | official | travel-local |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (5 tools listed; the key is checked only at tools/call) (F14) |
| google-people | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| google-sheets | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| google-slides | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| google-workspace-self-hosted | tenant | community | productivity |  | tenant | — | not probeable — `{placeholder}` in the URL |  |
| gorgias | oauth | official | customer-support |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| grafana-cloud | oauth | official | observability |  | oauth-manual | 2026-09-14 live | live PASS (connect + tools); discovery ✓ | self-registering, public client ok |
| grain | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| gram | tenant | official | development |  | tenant | — | tenant — not probeable without a real tenant value |  |
| granola | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; advertises `offline_access`; refresh unverified |
| greptile | api_key | official | development |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (21 tools listed; the key is checked only at tools/call) (F14) |
| guru | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| harness | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| heroku | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| hex | oauth | official | data-analytics |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| heygen | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| honeycomb | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| hootsuite | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| hootsuite-lumen | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| hootsuite-nest | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| hubspot | oauth | official | crm-sales | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret; no scopes published (V1) |
| hugging-face | oauth | official | ai-ml | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| ideogram | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| incident-io | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| instantly | api_key | official | marketing-social |  | key-fixture | 2026-11-08 probe | endpoint ✓ — initialize 401 without a key, 200 with a bogus key; OAuth discovery ✓, registration ✗ on fleetdev (`invalid_client_metadata: Dynamic client registration is only available for trusted OAuth clients`) | **add-time check passes a bogus key** (202 tools listed; the key is checked only at tools/call) (F14); publishes OAuth protected-resource metadata (F15) but restricts dynamic client registration to trusted OAuth clients, so kept `api_key` (#1669) |
| intercom | oauth | official | customer-support |  | oauth-manual | 2026-09-14 probe | discovery ✗ — 401 at a metadata location; skipped by decision |  |
| jetbrains-youtrack | tenant | official | development |  | tenant | — | tenant — not probeable without a real tenant value |  |
| jina | api_key | official | web-search |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (22 tools listed; the key is checked only at tools/call) (F14) |
| jotform | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| kiwi-flights | open | official | travel-local |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| klaviyo | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| kong-konnect | api_key | official | development |  | key-fixture | 2026-11-08 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key; OAuth discovery ✓, registration ✗ on fleetdev (`status 403`) | add-time check rejects a bogus key (HTTP 401); publishes OAuth protected-resource metadata (F15) but refuses unauthenticated dynamic client registration (`status 403`), so kept `api_key` (#1669) |
| lambdatest | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| langfuse | api_key | official | observability |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (HTTP 401) |
| langsmith | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| launchdarkly | oauth | official | development |  | oauth-manual | 2026-09-25 probe | discovery ✓ | added in Phase 4 (C12); self-registering, public client ok |
| lemlist | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| leonardo-ai | api_key | official | ai-ml |  | key-fixture | 2026-09-25 probe | endpoint ✓ — initialize 401 without a key, 200 with a bogus key | **add-time check passes a bogus key** (3 tools listed; the key is checked only at tools/call) (F14); docs_url answered 500 on 2026-09-16, 200 since |
| linear | oauth | official | productivity | ★ | oauth-manual | 2026-09-09 live | live PASS; discovery ✓ | self-registering, public client ok |
| linkup | api_key | official | web-search |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (4 tools listed; the key is checked only at tools/call) (F14) |
| looker | tenant | official | data-analytics |  | tenant | — | tenant — not probeable without a real tenant value |  |
| lusha | oauth | official | crm-sales |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| magnific-freepik | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; advertises `offline_access`; refresh unverified |
| mailchimp-mandrill | api_key | official | marketing-social |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | add-time check rejects a bogus key (JSON-RPC error on the initialize reply) |
| mailerlite | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| make | oauth | third_party | automation |  | oauth-manual | 2026-09-16 probe | discovery ✓ | self-registering, secret |
| mapbox | oauth | official | travel-local |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| mercado-libre | oauth | official | commerce-payments |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| mercado-pago | oauth | official | commerce-payments |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| mercury | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| messari | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| meta-ads | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| metabase | tenant | official | data-analytics |  | tenant | — | tenant — not probeable without a real tenant value |  |
| microsoft-365 | tenant | official | productivity | ★ | tenant | — | not probeable — `{placeholder}` in the URL |  |
| microsoft-dataverse | tenant | official | crm-sales |  | tenant | — | tenant — not probeable without a real tenant value |  |
| microsoft-learn | open | official | knowledge-docs |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| microsoft-workiq-calendar | tenant | official | productivity |  | tenant | — | tenant — not probeable without a real tenant value |  |
| microsoft-workiq-mail | tenant | official | communication |  | tenant | — | tenant — not probeable without a real tenant value |  |
| microsoft-workiq-sharepoint | tenant | official | productivity |  | tenant | — | tenant — not probeable without a real tenant value |  |
| microsoft-workiq-teams | tenant | official | communication |  | tenant | — | tenant — not probeable without a real tenant value |  |
| miro | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| mixpanel | oauth | official | data-analytics |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| mollie | api_key | official | commerce-payments |  | key-fixture | 2026-11-08 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key; OAuth discovery ✓, registration ✗ on fleetdev (`invalid_redirect_uri: Each redirect_uri must be a loopback URI or an https URI on an approved MCP vendor domain`) | add-time check rejects a bogus key (HTTP 401); publishes OAuth protected-resource metadata (F15) but refuses non-allowlisted hosted redirect URIs, so kept `api_key` (#1669) |
| monday | oauth | official | productivity | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); no scopes published (V1) |
| motherduck | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| mux | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| nansen | api_key | official | finance |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (46 tools listed; the key is checked only at tools/call) (F14) |
| neon | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| netlify | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| netsuite | tenant | official | finance |  | tenant | — | tenant — not probeable without a real tenant value |  |
| new-relic | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| notion | oauth | official | productivity | ★ | oauth-manual | 2026-09-14 live | live PASS (sharing 2026-09-14); discovery ✓ | self-registering, public client ok |
| octagon | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| omni | tenant | official | data-analytics |  | tenant | — | tenant — not probeable without a real tenant value |  |
| openai-developer-docs | open | official | ai-ml |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| openrouter | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| oracle-autonomous-db | tenant | official | cloud-infrastructure |  | tenant | — | tenant — not probeable without a real tenant value |  |
| orca-security | oauth | official | security |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| otter-ai | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| outreach | oauth | official | crm-sales |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| ovhcloud | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| paddle | oauth | official | commerce-payments |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `login.paddle.com/login` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scopes `email offline_access openid profile`; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| pagerduty | api_key | official | observability |  | key-fixture | 2026-10-01 live | live ✓ on a real deploy — added from the card with the EU endpoint and a bare User API token; `browse_services` returned the account's service through the broker-mounted connection (prefix applied at mount); OAuth discovery ✗ on fleetdev (`authorization server does not support dynamic client registration`) | US host by default, EU service region as a `url_variants` endpoint on the card (added 2026-10-01 after an EU-region User API token was refused by the US host); add-time check rejects a bogus key (HTTP 401); the entry carries `api_key_prefix: "Token token="` since 2026-10-01, so the user pastes only a **User** API token; the US host answers an EU-region token, an account-level REST key and an account without Advanced Permissions alike with `unauthorized` "No permission -- see authorization schemes", and a bare token without the scheme with `invalid_token` "Authentication required"; publishes OAuth protected-resource metadata (F15) without a `registration_endpoint` and is an armed nightly key fixture (#1668), so kept `api_key` (#1669) |
| parallel-search | open | official | web-search |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| parallel-task | oauth | official | web-search |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `platform.parallel.ai/login` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scope `key:read`; removes the F14 bogus-key pass on the key path; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| paypal | oauth | official | commerce-payments | ★ | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| perplexity | oauth | official | web-search |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `console.perplexity.ai/auth/login` 200) | added in Phase 4 (C12); retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scope `perplexity_api`; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| pika | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| pinecone-assistant | tenant | official | databases |  | tenant | — | tenant — not probeable without a real tenant value |  |
| pipedream | api_key | third_party | automation |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (JSON-RPC error on the initialize reply) |
| pipedrive | oauth | official | crm-sales |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| plaid | oauth | official | finance |  | oauth-manual | 2026-09-14 live | live PASS on the 09-14 rig build; discovery ✗ — 401 at a metadata location; skipped by decision |  |
| plain | oauth | official | customer-support |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| plane | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| planetscale | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| polar | oauth | official | commerce-payments |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| posthog | oauth | official | data-analytics |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| postman | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| preset | oauth | official | data-analytics |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| prisma | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| pulumi | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| pydantic-logfire | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| pylon | oauth | official | customer-support |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| railway | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| ramp | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| raygun | oauth | official | observability |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `app.raygun.com/signin` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, 15 scopes (`applications:read …`); a connection saved with a key keeps it and shows **Directory changed** (F13) |
| razorpay | oauth | official | commerce-payments |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `accounts.razorpay.com/auth/` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, no scopes published (V1); a connection saved with a key keeps it and shows **Directory changed** (F13) |
| read-ai | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| recraft | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| render | oauth | official | cloud-infrastructure |  | oauth-manual | — | not probeable from the audit box (its resolver maps the host to 127.0.0.1; public DNS is fine) |  |
| replicate | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| replit | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| retell-ai | api_key | official | ai-ml |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (3 tools listed; the key is checked only at tools/call) (F14) |
| rootly | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| runpod | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| runway | oauth | official | ai-ml |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| sage-intacct | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| saleor | api_key | official | commerce-payments |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (8 tools listed; the key is checked only at tools/call) (F14) |
| salesforce | tenant | official | crm-sales |  | tenant | 2026-11-04 probe | discovery ✓ on a production path (`v1/platform/sobject-reads`, AS login.salesforce.com) and a sandbox path (`v1/sandbox/platform/sobject-reads`, AS test.salesforce.com) | manual client (the admin's External Client App), secret required: AS lists no `none`; one `{server_path}` placeholder replaces `{environment}/platform/{server}`, which could not express a production org; advertises `offline_access`; refresh unverified |
| sanity | oauth | official | knowledge-docs |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| scrapfly | open | official | web-search |  | key-fixture | 2026-09-14 probe | open — key in the URL; probe used a bogus key (answered 401) |  |
| scrapingbee | tenant | official | web-search |  | tenant | — | tenant — not probeable without a real tenant value |  |
| semaphore | oauth | official | development |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| semgrep | oauth | official | security |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| semrush | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; advertises `offline_access`; refresh unverified |
| sentry | oauth | official | observability |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| servicenow | tenant | official | customer-support |  | tenant | — | tenant — not probeable without a real tenant value |  |
| shopify-storefront | tenant | official | commerce-payments |  | tenant | — | tenant — not probeable without a real tenant value |  |
| shortcut | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| sigma | oauth | official | data-analytics |  | oauth-manual | 2026-11-02 probe | discovery ✓ on all 16 regional hosts | self-registering, public client ok; added 2026-11-02 with the GCP (US) host as the default and the other 15 Sigma clouds (every host in Sigma's supported-regions table) as `url_variants`; the 401 asks for `mcp:access`; live add pending a real Sigma account |
| signoz | tenant | official | observability |  | tenant | — | tenant — not probeable without a real tenant value |  |
| similarweb | api_key | official | marketing-social |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (HTTP 401) |
| slack | oauth | official | communication | ★ | oauth-manual | 2026-09-10 live | live PASS with caveats; discovery ✓ | manual client, secret |
| slite | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| smartsheet | api_key | official | productivity |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (HTTP 401) |
| smithery | tenant | third_party | automation |  | tenant | 2026-09-16 probe | not probeable — `{placeholder}` in the URL; origin answers | authorization server found at the origin: https://auth.smithery.ai/{server} |
| snowflake | tenant | official | databases |  | tenant | — | tenant — not probeable without a real tenant value |  |
| socket | oauth | official | security |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| sourcegraph | tenant | official | development |  | tenant | — | tenant — not probeable without a real tenant value |  |
| spacelift | tenant | official | cloud-infrastructure |  | tenant | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| sprout-social | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| stainless | tenant | official | development |  | tenant | — | tenant — not probeable without a real tenant value |  |
| stripe | oauth | official | commerce-payments | ★ | oauth-manual | 2026-09-14 live | live PASS (connect + tools); discovery ✓ | self-registering, public client ok |
| supabase | oauth | official | databases |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| superhuman-mail | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| surveymonkey | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| synter-ads | api_key | community | marketing-social |  | key-fixture | 2026-09-25 probe | endpoint ✓ — initialize 200 without a key, 401 with a bogus key | URL corrected in Phase 4 (C11: the catalog pointed at the vendor's web page; the server is at the `mcp.` host); add-time check rejects a bogus key (HTTP 401); the setup link redirects to a sign-in page until the user has an account |
| tavily | api_key | official | web-search |  | key-fixture | 2026-11-08 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key; OAuth discovery ✓, registration ✓ on fleetdev (`auth.tavily.com` 200) | add-time check rejects a bogus key (HTTP 401); publishes OAuth protected-resource metadata (F15) and completes DCR + consent sign-in, but kept `api_key` because `FLEET_CATALOG_KEY_TAVILY` is an armed nightly smoke fixture in `TestCatalogLiveAPIKeyFixtures` (#1668, #1669) |
| teamwork | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| tenable | api_key | official | security |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 400 with a bogus key | add-time check rejects a bogus key (HTTP 400) |
| thirdweb | open | official | finance |  | key-fixture | 2026-09-14 probe | open — key in the URL; probe used a bogus key (answered 401) |  |
| ticktick | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| tigris | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| tinybird | tenant | official | databases |  | tenant | — | tenant — not probeable without a real tenant value |  |
| todoist | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| trello | oauth | official | productivity |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| twelve-data | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| twilio | open | official | communication |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| typeform | oauth | official | marketing-social |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; advertises `offline_access`; refresh unverified |
| upstox | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| upsun | api_key | official | cloud-infrastructure |  | key-fixture | 2026-11-08 probe | endpoint ✓ — initialize 401 without a key, 200 with a bogus key; OAuth discovery ✓, registration ✗ on fleetdev (`invalid_redirect_uri: hostname "fleetdev.elcanotek.com" does not match any pattern in the allowlist`) | **add-time check passes a bogus key** (19 tools listed; the key is checked only at tools/call) (F14); publishes OAuth protected-resource metadata (F15) but refuses non-allowlisted hosted redirect URIs, so kept `api_key` (#1669) |
| uptime-robot | oauth | official | observability |  | oauth-manual | 2026-09-14 live | live PASS (connect + tools); discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488) |
| val-town | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| vapi | api_key | official | ai-ml |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 401 with a bogus key | add-time check rejects a bogus key (HTTP 401) |
| vercel | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); advertises `offline_access`; refresh unverified |
| victoriametrics-cloud | api_key | official | observability |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (24 tools listed; the key is checked only at tools/call) (F14) |
| vimeo | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| vultr | oauth | official | cloud-infrastructure |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (`mcp.vultr.com/consent` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669) and URL updated from `https://vultrmcp.com/` (which answers 308 to `https://mcp.vultr.com/`) to `https://mcp.vultr.com/`: self-registering, public client ok, PKCE S256, no scopes published (V1); removes the F14 bogus-key pass on the key path; a connection saved with the old URL or key keeps it and shows **Directory changed** (F13) |
| wandb | api_key | official | observability |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 401 without a key, 200 with a bogus key | **add-time check passes a bogus key** (30 tools listed; the key is checked only at tools/call) (F14) |
| webflow | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok; no scopes published (V1) |
| whop | oauth | official | commerce-payments |  | oauth-manual | 2026-11-08 probe | discovery ✓; registration ✓ on fleetdev (consent sign-in at `whop.com/login/` 200) | retyped from `api_key` on 2026-11-08 (F15, #1669): self-registering, public client ok, PKCE S256, scope `admin`; a connection saved with a key keeps it and shows **Directory changed** (F13) |
| wix | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| wiz | oauth | official | security |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| wordpress-com | oauth | official | design-media |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, public client ok |
| wrike | oauth | official | productivity |  | oauth-manual | 2026-09-25 probe | discovery ✓ | manual client, secret; PRM resource `https://mcp.wrike.com/app/mcp` differs from the endpoint (Slack shape; handled since #1471); no revocation endpoint (sign-out clears locally only); answered 403 to everything on 2026-09-14 (V2) |
| x-docs | open | official | knowledge-docs |  | yes | 2026-09-14 probe | open ✓ (initialize 200) |  |
| xero | oauth | official | finance |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| zapier | oauth | third_party | automation | ★ | oauth-manual | 2026-09-16 probe | discovery ✓ | self-registering, public client ok |
| zenhub | api_key | official | productivity |  | key-fixture | 2026-09-16 probe | endpoint ✓ — initialize 200 without a key, 200 with a bogus key | **add-time check passes a bogus key** (21 tools listed; the key is checked only at tools/call) (F14) |
| zerodha-kite | oauth | official | finance |  | oauth-manual | 2026-11-11 probe | discovery ✓ | self-registering, public client ok; upgraded from unauthenticated `login`-tool flow to MCP OAuth 2.1 (`https://mcp.kite.trade/authorize` 200; no revocation endpoint, so sign-out clears locally only) (#2118) |
| zoom | oauth | official | communication |  | oauth-manual | 2026-09-14 probe | discovery ✓ | manual client, secret |
| zoominfo | oauth | official | crm-sales |  | oauth-manual | 2026-09-14 probe | discovery ✓ | self-registering, secret; AS lists no `none`; fleet asks `none`, retries confidential (#1488); docs_url was 404 — replaced with the vendor's current page on `docs.gtm.ai` (ZoomInfo's GTM AI rebrand) |
