package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
)

// ConnectorStudioToolName is the canonical name of the interactive tool that
// helps users, Solutions Engineers, and admins discover, probe, build, test,
// and save custom connectors right inside Fleet.
const ConnectorStudioToolName = "connector_studio"

// Supported actions on connector_studio.
const (
	ConnectorStudioActionSearchCatalog       = "search_catalog"
	ConnectorStudioActionProbeHTTP           = "probe_http"
	ConnectorStudioActionProbeBrowser        = "probe_browser"
	ConnectorStudioActionStartCopilotSession = "start_copilot_session"
	ConnectorStudioActionConnectMCP          = "connect_mcp"
	ConnectorStudioActionCreateCustom        = "create_custom_connector"
	ConnectorStudioActionTestCustomTool      = "test_custom_tool"
)

// ConnectorStudioToolSpec defines a single declarative tool inside a custom
// HTTP ("http_tools") or Playwright ("playwright") connector.
type ConnectorStudioToolSpec struct {
	Name        string                  `json:"name" description:"Snake_case tool name (e.g. 'list_campaigns', 'get_daily_metrics', 'export_report')."`
	Description string                  `json:"description" description:"Clear 1-2 sentence description of what the tool returns and when the model should call it."`
	Method      string                  `json:"method,omitempty" description:"For 'http_tools': HTTP verb ('GET', 'POST', 'PUT', 'PATCH', 'DELETE'). Defaults to 'GET'."`
	URL         string                  `json:"url" description:"Target https:// URL or path (may contain {param} placeholders matching properties in input_schema)."`
	Headers     map[string]string       `json:"headers,omitempty" description:"Optional static non-secret headers (e.g. {'Accept': 'application/json'}). Never put secrets here; secrets are injected automatically from the connector's sealed credential."`
	Body        string                  `json:"body,omitempty" description:"Optional request body template for POST/PUT/PATCH (may contain {param} placeholders)."`
	InputSchema map[string]any          `json:"input_schema,omitempty" description:"JSON Schema object describing the tool's parameters (e.g. {'type':'object','properties':{'query':{'type':'string'}}})"`
	Steps       []playwrightrunner.Step `json:"steps,omitempty" description:"For 'playwright' connectors: ordered browser steps ('goto', 'fill', 'click', 'wait_for', 'press', 'select', 'extract', 'sleep'). Use '{{USERNAME}}' and '{{PASSWORD}}' in step values and '{param}' for tool arguments."`
}

