# Approval alerts (`approval_alerts`)

When a conversation turn stages a blocking approval card (a critical tool call,
an outbound email, a scheduled task proposal, etc.), Fleet can send an
out-of-band alert to the user through **any configured MCP server** — most
commonly the bundle's outbound email connector (`ses_outbound`) or a user's /
workspace-shared Slack connection (`slack`), or any future MCP connector such
as SMS/texting.

Unlike agent tool calls, approval alerts are **deterministic and never invoke
an LLM**: Fleet renders the rule's argument templates directly in Go and calls
the target MCP tool host-side through either the credential-owning MCP broker
(for bundle connectors) or the user's connected remote MCP overlay (for hosted
OAuth/API-key connectors like Slack).

An alert is a notice with a link. To let people read the request and answer it in
a direct message, see approving from
[Slack](SLACK-APPROVALS.md) or [Microsoft Teams](TEAMS-APPROVALS.md).

## Manifest configuration

Declare an ordered `approval_alerts:` list in `manifest.yaml`:

```yaml
approval_alerts:
  # 1) Optional Slack alert: stays dark until FLEET_APPROVAL_ALERT_SLACK_CHANNEL
  #    is set in fleet.env and the user (or workspace) connects Slack under
  #    Settings -> Connections. stop_on_success skips the email fallback below
  #    when Slack delivers.
  - name: slack-channel
    enabled_env: ["FLEET_APPROVAL_ALERT_SLACK_CHANNEL"]
    server: slack
    source: remote
    tool: slack_send_message
    audience: once
    stop_on_success: true
    args:
      # Accepts a Slack channel ID (C...) or a Slack user ID (U...) for a DM.
      channel_id: "${FLEET_APPROVAL_ALERT_SLACK_CHANNEL:-}"
      message: "*Action needed in {{.AppName}}* — {{.UserEmail}} has an approval waiting ({{.ToolLabel}}) in *{{.ConversationTitle}}*.\n<{{.ChatURL}}|Open chat to review>"

  # 2) Default outbound email alert via the bundle's ses_outbound connector.
  #    Stays dark automatically when ses_outbound is not configured on the box.
  #    audience: participants alerts the owner in 1:1 chats and every active
  #    participant in Multiplayer chats (switch to actor or owner if preferred).
  #    private: true keeps personal approval notices out of the shared Outbox.
  - name: email-owner
    server: ses_outbound
    source: bundle
    tool: send_email
    audience: participants
    args:
      to_email: "{{.RecipientEmail}}"
      subject: "[{{.AppName}}] Action needed: approval waiting"
      content: |
        Action is needed in {{.AppName}} before your conversation can continue.

        Conversation: {{.ConversationTitle}}
        Waiting for approval: {{.ToolLabel}}
        Open chat: {{.ChatURL}}
      content_type: "text/plain"
      private: true
```

### Rule fields

| Field | Required | Default | Meaning |
|---|---|---|---|
| `name` | yes | — | Unique rule identifier (used in logs and cooldown keys). |
| `enabled` | no | `true` | Static toggle; set `false` to disable a rule without deleting it. |
| `enabled_env` | no | `[]` | Host env-var gate (all listed vars must be non-empty for the rule to fire). Registered in Fleet's `.env` allowlist automatically. |
| `server` | yes | — | Target MCP server name (bundle `mcp_servers[].name` or remote MCP server name such as `slack`). |
| `source` | no | `auto` | `auto` (bundle if `server` is declared in `mcp_servers`, else `remote`), `bundle`, or `remote`. |
| `account` | no | `""` | Optional named account/seat for multi-account bundle or remote servers. |
| `tool` | yes | — | Bare MCP tool name to invoke on `server` (e.g. `send_email`, `slack_send_message`). |
| `cooldown_seconds` | no | `60` | Per-`(rule, user, conversation)` dedup window. Prevents a batch of cards staged in one turn from sending a burst of alerts. `0` disables cooldown. |
| `stop_on_success` | no | `false` | When `true`, stops evaluating later rules once this rule delivers (or while it is within its cooldown window after a recent delivery). |
| `audience` | no | `actor` | Who to alert: `actor` (user whose turn staged the card), `owner` (conversation owner), `participants` (owner, acting user, and explicitly added non-excluded Multiplayer participants who can open the chat now: an address with no account, a disabled account or a viewer is skipped, and a Lockdown chat, which under `FLEET_LOCKDOWN_ONLY` is every chat, alerts only the owner and acting user; it never broadcasts to an entire team/workspace), or `once` (one delivery per conversation cooldown window, ideal for a shared Slack channel). Every audience but `once` skips a person whose account is disabled or missing, the owner included. |
| `args` | yes | — | Tool argument map. String values (including inside nested maps/slices) are rendered as Go `text/template`s; booleans, numbers, and other scalar types are preserved as native JSON values. |

### Template variables

Every string value in `args` is rendered with `text/template` (`missingkey=error`,
syntax-checked at bundle load time by `fleet validate-config`):

