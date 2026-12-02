---
name: connector-builder
description: "Build, configure, test, and save custom integrations and connectors right inside Fleet — automatically choosing the best tier (Official MCP server, Custom REST/GraphQL/XHR API connector, or Headless Chromium Playwright browser automation with Co-Piloted Live Browser View for logins/CAPTCHAs/2FA). Use whenever a user, Solutions Engineer, or admin asks to connect a website, portal, or service (create a connection, connect a website/API, integrate a service, or /connector-builder)."
---

# Fleet Connector Builder Studio

When a user, Solutions Engineer, or administrator asks to integrate a website, portal, or API into Fleet, your goal is to deliver a **working, verified connector** that appears in **Settings → Connections** (`/settings/connections`) and is immediately active in the current chat (and optionally shared Fleet-wide with everyone on the box).

You have two purpose-built native tools for this workflow:
- **`connector_studio`** — search Fleet's MCP directory, probe HTTP APIs, inspect websites with headless Chromium + Playwright (capturing DOM selectors and hidden XHR/JSON APIs), launch Co-Piloted Live Browser View sessions for human-assisted login/CAPTCHA/2FA, create custom `http_tools` or `playwright` connectors, and test custom tools end to end.
- **`show_ui`** — collect credentials (API keys, usernames, passwords) and sharing preferences (`personal` vs `everyone`) through an interactive form card using `format: "password"` so secrets are vaulted host-side (`$secret:<field_id>`) and never appear in plaintext in the transcript or prompt history.

---

## The 3-Tier Integration Hierarchy (Always Prefer Higher Tiers)

Always evaluate and choose the highest tier that works for the target service:

1. **Tier 1 — Official / Catalog MCP Server (`connect_mcp`)** *(Best)*
   - Always start by calling `connector_studio(action="search_catalog", query="<vendor or domain>")`.
   - If an official or curated MCP server exists in `catalog_matches` (or `bundled_matches`), use it! Official MCP servers are vendor-maintained and support OAuth or API keys out of the box.

2. **Tier 2 — Custom HTTP / API Connector (`transport="http_tools"`)** *(Preferred Custom Path)*
   - If there is no official MCP server, check whether the service has a REST, GraphQL, or JSON API — either documented by the vendor OR discovered by inspecting the web app's background XHR/fetch calls with a read-only `playwright_browser(action="run", url="...", capture_network=true)` (no card by default; see Step 1), or with `probe_browser` when the calls only start after login steps.
   - Whenever a clean JSON/REST/GraphQL endpoint exists, build a **`transport="http_tools"`** custom connector. Direct HTTP tools are fast, deterministic, and resilient to UI layout changes.

3. **Tier 3 — Headless Chromium + Playwright Browser Connector (`transport="playwright"`)** *(Universal Fallback)*
   - When a legacy portal or website has no usable API and requires real browser navigation, form submission, or DOM table/text extraction, build a **`transport="playwright"`** custom connector backed by Fleet's built-in headless Chromium runner (`playwrightrunner`).
   - If the login flow has a CAPTCHA, 2FA/MFA prompt, or SSO wall, use **Co-Piloted Live Browser View** (`action="start_copilot_session"`) so the user can log in interactively in a live browser tab and hand the authenticated session state (`storage_state` cookies + `localStorage`) straight back to you.

---

## Step-by-Step Workflow

### Step 1 — Search the Catalog & Recon the Target