// ConnectorStudioParams is the schema-generating input struct for connector_studio.
type ConnectorStudioParams struct {
	Action string `json:"action" description:"One of: 'search_catalog' (check Fleet's 75+ official MCP catalog and existing connections first; when an existing connection is for the same site, ask the user before building another), 'probe_http' (test a REST/GraphQL/OpenAPI endpoint host-side with SSRF guard and vaulted secret injection), 'probe_browser' (inspect a website or login flow with local headless Chromium + Playwright, capturing DOM selectors and hidden XHR/JSON APIs), 'start_copilot_session' (open a live Co-Piloted Chromium session and return a live_view_url so the user can solve a CAPTCHA/2FA/SSO login), 'connect_mcp' (register an official/remote MCP server), 'create_custom_connector' (create, or update under the same name and account, and mount a custom 'http_tools' or 'playwright' connector in Settings → Connections), or 'test_custom_tool' (verify a saved custom connector tool end-to-end)."`

	// search_catalog
	Query string `json:"query,omitempty" description:"'search_catalog': vendor name, domain, or keyword (e.g. 'hubspot', 'slack', 'pagerduty', 'acme.com')."`

	// shared connector identity & sharing
	Name       string `json:"name,omitempty" description:"Connector name in snake_case (e.g. 'acme_portal', 'stripe', 'internal_bi'). Tools will register as mcp_<name>_<tool>."`
	Account    string `json:"account,omitempty" description:"Optional seat label when adding a second account under the same connector name (e.g. 'work', 'personal')."`
	ShareScope string `json:"share_scope,omitempty" description:"'personal' (default: only for the current user) or 'everyone' (fleet-wide: shared with '*' Everyone on this box in Settings → Connections)."`

	// probe_http / probe_browser / connect_mcp / create_custom_connector
	URL          string            `json:"url,omitempty" description:"Target https:// URL (MCP endpoint for 'connect_mcp', base URL for 'create_custom_connector', or target URL for 'probe_http'/'probe_browser'/'start_copilot_session')."`
	Method       string            `json:"method,omitempty" description:"'probe_http': HTTP method (default 'GET')."`
	Headers      map[string]string `json:"headers,omitempty" description:"'probe_http': optional non-secret HTTP headers."`
	Body         string            `json:"body,omitempty" description:"'probe_http': optional request body."`
	AuthMode     string            `json:"auth_mode,omitempty" description:"'connect_mcp' or 'create_custom_connector': 'api_key', 'open', or 'oauth' (MCP only)."`
	APIKeyHeader string            `json:"api_key_header,omitempty" description:"Header name for api_key auth (e.g. 'X-API-Key' or 'Authorization'); empty defaults to 'Authorization: Bearer <key>'."`
	APIKeyPrefix string            `json:"api_key_prefix,omitempty" description:"Optional scheme prefix before the key under api_key_header (e.g. 'Token token=' or 'Basic ')."`
	APIKeyQuery  string            `json:"api_key_query,omitempty" description:"Optional query parameter name when the vendor authenticates via URL query param instead of a header."`

	// Host-side vaulted secret references (from show_ui format='password' submissions)
	SecretRef   string `json:"secret_ref,omitempty" description:"Vaulted secret reference '$secret:<field_id>' from a show_ui password submission (or raw API key if typed). Resolved host-side and sealed into remote_mcp_servers.api_key_enc."`
	UsernameRef string `json:"username_ref,omitempty" description:"Username or '$secret:<field_id>' reference for browser login probes and Playwright connectors."`
	PasswordRef string `json:"password_ref,omitempty" description:"Vaulted password reference '$secret:<field_id>' from a show_ui password submission for browser login probes and Playwright connectors."`

	// Browser probing / Co-Pilot session / Playwright custom connectors
	SessionID      string                    `json:"session_id,omitempty" description:"Co-Pilot live browser session_id from 'start_copilot_session' (or playwright_browser). Passing session_id to 'probe_browser' inspects that live session; passing it to 'create_custom_connector' seals its authenticated cookies/localStorage (storage_state) into the connector!"`
	Steps          []playwrightrunner.Step   `json:"steps,omitempty" description:"'probe_browser' / 'start_copilot_session': declarative Playwright steps to run."`
	InspectDOM     bool                      `json:"inspect_dom,omitempty" description:"'probe_browser': inspect interactive DOM elements and selectors."`
	CaptureNetwork bool                      `json:"capture_network,omitempty" description:"'probe_browser': capture XHR/fetch/JSON/GraphQL API calls made by the page."`
	Transport      string                    `json:"transport,omitempty" description:"'create_custom_connector': 'http_tools' (preferred whenever a REST/JSON/GraphQL API is available or discovered) or 'playwright' (headless Chromium browser automation fallback)."`
	CustomTools    []ConnectorStudioToolSpec `json:"custom_tools,omitempty" description:"'create_custom_connector': list of tools to register on this custom connector."`

	// create_custom_connector: one test run under the same approval
	TestCall *ConnectorStudioTestCall `json:"test_call,omitempty" description:"'create_custom_connector' (and its update aliases) only: one test run of a tool this same call defines. The approval card says that approving saves the connector AND runs this tool once with exactly these arguments; the test runs right after the save, only if the save succeeded, and the result of both comes back together. The approval covers only this one run: later calls of the connector's tools are approved as they would be without it (by default, a tool that changes something asks each time)."`

	// test_custom_tool
	ToolName string         `json:"tool_name,omitempty" description:"'test_custom_tool': name of the custom tool to invoke (without the mcp_<connector>_ prefix)."`
	ToolArgs map[string]any `json:"tool_args,omitempty" description:"'test_custom_tool': arguments object to pass to the custom tool."`
}

// ConnectorStudioTestCall is create_custom_connector's optional test run: one
// call of one tool defined in the same create call, approved on the same card
// as the save (docs/CONNECTOR-BUILDER.md, ADR-0124).
type ConnectorStudioTestCall struct {
	ToolName string         `json:"tool_name" description:"Name of one of the tools in custom_tools of this same call (without the mcp_<connector>_ prefix)."`
	ToolArgs map[string]any `json:"tool_args,omitempty" description:"Arguments object for that one test run; omit for none. Shown on the approval card and run exactly as given."`
}

// MaxConnectorStudioTestArgsBytes bounds a test call's encoded tool_args: the
// card shows them whole, so they must fit on it.
const MaxConnectorStudioTestArgsBytes = 2048

