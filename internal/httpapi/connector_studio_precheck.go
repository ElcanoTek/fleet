package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/playwrightrunner"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// A connector_studio call the handler is certain to refuse is refused before
// an approval card exists: the model learns the reason at once, and nobody is
// asked to approve a call that then fails. Found in the #1928 QA round: the
// user approved a test_custom_tool card for a Playwright login tool, and the
// handler then refused it because the tool types and clicks (test_custom_tool
// runs only read-only tools); the model had to call the tool directly, which
// asked for a second approval.
//
// "Certain" means decided by the call's arguments, the server's configuration,
// and the user's saved connectors as they are when the call is made, unless a
// card that survives this staging would change that connector. One case is
// less than certain, and the refusal says so: the user's own change card from
// an earlier turn. Staging the test would supersede it, so the test would run
// against today's tool and fail after approval, which is the case this file
// exists to avoid; the refusal leaves that card pending and tells the model
// it is not reflected, so the user can approve it and the model can test
// again. Every refusal here is one the handler gives itself, with the same
// check, so the handler stays the authority and re-checks on execution:
// this only moves the answer earlier, and a call that passes here is staged
// exactly as before. A saved connector can still change elsewhere while a
// card would wait (another chat, a shared connector's owner, Settings); the
// refusal then reflects the tool as it was when the model called, which is
// what an immediate run would have seen, and the model can call again.
//
// A vaulted credential is checked here with the handler's own rule
// (secretUseRefusal runs vaultedSecretForHost without resolving): a
// "$secret:" reference to a field the vault does not hold (never submitted,
// or expired), and a field the user has not confirmed for the host the call
// sends it to. Found in the same QA round: the credentials form had no URL
// field, the user approved the save card, and the save failed because the
// password was not confirmed for the site; a second form and a second card
// followed. Between staging and approval only the user can turn either
// answer into a yes, and only with a new message: a form submission that
// vaults the field with a URL field naming the host, or, for a field no form
// bound to a site, a chat message after their last submission that names
// it. Nothing would tell them to send it while a card waits, so the card
// would fail; the refusal instead tells the model to ask for exactly that
// message and call again. Expiry and a later submission binding the field to
// another site only turn a yes into a no, which the handler still refuses on
// execution.
//
// Left to the handler, because they can change between staging and approval:
// the share_scope="everyone" confirmation (used up on execution), a live
// browser session (it expires; while it lives its origin is fixed, so a
// credential is checked against it), whether the connector mounts and whether
// a remote MCP server marks the tool destructive (the server's own answer),
// and a connector or tool that does not exist yet (a create card still
// waiting may add it).

var (
	errRemoteMCPNotConfigured = errors.New("remote MCP connections are not configured on this server")
	errCustomConnectorsOff    = errors.New("custom connectors require remote MCP storage to be configured on this server")
	errNoCustomTools          = errors.New("custom_tools is required and must define at least one tool")
	errTestCustomToolArgs     = errors.New("both 'name' (connector name) and 'tool_name' are required")
)

// customToolTestRefusal is test_custom_tool's answer for a tool it will not
// run because the tool changes something. It names the call to make instead:
// the tool itself, which goes through its own approval check.
func customToolTestRefusal(tool, why, fullToolName string) error {
	return fmt.Errorf("test_custom_tool only runs read-only tools, and %q %s, so it will not run here. Do not call test_custom_tool for it again: call %s directly; that call goes through its own approval check", tool, why, fullToolName)
}

// customToolTestRefusalBeforeChange is the same answer while the user's own
// change card for the connector, from an earlier turn, still waits: the
// answer reads the tool as saved now, so it names both ways forward.
func customToolTestRefusalBeforeChange(tool, why, fullToolName, connector string) error {
	return fmt.Errorf("test_custom_tool only runs read-only tools, and as connector %q is saved now, %q %s, so it will not run here. An earlier change to connector %q is still waiting for the user's approval, and this answer does not include it: if that change makes the tool read-only, ask the user to approve that change first, then call test_custom_tool again; otherwise call %s directly; that call goes through its own approval check", connector, tool, why, connector, fullToolName)
}