1. Call `connector_studio(action="search_catalog", query="<service name or domain>")` first.
2. **Check `existing_connections` before you build anything.** It lists the connections the user can already use whose name, account, URL or transport contains a word of your query, so search with the site's host (e.g. `portal.acme.com`) or the service name. Its `scope` says whose it is and who else has it: `personal` (the user's own, not shared), `people` (the user's own, shared with `shared_with_people` named people), `everyone` (the user's own, shared with everyone on this box, and with `shared_with_people` named people when present) or `shared` (someone else's, shared with the user; `owner` names them). One of the user's own with no `scope` is one whose sharing could not be read. A `shared` one with `hidden_by` is not the one the user's chats use: another connection of the same `name` and `account` is (the user's own when `hidden_by` is `own`, else the one that owner shared), so offer that one instead. When one is for the same site or service (compare the host in its `url` with the site the user named), do not build another one silently: tell the user it exists, with its `name` and `scope`, and ask which they want:
   - **Use it as it is**, when its `status` is `connected`. No new connector and no credentials form. Its tools (`mcp_<name>_<tool>`, or `mcp_<name>_<account>_<tool>` for one with an `account`) work in a chat where it is switched on: if they are not in your tool list, ask the user to switch it on in this chat's **Tools** menu (and first in **Settings → Connections**, if it is turned off there). With any other `status` its tools do not work yet, so say what it needs instead: `login_required` or `needs_reauth` needs a new sign-in in **Settings → Connections** (its `hint` says how, when it has one), and `error` needs a look there; for a `shared` one, its owner does that.
   - **Update it** (only the user's own `http_tools` or `playwright` connector). Call `create_custom_connector` with the same `name` and `account`: the save replaces that connector in place — its URL, transport and whole `custom_tools` list, so include every tool it should keep — instead of adding a second one. A save with no `auth_mode` and no credential (`secret_ref` or `password_ref`; for a `playwright` connector also `username_ref` or `session_id`) keeps the stored credentials while its transport stays the same and its URL keeps the same scheme, host and port; a save that changes the transport, scheme, host or port drops them, so collect them again. A save with any of those credentials replaces all the stored credentials with what it carries, so pass every credential the connector needs (collect them with Step 2's form). The save also sets its sharing: `share_scope="everyone"` keeps or makes it shared with everyone and keeps its named people (the user confirms that, as for a new connector); any other value, or none, makes it personal and removes every share, the named people's included. So before you update one whose `scope` is not `personal`, tell the user what the save does to its sharing.
   - **Create a separate one**, only if the user wants that, under a new `name`.

   A `shared` connection can only be changed by its owner, so to change it the user asks the owner. Do not save under a `shared` connection's `name` and `account` unless the user wants their own copy instead of it: the save does not change the shared one, starts with none of the owner's credentials (collect the user's own with Step 2's form), and takes the shared one's place in the user's chats and scheduled tasks.
3. If the user gave you a URL or service name and you need credentials or scope preferences before probing or connecting, render a single, polished **`show_ui`** intake card (see Step 2). In that turn, call nothing else that stages an approval card: end the turn and wait for the submission. What the user submits can change your next step, and a card you stage now is cancelled when you stage another `connector_studio` card after the submission, so the user would see a card they never needed.
4. Every `connector_studio` action except `search_catalog` costs the user an approval card, and so does any browser call with a `fill`, `click`, `press` or `select` step, so stage as few as the task needs. To learn how a public page or API works, use tools that need no card by default:
   - `web_fetch` for API docs and JSON endpoints. It returns a web page as Markdown, so a form's field ids and names are lost.
   - `playwright_browser(action="run", url="...", inspect_dom=true, capture_network=true)` with no steps, or only `goto`, `wait_for`, `extract` and `sleep` steps, for a login page's fields, buttons and selectors and the JSON calls the page makes. It renders the page in headless Chromium, so JavaScript-built pages work too.

### Step 2 — Collect Credentials & Scope Safely with `show_ui` (`format: "password"`)

**Never ask users to type raw passwords or API keys in plain chat messages.** Always collect secrets and scope using `show_ui`:

- Set `"format": "password"` on every `text_input` that collects a password, API key, token, or client secret.
- Fleet's UI masks `format: "password"` fields in the form (`••••`), excludes them from browser `localStorage` drafts, and vaults the submitted value on the host as `"$secret:<field_id>"` before it ever reaches the database or LLM.
- Include a `choice` component (`"variant": "radio"`, id: `"share_scope"`) asking whether the connector should be:
  - `"personal"` — **Just for me** (only visible and usable by the current user)
  - `"everyone"` — **Fleet-wide (Everyone on this box)** (shared with `*` so all teammates and scheduled tasks can use it)