// CheckTestCall refuses a test_call that could not run as the card would
// describe it: on an action other than create_custom_connector, without a
// tool name, naming a tool this call does not define, or with arguments too
// long to show whole. nil when there is no test_call.
func (p ConnectorStudioParams) CheckTestCall() error {
	tc := p.TestCall
	if tc == nil {
		return nil
	}
	if NormalizeConnectorStudioAction(p.Action) != ConnectorStudioActionCreateCustom {
		return fmt.Errorf("test_call is only accepted with action %q", ConnectorStudioActionCreateCustom)
	}
	name := strings.TrimSpace(tc.ToolName)
	defined := make([]string, 0, len(p.CustomTools))
	found := false
	for _, t := range p.CustomTools {
		n := strings.TrimSpace(t.Name)
		defined = append(defined, n)
		found = found || (name != "" && n == name)
	}
	switch {
	case name == "":
		return errors.New("test_call.tool_name is required: name one of the tools in custom_tools")
	case !found:
		return fmt.Errorf("test_call.tool_name %q is not one of the tools this call defines in custom_tools (%s)", name, strings.Join(defined, ", "))
	}
	// A saved connector's tools take their credentials from the connection;
	// the transports refuse a vault reference in an argument, and would only
	// do so after the save.
	if ArgsCarryVaultReference(tc.ToolArgs) {
		return errors.New("test_call.tool_args carries a $secret: reference: a saved connector's tools take their credentials from the connection itself (password_ref, secret_ref), not from tool arguments")
	}
	if b, err := json.Marshal(tc.ToolArgs); err != nil {
		return fmt.Errorf("test_call.tool_args: %w", err)
	} else if len(b) > MaxConnectorStudioTestArgsBytes {
		return fmt.Errorf("test_call.tool_args is %d bytes encoded; the approval card shows them whole, so they may be at most %d", len(b), MaxConnectorStudioTestArgsBytes)
	}
	return nil
}

// CheckConnectorStudioTestCall is CheckTestCall for a call's raw arguments, as
// the approval gate sees them before a card exists. It also refuses a
// test_call whose shape the tool could not decode (a tool_name that is not a
// string, tool_args that are not a JSON object), naming what is wrong instead
// of the decoder's error. nil when the arguments carry no test_call, or are not
// a JSON object at all (the tool reports that itself).
func CheckConnectorStudioTestCall(rawInput string) error {
	// Decoded the way the tool decodes its parameters, so a differently cased
	// or repeated key resolves to the same test_call the call would run.
	var outer struct {
		TestCall json.RawMessage `json:"test_call"`
	}
	if err := json.Unmarshal([]byte(rawInput), &outer); err != nil {
		return nil //nolint:nilerr // not a JSON object: the tool reports that itself
	}
	if raw := bytes.TrimSpace(outer.TestCall); len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var shape struct {
		ToolName json.RawMessage `json:"tool_name"`
		ToolArgs json.RawMessage `json:"tool_args"`
	}
	if json.Unmarshal(outer.TestCall, &shape) != nil {
		return errors.New(`test_call must be an object: {"tool_name": "<one of custom_tools>", "tool_args": {...}}`)
	}
	if n := bytes.TrimSpace(shape.ToolName); len(n) > 0 && n[0] != '"' {
		return errors.New("test_call.tool_name must be a string")
	}
	if a := bytes.TrimSpace(shape.ToolArgs); len(a) > 0 && a[0] != '{' && !bytes.Equal(a, []byte("null")) {
		return errors.New("test_call.tool_args must be a JSON object")
	}
	// Numbers kept as written, as the card and the executor decode them, so
	// the size bound measures the arguments that will be shown and sent.
	var p ConnectorStudioParams
	dec := json.NewDecoder(strings.NewReader(rawInput))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("the arguments do not decode, so the test call could not be shown or run: %w", err)
	}
	return p.CheckTestCall()
}

// ConnectorStudioHandler executes connector_studio actions for the turn's user.
// Injected onto the turn context by httpapi. egress is the network posture
// the call runs under (ADR-0127): the turn's, handed over by the tool, or the
// staging conversation's when an approved card runs. The handler applies
// ConnectorStudioEgressRefusal and holds its browser runs, live sessions and
// probes to egress.
type ConnectorStudioHandler func(ctx context.Context, egress HostEgress, params ConnectorStudioParams) (any, error)