// customConnectorTransport is create_custom_connector's transport: the one
// given, else playwright when a tool has steps, else http_tools.
func customConnectorTransport(params tools.ConnectorStudioParams) (string, error) {
	transport := strings.ToLower(strings.TrimSpace(params.Transport))
	if transport == "" {
		transport = store.RemoteMCPTransportHTTPTools
		for _, t := range params.CustomTools {
			if len(t.Steps) > 0 {
				transport = store.RemoteMCPTransportPlaywright
				break
			}
		}
	}
	if transport != store.RemoteMCPTransportHTTPTools && transport != store.RemoteMCPTransportPlaywright {
		return "", fmt.Errorf("transport must be %q or %q", store.RemoteMCPTransportHTTPTools, store.RemoteMCPTransportPlaywright)
	}
	return transport, nil
}

func (s *Server) remoteMCPEnabled() bool {
	return s.remoteMCP != nil && s.remoteMCP.Enabled()
}

// connectorStudioCertainRefusal returns the refusal connector_studio's handler
// is certain to give this call (see the file comment), or nil. user and convID
// are the staging turn's: an approved card runs as the user who staged it.
// keptCards names the user's own waiting connector_studio cards that staging
// this call keeps pending (this turn's batch); their other ones are superseded.
func (s *Server) connectorStudioCertainRefusal(ctx context.Context, user, convID string, params tools.ConnectorStudioParams, keptCards map[string]bool) error {
	if tools.ArgsCarryRedactionMarker(params) {
		return tools.ErrRedactionMarkerArgument
	}
	if err := s.connectorStudioEgressRefusal(ctx, user, convID, params); err != nil {
		return err
	}
	switch tools.NormalizeConnectorStudioAction(params.Action) {
	case tools.ConnectorStudioActionProbeHTTP:
		_, targetURL, err := probeHTTPTarget(params, s.allowInsecureHTTP())
		if err != nil {
			return err
		}
		return s.secretUseRefusal(ctx, user, convID, "", params.SecretRef, targetURL, nil)
	case tools.ConnectorStudioActionProbeBrowser:
		return s.probeBrowserStageRefusal(ctx, user, convID, params)
	case tools.ConnectorStudioActionStartCopilotSession:
		cleanURL, err := playwrightrunner.ValidateTargetURL(params.URL, s.allowInsecureHTTP())
		if err != nil {
			return err
		}
		return s.playwrightCredentialRefusal(ctx, user, convID, cleanURL, params)
	case tools.ConnectorStudioActionConnectMCP:
		if !s.remoteMCPEnabled() {
			return errRemoteMCPNotConfigured
		}
		return s.secretUseRefusal(ctx, user, convID, params.Name, params.SecretRef, params.URL, nil)
	case tools.ConnectorStudioActionCreateCustom:
		if !s.remoteMCPEnabled() {
			return errCustomConnectorsOff
		}
		if len(params.CustomTools) == 0 {
			return errNoCustomTools
		}
		if _, err := customConnectorTransport(params); err != nil {
			return err
		}
		// The save resolves its credentials against its url and every goto
		// step of its tools (resolvePlaywrightCredentials); a test_call runs
		// on what the save stored, so this covers it too.
		return s.playwrightCredentialRefusal(ctx, user, convID, params.URL, params)
	case tools.ConnectorStudioActionTestCustomTool:
		return s.customToolTestStageRefusal(ctx, user, convID, params, keptCards)
	}
	return nil
}

// connectorStudioEgressRefusal is the network-posture refusal the approved
// call would get (tools.ConnectorStudioEgressRefusal, under the posture
// runStagedConnectorStudio computes), so a probe of an unlisted host, or any
// call in a Lockdown conversation, is refused inline rather than staged as a
// card that fails on Approve. When the posture cannot be read here (no pool,
// no conversation) it refuses nothing: the executor fails closed on its own.
func (s *Server) connectorStudioEgressRefusal(ctx context.Context, user, convID string, params tools.ConnectorStudioParams) error {
	if _, ok := s.browserHostEgress(false); !ok {
		return nil
	}
	lockdown, ok := s.stagingConversationLockdown(ctx, user, convID)
	if !ok {
		return nil
	}
	egress, _ := s.browserHostEgress(lockdown)
	return tools.ConnectorStudioEgressRefusal(egress, params, func(sessionID string) (bool, bool) {
		return playwrightrunner.DefaultSessionManager().PeekHostRestricted(sessionID, user)
	})
}