- **Always put the site's URL in the same form, next to the secret fields:** a `text_input` with id `portal_url` (or `url`, `base_url`, `api_url`, or another id ending in `_url`), `"format": "url"`, and `value` prefilled with the address the connector will use. A vaulted `$secret:<field_id>` is used only at the site (scheme, host and port, e.g. `https://portal.acme.com`) named in the same form submission; only when that form named no URL does a full `https://` URL the user types in chat after the submission count instead (and `connect_mcp` of a catalog entry may use the catalog's own host). A URL in the card's title or a section `description`, or in the user's messages before the form, does not count. Leave the URL field out and the save (or any call that uses the credential) is refused before its card, and the user has to fill in a second form. If the credential is used at more than one site, add a URL field for each.

Example `show_ui` credential & scope intake card:

```json
{
  "title": "Configure Acme Portal Connection",
  "components": [
    {
      "type": "section",
      "title": "Connection Details",
      "description": "Passwords and API keys are encrypted host-side and stay sealed on this device.",
      "children": [
        {
          "type": "text_input",
          "id": "portal_url",
          "label": "Portal or API URL",
          "format": "url",
          "value": "https://portal.acme.com",
          "required": true
        },
        {
          "type": "text_input",
          "id": "username",
          "label": "Username / Email (if using login)",
          "placeholder": "you@company.com"
        },
        {
          "type": "text_input",
          "id": "password",
          "label": "Password or API Key",
          "format": "password",
          "placeholder": "Enter password or API token",
          "required": true
        },
        {
          "type": "choice",
          "variant": "radio",
          "id": "share_scope",
          "label": "Who should have access to this connector?",
          "value": "personal",
          "options": [
            { "value": "personal", "label": "Just for me (Personal connection)" },
            { "value": "everyone", "label": "Everyone on this Fleet box (Fleet-wide)" }
          ]
        }
      ]
    }
  ],
  "actions": [
    {
      "id": "connect",
      "label": "Connect & Test",
      "kind": "submit",
      "style": "primary"
    }
  ]
}
```

When the user submits the card, you will receive a message like:
`[UI submission] {"portal_url":"https://portal.acme.com","username":"alice@acme.com","password":"$secret:password","share_scope":"everyone"}`

Pass `"$secret:password"` directly in `secret_ref` or `password_ref` on `connector_studio` — the host resolves the real secret in memory and seals it in `remote_mcp_servers.api_key_enc`.

### Step 3 — Probe & Discover (HTTP or Headless Chromium + Co-Pilot Live View)

- **For REST / GraphQL APIs (`probe_http`)**:
  - Call `connector_studio(action="probe_http", url="...", method="GET", secret_ref="$secret:password", api_key_header="...")`.
  - Inspect the status code and JSON body preview to design accurate tool endpoints and schemas.

- **For Websites & Portals (`probe_browser`)**:
  - A read-only `playwright_browser` run (Step 1) is usually enough to learn a page's selectors. Use `probe_browser` only when you must see the page after login steps that fill and submit the form; it stages a card. You do not need to rehearse a plain login before saving: attach the login tool's test to the save as `test_call` (Step 4), so the one save card runs it.
  - Call `connector_studio(action="probe_browser", url="...", username_ref="...", password_ref="$secret:password", inspect_dom=true, capture_network=true, steps=[...])`.
  - Check `network_calls` in the result! Many web portals fetch clean JSON from an internal `/api/...` or `/graphql` endpoint after login. If you spot a clean API call, prefer wrapping that API or extracting straight from it.
  - Use `{{USERNAME}}` and `{{PASSWORD}}` inside Playwright step `value` fields (e.g. `{"action": "fill", "selector": "input[type=email]", "value": "{{USERNAME}}"}`, `{"action": "fill", "selector": "input[type=password]", "value": "{{PASSWORD}}"}`, `{"action": "click", "selector": "button[type=submit]"}`).