// errConnectorStudioSealed refuses connector_studio in a run with no outside
// network: every action builds, probes or tests a connection to a site.
var errConnectorStudioSealed = fmt.Errorf("connector_studio is unavailable: %w", errEgressSealed)

// ConnectorStudioEgressRefusal returns the refusal connector_studio gives a
// call under egress before any work, or nil (ADR-0127). The handler applies
// it, and so does the approval stager's precheck, so a call the executor is
// certain to refuse never becomes a card.
//
//   - sealed: every action (the tool is not offered there at all).
//   - allowlisted: probe_http's url, and probe_browser's and
//     start_copilot_session's url and goto steps, must be HTTPS to an
//     allowlisted host; probe_browser may not drive a live session that
//     started without the allowlist (sessionHostRestricted reports that for a
//     session the caller may use; ok false: no such session, which the
//     executor's own lookup reports). The handler also holds every browser
//     connection to the allowlist (BrowserHostPolicy) and probe_http's
//     redirects, and saved connectors' browser tools follow it when tested.
//
// connect_mcp, create_custom_connector and test_custom_tool reach a site only
// through the connector itself, which is brokered like every connector
// (ADR-0036); a saved browser connector's runs follow the posture of the run
// that calls it.
func ConnectorStudioEgressRefusal(egress HostEgress, params ConnectorStudioParams, sessionHostRestricted func(sessionID string) (restricted, ok bool)) error {
	if egress.Sealed() {
		return errConnectorStudioSealed
	}
	if !egress.Restricted() {
		return nil
	}
	switch NormalizeConnectorStudioAction(params.Action) {
	case ConnectorStudioActionProbeHTTP:
		return CheckBrowserTargets(egress, []string{params.URL}, nil)
	case ConnectorStudioActionStartCopilotSession:
		return CheckBrowserTargets(egress, []string{params.URL}, params.Steps)
	case ConnectorStudioActionProbeBrowser:
		if err := CheckBrowserTargets(egress, []string{params.URL}, params.Steps); err != nil {
			return err
		}
		if sid := strings.TrimSpace(params.SessionID); sid != "" && sessionHostRestricted != nil {
			if restricted, ok := sessionHostRestricted(sid); ok && !restricted {
				return errSessionUnrestricted
			}
		}
	}
	return nil
}

type connectorStudioHandlerKey struct{}

// WithConnectorStudioHandler attaches a per-turn ConnectorStudioHandler to ctx.
func WithConnectorStudioHandler(ctx context.Context, h ConnectorStudioHandler) context.Context {
	if h == nil {
		return ctx
	}
	return context.WithValue(ctx, connectorStudioHandlerKey{}, h)
}

func connectorStudioHandlerFromContext(ctx context.Context) ConnectorStudioHandler {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(connectorStudioHandlerKey{}).(ConnectorStudioHandler)
	return h
}