// customToolTestStageRefusal refuses a test_custom_tool call for a saved
// custom tool that changes something: test_custom_tool refuses it on
// execution (checkCustomToolTestReadOnly), whatever the person decides.
// It reads the user's saved connectors, with the same classification the
// mounted tool gets (mcp.HTTPToolMethodCritical, mcp.IsPlaywrightToolSpecCritical,
// the bundle's critical tools). It refuses only when every seat the call could
// mount has the tool and finds it critical; anything it cannot see (a remote
// MCP server's own tools, a connector or tool not saved yet) is staged.
func (s *Server) customToolTestStageRefusal(ctx context.Context, user, convID string, params tools.ConnectorStudioParams, keptCards map[string]bool) error {
	if !s.remoteMCPEnabled() {
		return errRemoteMCPNotConfigured
	}
	wantName := strings.TrimSpace(params.Name)
	wantTool := strings.TrimSpace(params.ToolName)
	if wantName == "" || wantTool == "" {
		return errTestCustomToolArgs
	}
	wantAcct := strings.TrimSpace(params.Account)
	awaits, earlierOwnChange := s.connectorChangeAwaitsApproval(ctx, user, convID, wantName, keptCards)
	if awaits {
		return nil
	}
	conns, err := s.remoteMCP.ConnectedServersForUser(ctx, user)
	if err != nil {
		return nil //nolint:nilerr // the handler reports a store failure; a card is the safe answer here
	}
	var critical []agent.RemoteMCPConn
	for _, c := range conns {
		if !strings.EqualFold(c.Name, wantName) || (wantAcct != "" && !strings.EqualFold(c.Account, wantAcct)) {
			continue
		}
		if why, _, _ := customToolCriticalReason(c, wantName, wantTool); why == "" {
			return nil
		}
		critical = append(critical, c)
	}
	if len(critical) == 0 {
		return nil
	}
	// Name the seat the run mounts for an unpinned call, so the model is told
	// to call a tool that exists (agent.defaultRemoteSeat's order).
	seat := critical[0]
	if wantAcct == "" {
		seat = unpinnedSeat(critical)
	}
	why, tool, full := customToolCriticalReason(seat, wantName, wantTool)
	if earlierOwnChange {
		return customToolTestRefusalBeforeChange(tool, why, full, wantName)
	}
	return customToolTestRefusal(tool, why, full)
}

// probeBrowserStageRefusal is probe_browser's certain refusal: an unusable
// url, or a credential the handler would refuse for where the call goes (the
// url, or a live session's own origin; connectorStudioProbeBrowser). A live
// session that is gone or not the user's is left to the handler, which
// refuses it in its own words.
func (s *Server) probeBrowserStageRefusal(ctx context.Context, user, convID string, params tools.ConnectorStudioParams) error {
	sessionID := strings.TrimSpace(params.SessionID)
	credTargetURL := ""
	// Without a url, a call in a live session goes where the session is.
	if strings.TrimSpace(params.URL) != "" || sessionID == "" {
		cleanURL, err := playwrightrunner.ValidateTargetURL(params.URL, s.allowInsecureHTTP())
		if err != nil {
			return err
		}
		credTargetURL = cleanURL
	}
	if sessionID != "" {
		// PeekSession, not GetSession: looking does not count as activity.
		startURL, _, ok := playwrightrunner.DefaultSessionManager().PeekSession(sessionID, user)
		if !ok {
			return nil
		}
		credTargetURL = startURL
	}
	return s.playwrightCredentialRefusal(ctx, user, convID, credTargetURL, params)
}

// unpinnedSeat is the seat a run mounts for a name nothing pins: the default
// one, else the unlabeled one, else the first.
func unpinnedSeat(seats []agent.RemoteMCPConn) agent.RemoteMCPConn {
	for _, c := range seats {
		if c.Default {
			return c
		}
	}
	for _, c := range seats {
		if c.Account == "" {
			return c
		}
	}
	return seats[0]
}