| Variable | Value |
|---|---|
| `{{.UserEmail}}` | Email of the user whose turn staged the approval card. |
| `{{.OwnerEmail}}` | Conversation owner's email (same as `UserEmail` outside Multiplayer chats). |
| `{{.RecipientEmail}}` | Specific recipient being alerted for this delivery (varies per participant when `audience: participants`). |
| `{{.Participants}}` | Comma-separated list of active conversation participants (owner + Multiplayer roster). |
| `{{.ConversationID}}` | Conversation UUID. |
| `{{.ConversationTitle}}` | Conversation title (whitespace-collapsed, capped at 120 chars; defaults to `"Untitled conversation"`). |
| `{{.ChatURL}}` | Deep link to the conversation (`<FLEET_PUBLIC_BASE_URL or FLEET_PUBLIC_URL>/chat?c=<id>`, or `/chat?c=<id>` when no public URL is set). |
| `{{.ToolName}}` | Raw staged tool name (e.g. `mcp_pubmatic_mcp_update_deal`). |
| `{{.ToolLabel}}` | Friendly label (`update_deal (pubmatic_mcp)` when the MCP server is known, else `ToolName`). |
| `{{.ApprovalID}}` | Staged approval UUID. |
| `{{.AppName}}` | Bundle `branding.app_name` (defaults to `"Fleet"`). |

### Adding a new alert MCP (e.g. SMS / texting)

Because rules target any bundle or remote MCP server declaratively, adding a
texting, Microsoft Teams, or PagerDuty alert requires no Fleet code changes:
register the MCP server in `mcp_servers:` (or connect it as a remote MCP) and
add a rule under `approval_alerts:` naming its `server`, `tool`, and `args`.

## Security and operational posture

- **Zero LLM involvement:** alerts never start a model turn, consume tokens, or
  pass through prompt evaluation.
- **No staged arguments leave Fleet:** `ApprovalAlertContext` carries only safe
  metadata (conversation title, link, tool label, user email). Staged tool
  arguments never enter the alert payload.
- **Host-side credentials:** bundle MCP calls execute through Fleet's
  out-of-process MCP broker; remote MCP calls execute through the user's
  authenticated `remotemcp` overlay. Secrets never enter logs or templates.
- **Fail-open, non-blocking:** alerts run in a detached, time-bounded (30s)
  goroutine tracked by `Server.DrainTurns`. A dark server, disconnected remote
  MCP, or transient failure is logged and never blocks or fails approval
  staging, and releases the cooldown slot so a fallback rule or later card can
  deliver.
- **Blocking approvals only:** `notify`-mode and `autonomous`-mode actions
  execute immediately without waiting on a human and do not trigger approval
  alerts.

## Admin UI & live configuration

Administrators can view, edit, reorder, test, and disable approval alert rules
directly in **Settings → Admin → Approval alerts** (`/settings/admin/alerts`)
without editing `manifest.yaml` or restarting Fleet:

- **Live workspace override:** saving from the Admin UI persists the ordered
  rules in `chat.workspace_settings` (`approval_alerts_rules`), taking effect
  immediately on the next staged approval card. Saving an empty list explicitly
  disables all approval alerts for the workspace.
- **Revert to bundle defaults:** `Reset to bundle defaults` clears the workspace
  override so Fleet falls back to the bundle's `manifest.yaml` rules again.
- **Guided presets & arbitrary MCP tools:** built-in presets for outbound email
  (`ses_outbound` / `send_email`) and Slack (`slack` / `slack_send_message`)
  provide guided fields, while any rule can switch to the full key-value
  argument editor (supporting string templates, booleans, numbers, and JSON)
  and pick from discovered bundle and remote MCP servers.
- **Live test send:** `POST /api/admin/approval-alerts/test` validates the rule,
  renders templates with synthetic safe metadata for the calling admin, and
  invokes the target MCP tool host-side bypassing cooldown.

Admin HTTP endpoints (all admin-gated behind `adminMiddleware`):

| Endpoint | Purpose |
|---|---|
| `GET /api/admin/approval-alerts` | Effective rules, manifest defaults, per-rule `enabled_env` gate status, provenance, and discovered MCP servers/tools. |
| `PUT /api/admin/approval-alerts` | Validate (schema + template execution) and save a workspace override. |
| `DELETE /api/admin/approval-alerts` | Remove the workspace override and revert to `manifest.yaml`. |
| `POST /api/admin/approval-alerts/test` | Fire one synthetic test alert to the calling admin bypassing cooldown. |

## Individual user opt-out

Any signed-in user can mute all approval alerts — or mute individual active
rules (for example, turning off a noisy shared Slack channel or email alerts
while keeping another channel on) — under **Settings → General → Approval
alerts** (`GET/PUT /api/approval-alert-prefs`, persisted in
`chat.user_approval_alert_prefs`). Muting applies only to that user: in
Multiplayer chats other participants still receive alerts, and skipping a muted
rule does not consume cooldown or trigger `stop_on_success` so fallback rules
continue to work when only one rule is muted.

## Honest scope

- Cooldown state is held in process memory (per Fleet instance) and resets on
  restart.
- When targeting a `remote` MCP server such as Slack, the alert uses the
  acting user's own connected seat (or a workspace-shared seat shared with
  them); users without a connected seat skip the remote rule cleanly and fall
  through to any subsequent rule (such as `ses_outbound`).