const connectorStudioDescription = `Build, probe, test, and register integrations and custom connectors in Fleet — from official MCP servers (Tier 1), to custom REST/GraphQL HTTP API connectors (Tier 2), to local Playwright + headless Chromium browser connectors with Co-Piloted Live Browser View (Tier 3).

Always follow the 3-tier hierarchy:
1. Tier 1 — Official / Catalog MCP ('search_catalog' → 'connect_mcp'):
   Call 'search_catalog' first! If an official MCP server exists in Fleet's catalog (or at the vendor's /mcp endpoint), connect it via 'connect_mcp' (or give the user the OAuth button in Settings → Connections).
2. Tier 2 — Custom HTTP API Connector ('probe_http' → 'create_custom_connector' with transport='http_tools'):
   If there is no MCP server, check for a REST, GraphQL, or JSON API (or discover the JSON/XHR endpoints the web app calls with a read-only playwright_browser run with capture_network=true, which needs no approval card by default, or with 'probe_browser' when they only start after login steps). Verify the endpoint with 'probe_http', then call 'create_custom_connector' with transport='http_tools' and test it with 'test_custom_tool'.
3. Tier 3 — Local Playwright + Chromium Browser Connector ('probe_browser' / 'start_copilot_session' → 'create_custom_connector' with transport='playwright'):
   When a site has no usable API and requires browser interaction, learn its fields and selectors with a read-only playwright_browser run (action='run', inspect_dom=true, capture_network=true, no 'fill'/'click'/'press'/'select' steps), which needs no approval card by default; use 'probe_browser' only when you must see the page after login steps. Inspect a Co-Pilot session with playwright_browser(action='snapshot', session_id, inspect_dom=true), which needs no approval card by default. If the site blocks login with a CAPTCHA, 2FA, or SSO wall, call 'start_copilot_session' to get a 'live_view_url', hand that link to the user so they can log in live in their browser, and END YOUR TURN. Once they reply, pass that 'session_id' into 'create_custom_connector' (transport='playwright') to seal the authenticated session cookies (storage_state) + credentials into the connector, and verify it with a 'test_call' on that same save (or 'test_custom_tool' for a read-only tool)!

Existing connections: 'search_catalog' also returns existing_connections, the connections the user can already use whose name, account, URL or transport contains a word of the query (so search with the site's host or the service name). Scope 'personal' (not shared), 'people' (shared with 'shared_with_people' named people) or 'everyone' (shared with everyone on this box) is the user's own connection (no scope: its sharing could not be read); 'shared' is someone else's, shared with them ('owner' names who); one with 'hidden_by' is not the one the user's chats use (another connection of the same name and account is: the user's own when hidden_by is 'own', else the one that owner shared), so offer that one instead. When one is for the same site or service the user asked for, do not build another one silently: tell the user it exists (its name and scope) and ask whether to
- use it as is, when its status is 'connected': no new connector and no credentials form; its tools (mcp_<name>_<tool>, or mcp_<name>_<account>_<tool> for one with an account) work in a chat where it is switched on, so if they are not in your tool list, ask the user to switch it on in this chat's Tools menu (and first in Settings → Connections, if it is turned off there). With any other status its tools do not work yet: 'login_required' or 'needs_reauth' needs a new sign-in in Settings → Connections (see its hint, when it has one), 'error' needs a look there, and for a 'shared' one its owner does that;
- update it (only the user's own http_tools or playwright connector): 'create_custom_connector' with the same 'name' and 'account' replaces that connector in place (its URL, transport and whole tool list, so include every tool it should keep) instead of adding a second one; a save with no auth_mode and no credential (secret_ref or password_ref; for playwright also username_ref or session_id) keeps the stored credentials while its transport stays the same and its URL keeps the same scheme, host and port (a change of transport, scheme, host or port drops them), and a save with any of them replaces all of them; share_scope='everyone' keeps or makes it shared with everyone (and keeps its named people), and any other value, or none, makes it personal and removes every share it has, so tell the user first when it is shared;
- or create a separate one under a new 'name', only if the user wants that.
A 'shared' connection can only be changed by its owner. Do not save under its name and account unless the user wants their own copy instead of it: the save does not change it, starts with none of the owner's credentials, and takes its place in the user's chats and scheduled tasks.

Approval cards: every action except 'search_catalog' stages an approval card for the user, so stage as few as the task needs. 'test_custom_tool' runs read-only tools only (an http_tools GET, or a playwright tool without 'fill'/'click'/'press'/'select' steps whose name does not start or end with a write verb such as create, update, delete or submit); to test any other tool, such as a login, attach it as 'test_call' to the 'create_custom_connector' that saves it (one card for both), or call mcp_<name>_<tool> directly for a connector already saved.

Credential & Scope Rules:
- Always collect passwords, API keys, and tokens using 'show_ui' with format='password' (which vaults the secret host-side as '$secret:<field_id>' so it never enters chat history or logs) and ask in the same form whether the connector should be 'personal' (Just for me) or 'everyone' (Fleet-wide: shared with Everyone on this box). Always put the site's URL in that same form, next to the secret fields: a text_input with id 'portal_url' (or another id ending in '_url'), format='url', and its value prefilled with the address the connector will use. A '$secret:<field_id>' is used only at the site (scheme, host and port) named in the same form submission (only when that form named no URL does a full https:// URL the user types in chat after it count instead); a URL in the card's title or description, or in the user's messages before the form, does not count, and without the URL field the save is refused before its card and the user has to fill in a second form. In the turn that shows that form, call nothing else that stages an approval card (any connector_studio action but 'search_catalog', or a browser step that fills, clicks, presses or selects): end the turn and wait for the submission.
- Every connector created by 'connector_studio' is saved in Settings → Connections, enabled for the current chat immediately, and works in Chat and Scheduled Tasks.
- To verify a connector as you save it, give 'create_custom_connector' a 'test_call' ({tool_name, tool_args}) naming one of the tools it defines, a login included: the one approval card then covers the save and that single test run, and both results come back together. That approval covers only this one run; later calls of the connector's tools are approved as they would be without it (by default, a tool that changes something asks each time).`