// customToolCriticalReason says why test_custom_tool would refuse wantTool on
// this saved seat, with the tool's name and registered name, or why == "" when
// it would run it or this seat does not have the tool. The name is resolved
// as connectorStudioTestCustomTool and resolveMountedCustomTool resolve it.
func customToolCriticalReason(c agent.RemoteMCPConn, wantName, wantTool string) (why, tool, fullToolName string) {
	regName := agentcore.RegisteredMCPName(c.Name, c.Account)
	tool = strings.TrimPrefix(wantTool, "mcp_"+wantName+"_")
	tool = strings.TrimPrefix(tool, "mcp_"+regName+"_")
	tool = strings.TrimPrefix(tool, "mcp_"+wantName+"_")
	fullToolName = fmt.Sprintf("mcp_%s_%s", regName, tool)
	if agentcore.IsCriticalTool(fullToolName) {
		return "is a mutating/critical tool", tool, fullToolName
	}
	for _, ct := range c.CustomTools {
		if strings.TrimSpace(ct.Name) != tool {
			continue
		}
		switch c.Transport {
		case store.RemoteMCPTransportHTTPTools:
			if mcp.HTTPToolMethodCritical(ct.Method) {
				return "uses HTTP " + strings.ToUpper(strings.TrimSpace(ct.Method)) + " (a mutating/critical tool)", tool, fullToolName
			}
		case store.RemoteMCPTransportPlaywright:
			steps := make([]playwrightrunner.Step, 0, len(ct.Steps))
			for _, st := range ct.Steps {
				steps = append(steps, playwrightrunner.Step{Action: st.Action})
			}
			if mcp.IsPlaywrightToolSpecCritical(mcp.PlaywrightToolSpec{Name: ct.Name, Steps: steps}) {
				return "is a mutating/critical tool (it types, clicks, presses or selects on the page, or its name says it writes)", tool, fullToolName
			}
		}
		return "", tool, fullToolName
	}
	return "", tool, fullToolName
}

// connectorChangeAwaitsApproval reports whether a connector_studio card that
// stays pending after this call is staged would create or change the
// connector name (awaits): approved first, it can make a refusal read from
// today's saved tools wrong. Staging supersedes the user's own earlier cards
// except keptCards (this turn's batch), so only those count, plus every other
// participant's cards (a shared connector's owner may be updating it). A
// store that cannot answer counts as yes, so the call is staged.
//
// earlierOwnChange reports a change card of the user's own that staging would
// supersede. It does not keep the call on a card (the test could then only
// fail), but a refusal leaves that card pending, so the refusal says the
// answer does not include it.
func (s *Server) connectorChangeAwaitsApproval(ctx context.Context, user, convID, name string, keptCards map[string]bool) (awaits, earlierOwnChange bool) {
	if s.store == nil || strings.TrimSpace(convID) == "" {
		return false, false // no store, no cards (tests)
	}
	pending, err := s.store.ListPendingApprovals(ctx, "", convID)
	if err != nil {
		return true, false
	}
	for _, ap := range pending {
		if ap.ToolName != tools.ConnectorStudioToolName {
			continue
		}
		superseded := pgtext.SameEmail(ap.UserEmail, user) && !keptCards[ap.ID]
		var p tools.ConnectorStudioParams
		if json.Unmarshal([]byte(ap.ArgsJSON), &p) != nil {
			if superseded {
				continue
			}
			return true, false
		}
		switch tools.NormalizeConnectorStudioAction(p.Action) {
		case tools.ConnectorStudioActionCreateCustom, tools.ConnectorStudioActionConnectMCP:
			if !strings.EqualFold(strings.TrimSpace(p.Name), name) {
				continue
			}
			if !superseded {
				return true, false
			}
			earlierOwnChange = true
		}
	}
	return false, earlierOwnChange
}

// prevalidateConnectorStudio refuses, before a card exists, a connector_studio
// call its handler is certain to refuse (Server.connectorStudioCertainRefusal).
// Args that do not parse are left to the card and the executor.
func (a *approvalStager) prevalidateConnectorStudio(toolName, rawInput string) error {
	if toolName != tools.ConnectorStudioToolName || a.connectorStudioRefusal == nil {
		return nil
	}
	var params tools.ConnectorStudioParams
	if err := json.Unmarshal([]byte(rawInput), &params); err != nil {
		return nil //nolint:nilerr // intentional: unparseable JSON is handled by the card and executor
	}
	err := a.connectorStudioRefusal(a.ctx, params, a.turnStagedIDs(toolName))
	if err == nil {
		return nil
	}
	return &agentcore.StageRefusedError{Reason: strings.TrimRight(strings.TrimSpace(err.Error()), ".") + ". Nothing was staged for approval and nothing ran."}
}

// turnStagedIDs names the cards this turn staged for toolName, which staging
// it again keeps pending (turnStagedFor).
func (a *approvalStager) turnStagedIDs(toolName string) map[string]bool {
	a.turnStagedMu.Lock()
	defer a.turnStagedMu.Unlock()
	ids := make(map[string]bool, len(a.turnStaged[toolName]))
	for _, c := range a.turnStaged[toolName] {
		ids[c.id] = true
	}
	return ids
}

