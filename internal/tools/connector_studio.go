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
	Action string `json:"action" description:"'search_catalog' (the MCP catalog and the user's existing connections), 'probe_http' (call a REST or GraphQL endpoint), 'probe_browser' (see a page after login steps), 'start_copilot_session' (a live browser the user can log in to), 'connect_mcp' (register a remote MCP server), 'create_custom_connector' (create or update one), or 'test_custom_tool' (run a saved read-only tool)."`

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
	TestCall *ConnectorStudioTestCall `json:"test_call,omitempty" description:"'create_custom_connector' (and its update aliases) only: one test run of a tool this same call defines. One approval card covers the save and this one run, with exactly these arguments; it runs only if the save succeeded, and both results come back together. Later calls are approved as usual."`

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

const connectorStudioDescription = "Find, build, test and save connectors for the user. Read `skills/connector-builder/SKILL.md` first when Skills lists it: it is the full workflow.\n\n" +
	"Use the first tier that works:\n" +
	"1. Official MCP server: 'search_catalog' (always first), then 'connect_mcp' or the sign-in button in Settings → Connections.\n" +
	"2. HTTP API: 'probe_http', then 'create_custom_connector' with transport='http_tools'.\n" +
	"3. Browser: learn the page with a read-only playwright_browser run (inspect_dom, capture_network; no card by default), then 'create_custom_connector' with transport='playwright'. For a CAPTCHA, 2FA or SSO login, 'start_copilot_session', give the user its live_view_url, end your turn, then save with that session_id.\n\n" +
	"EXISTING CONNECTIONS: when search_catalog's existing_connections has one for the same site, do not build another one silently. Name it and its scope ('personal', 'people' and 'everyone' are the user's own, 'shared' is someone else's; one with 'hidden_by' is not the one in use, so offer the one that names) and ask whether to:\n" +
	"- use it as is, when its status is 'connected' ('needs_reauth' or 'login_required' needs a sign-in in Settings → Connections first);\n" +
	"- update the user's own custom one: a save with the same 'name' and 'account' replaces it in place, whole tool list included. Stored credentials are kept unless the save brings new ones; a change of transport, scheme, host or port drops them. share_scope='everyone' keeps or makes it shared; any other value, or none, makes it personal;\n" +
	"- create a separate one under a new 'name'.\n" +
	"A 'shared' one can only be changed by its owner: saving under its name makes the user's own copy, with none of the owner's credentials, which takes its place in their chats and tasks.\n\n" +
	"SECRETS: collect them only with show_ui fields of format='password', and pass on the '$secret:<field_id>' you get back. The same form must have the site's URL (a text_input with id 'portal_url', format='url', prefilled): a secret works only at a site named in that submission, and a URL in the card's text does not count. Ask there too whether it is personal or for everyone. Stage no other card in that turn; end it and wait.\n\n" +
	"APPROVALS: every action but 'search_catalog' stages a card, so use few. 'test_custom_tool' runs read-only tools only; test anything else, a login included, with 'test_call' on the save (one card for both)."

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