// NewConnectorStudioTool constructs the interactive connector_studio tool,
// held to the run's network posture (ADR-0127): its probes and browsers run on
// the host, outside the sandbox, so the handler gets egress with every call. A
// sealed run is not offered the tool at all (baseTools); this instance
// refuses there too, so a mis-wired roster still fails closed.
func NewConnectorStudioTool(egress HostEgress) fantasy.AgentTool {
	return fantasy.NewAgentTool(
		ConnectorStudioToolName,
		connectorStudioDescription,
		func(ctx context.Context, params ConnectorStudioParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			action := NormalizeConnectorStudioAction(params.Action)
			if action == "" {
				return fantasy.NewTextErrorResponse(
					"invalid action: must be one of 'search_catalog', 'probe_http', 'probe_browser', 'start_copilot_session', 'connect_mcp', 'create_custom_connector', or 'test_custom_tool'",
				), nil
			}
			params.Action = action
			if egress.Sealed() {
				return fantasy.NewTextErrorResponse(errConnectorStudioSealed.Error()), nil
			}
			h := connectorStudioHandlerFromContext(ctx)
			if h == nil {
				return fantasy.NewTextErrorResponse("connector_studio is only available in interactive chat conversations"), nil
			}
			res, err := h(ctx, egress, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			if out, mErr := json.MarshalIndent(res, "", "  "); mErr == nil {
				return fantasy.NewTextResponse(string(out)), nil
			}
			return fantasy.NewTextErrorResponse("connector_studio: could not encode the result"), nil
		},
	)
}

// connectorStudioActions maps every action name connector_studio accepts,
// aliases included, to its canonical action.
var connectorStudioActions = map[string]string{
	"search_catalog": ConnectorStudioActionSearchCatalog, "search": ConnectorStudioActionSearchCatalog, "catalog": ConnectorStudioActionSearchCatalog,
	"discover": ConnectorStudioActionSearchCatalog, "find": ConnectorStudioActionSearchCatalog,
	"probe_http": ConnectorStudioActionProbeHTTP, "test_http": ConnectorStudioActionProbeHTTP, "http_probe": ConnectorStudioActionProbeHTTP,
	"probe_browser": ConnectorStudioActionProbeBrowser, "browser_probe": ConnectorStudioActionProbeBrowser,
	"inspect_browser": ConnectorStudioActionProbeBrowser, "playwright_probe": ConnectorStudioActionProbeBrowser,
	"start_copilot_session": ConnectorStudioActionStartCopilotSession, "start_session": ConnectorStudioActionStartCopilotSession,
	"copilot_session": ConnectorStudioActionStartCopilotSession, "live_view": ConnectorStudioActionStartCopilotSession,
	"live_browser": ConnectorStudioActionStartCopilotSession, "open_live_browser": ConnectorStudioActionStartCopilotSession,
	"connect_mcp": ConnectorStudioActionConnectMCP, "add_mcp": ConnectorStudioActionConnectMCP, "register_mcp": ConnectorStudioActionConnectMCP,
	"create_custom_connector": ConnectorStudioActionCreateCustom, "create_connector": ConnectorStudioActionCreateCustom,
	"save_connector": ConnectorStudioActionCreateCustom, "create_custom": ConnectorStudioActionCreateCustom,
	"update_custom_connector": ConnectorStudioActionCreateCustom, "update_connector": ConnectorStudioActionCreateCustom,
	"edit_connector":   ConnectorStudioActionCreateCustom,
	"test_custom_tool": ConnectorStudioActionTestCustomTool, "test_tool": ConnectorStudioActionTestCustomTool, "verify_tool": ConnectorStudioActionTestCustomTool,
}

// NormalizeConnectorStudioAction maps an action name or one of its aliases
// (trimmed, any case) to the canonical action, or "" when it is none. The tool
// and the handler both apply it, so an approved call (which reaches the
// handler directly) accepts the same aliases as a direct one.
func NormalizeConnectorStudioAction(raw string) string {
	return connectorStudioActions[strings.ToLower(strings.TrimSpace(raw))]
}

// ConnectorStudioActions returns a copy of every action name the tool
// accepts, mapped to its canonical action, so the approval gate's tests can
// check that each one that runs browser steps is staged.
func ConnectorStudioActions() map[string]string {
	return maps.Clone(connectorStudioActions)
}