// playwrightBrowserCertainRefusal returns the refusal playwright_browser's
// executor is certain to give a call about its credentials, or nil: a
// username_ref or password_ref the vault would not resolve for the URL the
// executor resolves it for (tools.PlaywrightCredentialTarget), by the rule
// and with the words connector_studio's refusal uses (secretUseRefusal; see
// the file comment for why the answer is certain). A call whose target
// depends on a live session is checked only for steps in a session that is
// still there: the executor runs nothing else without a url.
func (s *Server) playwrightBrowserCertainRefusal(ctx context.Context, user, convID string, params tools.PlaywrightBrowserParams) error {
	// The executor refuses a redaction marker first; so does this, so the
	// model hears the refusals in the order a run would give them.
	if tools.ArgsCarryRedactionMarker(params) {
		return tools.ErrRedactionMarkerArgument
	}
	if err := s.playwrightBrowserEgressRefusal(ctx, user, convID, params); err != nil {
		return err
	}
	sessionFound := false
	targetURL, usesSession := tools.PlaywrightCredentialTarget(params, func(sessionID string) (string, bool) {
		// PeekSession, not GetSession: looking does not count as activity.
		startURL, _, ok := playwrightrunner.DefaultSessionManager().PeekSession(sessionID, user)
		sessionFound = ok
		return startURL, ok
	})
	if usesSession && (!sessionFound || tools.NormalizePlaywrightBrowserAction(params.Action) != "steps") {
		return nil
	}
	var chat chatOriginsOnce
	for _, ref := range []string{params.UsernameRef, params.PasswordRef} {
		if ref = strings.TrimSpace(ref); ref == "" {
			continue
		}
		if err := s.secretUseRefusal(ctx, user, convID, "", ref, targetURL, &chat); err != nil {
			return err
		}
	}
	return nil
}

// playwrightBrowserEgressRefusal is the network-posture refusal the approved
// call would get (tools.PlaywrightBrowserEgressRefusal, under the posture
// runStagedPlaywrightBrowser computes), so a call to an unlisted host, or one
// driving a session started without the allowlist, is refused inline rather
// than staged as a card that fails on Approve (and supersedes a pending one).
// When the posture cannot be read here (no pool, no conversation) it refuses
// nothing: the executor fails closed on its own.
func (s *Server) playwrightBrowserEgressRefusal(ctx context.Context, user, convID string, params tools.PlaywrightBrowserParams) error {
	lockdown, ok := s.stagingConversationLockdown(ctx, user, convID)
	if !ok {
		return nil
	}
	egress, ok := s.browserHostEgress(lockdown)
	if !ok {
		return nil
	}
	return tools.PlaywrightBrowserEgressRefusal(egress, params, func(sessionID string) (bool, bool) {
		return playwrightrunner.DefaultSessionManager().PeekHostRestricted(sessionID, user)
	})
}

// stagingConversationLockdown is the staging conversation's Lockdown state as
// the approval stager's prechecks read it: FLEET_LOCKDOWN_ONLY, else the
// conversation's own flag. ok is false when the conversation cannot be read;
// the executor resolves it again and fails closed (stagedBashLockdown).
func (s *Server) stagingConversationLockdown(ctx context.Context, user, convID string) (lockdown, ok bool) {
	if s.cfg != nil && s.cfg.LockdownOnly {
		return true, true
	}
	if s.store == nil {
		return false, false
	}
	conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, convID)
	if err != nil || conv == nil {
		return false, false
	}
	return conv.Lockdown, true
}

// prevalidatePlaywrightBrowser refuses, before a card exists, a
// playwright_browser call its executor is certain to refuse
// (Server.playwrightBrowserCertainRefusal). Args that do not parse are left
// to the card and the executor.
func (a *approvalStager) prevalidatePlaywrightBrowser(toolName, rawInput string) error {
	if toolName != tools.PlaywrightBrowserToolName || a.playwrightBrowserRefusal == nil {
		return nil
	}
	var params tools.PlaywrightBrowserParams
	if err := json.Unmarshal([]byte(rawInput), &params); err != nil {
		return nil //nolint:nilerr // intentional: unparseable JSON is handled by the card and executor
	}
	err := a.playwrightBrowserRefusal(a.ctx, params)
	if err == nil {
		return nil
	}
	return &agentcore.StageRefusedError{Reason: strings.TrimRight(strings.TrimSpace(err.Error()), ".") + ". Nothing was staged for approval and nothing ran."}
}