- **When Login Hits a CAPTCHA, 2FA/MFA, or SSO Wall (`start_copilot_session`)**:
  - Do not guess or loop on a blocked login. Immediately call:
    `connector_studio(action="start_copilot_session", url="...", username_ref="...", password_ref="$secret:password", steps=[...])`
  - This launches a live headless Chromium session with real-time JPEG screencasting and interactive mouse/keyboard control, returning `session_id` and `live_view_url` (`/api/browser-sessions/<id>/view?token=...`).
  - Present the link clearly as `[Open Live Browser View](<live_view_url>)`, tell the user what to complete (e.g. *"Click the link to solve the CAPTCHA / enter your 2FA code, then click **Done — Return to Chat** and reply here"*), and **end your turn**.
  - When the user replies that they are done:
    1. Call `playwright_browser(action="snapshot", session_id="<session_id>", inspect_dom=true)` to inspect the authenticated page and design the extraction steps. It needs no approval card by default.
    2. Pass `session_id="<session_id>"` to `connector_studio(action="create_custom_connector", ...)` — Fleet automatically exports the live session's authenticated cookies and `localStorage` (`storage_state`) and seals them into the connector so future tool calls stay logged in!

### Step 4 — Create & Save the Connector (`connect_mcp` or `create_custom_connector`)

- **Official MCP (`connect_mcp`)**:
  ```json
  {
    "action": "connect_mcp",
    "name": "hubspot",
    "url": "https://mcp.hubspot.com/mcp",
    "auth_mode": "oauth",
    "share_scope": "everyone"
  }
  ```
- **Custom HTTP API Connector (`create_custom_connector` with `transport="http_tools"`)**:
  - Define 1 to 6 high-value, well-named `snake_case` tools in `custom_tools`.
  - Use `{param}` placeholders in `url` or `body` matching properties in `input_schema`.
- **Custom Playwright Browser Connector (`create_custom_connector` with `transport="playwright"`)**:
  - Define declarative `steps` (`goto`, `fill`, `click`, `wait_for`, `press`, `select`, `extract`, `sleep`).
  - Include at least one `extract` step (`mode: "text"`, `"table_json"`, `"html"`, or `"attribute"`) so the tool returns structured data from the page.
  - Pass `session_id` if the user authenticated in a Co-Pilot Live Browser session so their `storage_state` cookies are sealed into the connector.
- **Save and test on one card (`test_call`)**: to verify the connector as you save it, above all a tool `test_custom_tool` would refuse (Step 5: a login that fills and submits a form, say), add `"test_call": {"tool_name": "<one of this call's custom_tools>", "tool_args": {...}}` to `create_custom_connector`. The one approval card then says it saves the connector and test-runs that tool once with those arguments, and the result of both comes back together, so do not also stage `test_custom_tool` or a direct call for that check. A failed test still leaves the connector saved: fix the tool and save again with a new `test_call`. That approval covers only this one run; later calls of the connector's tools are approved as they would be without it.

### Step 5 — Verify End-to-End with `test_custom_tool`

Always test every custom connector you create before finishing: a `test_call` on the save (Step 4) counts, and needs no card of its own. Otherwise test a read-only tool with `test_custom_tool`, or, when it has none, one of its own tools called directly (see below):
```json
{
  "action": "test_custom_tool",
  "name": "acme_portal",
  "tool_name": "get_dashboard_summary",
  "tool_args": {}
}
```
`test_custom_tool` runs read-only tools only: an `http_tools` tool that uses `GET`, or a `playwright` tool with no `fill`, `click`, `press` or `select` step whose name does not start or end with a write verb (`create`, `update`, `delete`, `remove`, `destroy`, `submit`, `write`). Any other tool is refused there, so do not call `test_custom_tool` on it. Call the connector's own tool (`mcp_<name>_<tool>`, e.g. a login tool that fills and submits a form) directly instead: it goes through the approval gate on its own, and its result is the test. When you are saving the connector anyway, attach that test to the save as `test_call` (Step 4) instead, so one card covers both.

If `test_custom_tool` reports an error (e.g., a selector timed out or an endpoint path was wrong), fix the tool definition and call `create_custom_connector` again (calling `create_custom_connector` with the same `name` updates the custom connector in place) and re-test until it succeeds!

### Step 6 — Delight the User with a Clear Summary

Once verified, present a concise summary showing:
- **Connector name & type**: e.g. `acme_portal` (`Custom API` or `Browser Automation` or `Official MCP`)
- **Access scope**: Personal (`Just for you`) or Fleet-wide (`Shared with everyone on this box`)
- **Registered tools**: List each `mcp_<name>_<tool>` and what it does
- **Live verification result**: Briefly show the real data returned by the test
- **Where to manage it**: Link to [Settings → Connections](/settings/connections)
