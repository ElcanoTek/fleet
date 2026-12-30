package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Save and test (ADR-0124, docs/CONNECTOR-BUILDER.md): a create_custom_connector
// call may carry one test_call, a single run of one of the tools it defines.
// The card says that approving saves the connector AND runs that tool once
// with the arguments it shows; the approval then runs the save and, only when
// the save succeeded, exactly that call, through the path an approved direct
// call of the tool takes (runStagedTool: the connection's own seat, its sealed
// credentials, the same runner). Nothing else is pre-approved: the next call
// of any of the connector's tools stages its own card.

// prevalidateConnectorStudioTestCall refuses, before a card exists, a
// connector_studio call whose test_call could not run as the card would
// describe it (tools.CheckConnectorStudioTestCall), or names a tool that a
// direct call in this turn could not reach (testCallGateRefusal, with the
// turn's persona).
func (a *approvalStager) prevalidateConnectorStudioTestCall(toolName, rawInput string) error {
	if toolName != tools.ConnectorStudioToolName {
		return nil
	}
	err := tools.CheckConnectorStudioTestCall(rawInput)
	if err == nil {
		if p, derr := decodeConnectorStudioParams(rawInput); derr == nil && p.TestCall != nil {
			a.mcpMu.RLock()
			persona := a.personaPolicy
			a.mcpMu.RUnlock()
			err = testCallGateRefusal(testCallToolName(p), persona)
			if err == nil {
				err = prevalidateTestCallArguments(p)
			}
		}
	}
	if err != nil {
		return &agentcore.StageRefusedError{Label: "ARGUMENTS_REFUSED", Reason: fmt.Sprintf("%v. Nothing was staged for approval and nothing ran: fix test_call (or leave it out) and call %s again", err, toolName)}
	}
	return nil
}

// prevalidateTestCallArguments is the check a direct call of the tool gets
// at staging (prevalidateStagedMCPArguments: a string argument outside the
// closed set its schema declares), against the input_schema this same call
// gives the tool, so a value the tool will refuse is refused before the save.
func prevalidateTestCallArguments(p tools.ConnectorStudioParams) error {
	full := testCallToolName(p)
	if full == "" {
		return nil
	}
	tool := strings.TrimSpace(p.TestCall.ToolName)
	for _, spec := range p.CustomTools {
		if strings.TrimSpace(spec.Name) != tool || len(spec.InputSchema) == 0 {
			continue
		}
		server := strings.TrimSuffix(strings.TrimPrefix(full, "mcp_"), "_"+tool)
		args, err := json.Marshal(testCallArgs(*p.TestCall))
		if err != nil {
			return nil //nolint:nilerr // the size check reports encoding problems
		}
		catalog := []mcp.ServerTool{{ServerName: server, Tool: mcp.Tool{Name: tool, InputSchema: spec.InputSchema}}}
		if err := prevalidateStagedMCPArguments(catalog, full, string(args)); err != nil {
			var refused *agentcore.StageRefusedError
			if errors.As(err, &refused) {
				return errors.New("test_call.tool_args: " + strings.SplitN(refused.Reason, ". Nothing was staged", 2)[0])
			}
			return err
		}
	}
	return nil
}

// testCallToolName is the model-facing name the test call's tool registers
// under once the save has run (the connector's name lower-cased, its account
// canonical, as remotemcp stores them), or "" when the name or account would
// not save (the save refuses the call then).
func testCallToolName(p tools.ConnectorStudioParams) string {
	name := strings.ToLower(strings.TrimSpace(p.Name))
	account, err := store.CanonicalRemoteMCPAccount(p.Account)
	if name == "" || err != nil || p.TestCall == nil {
		return ""
	}
	return agentcore.MCPToolName(agentcore.RegisteredMCPName(name, account), strings.TrimSpace(p.TestCall.ToolName))
}

// testCallGateRefusal refuses a test of a tool that a direct call in a chat
// turn could not reach, or would reach only after a step the approval cannot
// run: one the bundle hides from interactive chat
// (agent_policy.interactive_hidden_tools), one the persona does not offer
// (persona; nil = no narrowing), or one a pre_tool_use hook matches (the loop
// runs the hook before a direct call; the approval cannot). The same three
// gates the approval-card describer keeps to (approval_card.go).
func testCallGateRefusal(full string, persona *agentcore.PersonaToolPermissions) error {
	if full == "" {
		return nil
	}
	switch {
	case tools.IsEmailToolName(full) || agentcore.IsOutboundEmailTool(full) || agentcore.IsCriticalTool(full):
		// A tool the bundle's policy names (critical_tools, the email
		// suffixes) has its own gate and card in a chat turn (the email
		// gate's checks, narrowing, result cards, notify mode, Stop and
		// progress), none of which the save card can carry.
		return fmt.Errorf("test_call names %s, which has a card of its own under this deployment's policy; save without test_call and call the tool directly", full)
	case agentcore.InteractiveHiddenTool(full):
		return fmt.Errorf("test_call names %s, which this deployment hides from chat", full)
	case !agentcore.PersonaPermitsTool(persona, full):
		return fmt.Errorf("test_call names %s, which this chat's persona does not offer", full)
	case agentcore.PreToolUseHookMatches(full):
		return fmt.Errorf("test_call names %s, which a pre_tool_use hook checks before each call; save without test_call and call the tool directly", full)
	}
	return nil
}

// bundleServerShadows reports whether a bundle server already answers to the
// name a connector saved as name/account would register under: a bundle
// server wins over a hosted connection of the same name
// (isRemoteConnectionName, the overlay's shadowing), so the tool a test call
// names would not be the saved connector's.
func (s *Server) bundleServerShadows(name, account string) bool {
	if s.agent == nil || name == "" {
		return false
	}
	reg := agentcore.RegisteredMCPName(name, account)
	for _, st := range s.agent.MCPCatalog() {
		if st.ServerName == name || st.ServerName == reg {
			return true
		}
	}
	for _, info := range s.agent.MCPServerCatalog() {
		if info.Name == name || info.Name == reg {
			return true
		}
	}
	return false
}

// decodeConnectorStudioParams decodes a staged connector_studio call the way
// the tool decodes it, with numbers kept as written: a test call's arguments
// are shown on the card and sent exactly as staged, so an integer past 2^53
// must not come back rounded.
func decodeConnectorStudioParams(rawInput string) (tools.ConnectorStudioParams, error) {
	var p tools.ConnectorStudioParams
	err := decodeJSONNumbers([]byte(rawInput), &p)
	return p, err
}

// summarizeConnectorSaveAndTest builds the card for a create_custom_connector
// call that carries a test_call, or returns nil for any other call (the
// caller then uses the card it always did). The first rows say in words what
// approving does; the call's other arguments follow as on the card without a
// test; the test's own arguments are under Details (raw_args), whole.
func summarizeConnectorSaveAndTest(toolName, rawInput string) map[string]any {
	if toolName != tools.ConnectorStudioToolName {
		return nil
	}
	p, err := decodeConnectorStudioParams(rawInput)
	if err != nil || p.TestCall == nil || p.CheckTestCall() != nil {
		return nil
	}
	// The card a save without a test gets, from the arguments minus test_call
	// (under any key case: the tool reads them case-insensitively).
	var args map[string]any
	if decodeJSONNumbers([]byte(rawInput), &args) != nil {
		return nil
	}
	for k := range args {
		if strings.EqualFold(k, "test_call") {
			delete(args, k)
		}
	}
	rest, err := json.Marshal(args)
	if err != nil {
		return nil
	}
	base := summarizeBrowserFallback(toolName, string(rest))
	baseRows, _ := base["args"].([]map[string]string)

	name := strings.ToLower(strings.TrimSpace(p.Name))
	tool := strings.TrimSpace(p.TestCall.ToolName)
	rows := slices.Concat([]map[string]string{
		{"key": "What", "value": fmt.Sprintf("Save connector %q and test-run %q once", name, tool)},
		{"key": "Test run", "value": fmt.Sprintf("Right after the save, and only if it succeeds, runs %s once with the arguments under Details. This approval covers only that one run: later calls of this connector's tools are approved as they would be without it.", tool)},
	}, baseRows)

	hidden := plainCredentialValues(browserApprovalArgs{PasswordRef: p.PasswordRef, SecretRef: p.SecretRef})
	toolArgs := testCallArgs(*p.TestCall)
	return map[string]any{
		"tool": toolName,
		"args": rows,
		"raw_args": []map[string]string{
			{"key": "test_call.tool_name", "value": tool},
			{"key": "test_call.tool_args", "value": compactJSON(hideCredentialStrings(toolArgs, hidden))},
		},
	}
}

// compactJSON renders v as compact JSON without HTML escaping, whole (the
// test call's arguments are bounded at staging so the card can show them all).
func compactJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return fmt.Sprintf("%v", v)
	}
	return strings.TrimRight(buf.String(), "\n")
}

// runStagedConnectorSaveAndTest runs an approved create_custom_connector call
// that carries a test_call: the save, then (only when it succeeded) the one
// test call. The save runs without the test_call, so the handler is the one
// every save goes through; the test runs as an approved direct call of the
// saved tool would (runConnectorTestCall). A failed test fails the approval,
// so the card and the turn that carries on both read it, and the text says
// the connector was saved.
func (s *Server) runStagedConnectorSaveAndTest(ctx context.Context, approval *store.Approval, params tools.ConnectorStudioParams, egress tools.HostEgress, handler tools.ConnectorStudioHandler) (string, error) {
	// Checked again here: the arguments waited in a row while a person read
	// the card. Nothing is saved for a test that could not run.
	if err := params.CheckTestCall(); err != nil {
		return "", err
	}
	// The handler refuses the redactor's placeholder in the save's arguments;
	// the test's are refused here too, before anything is saved.
	if tools.ArgsCarryRedactionMarker(params) {
		return "", tools.ErrRedactionMarkerArgument
	}
	// The gates a direct call meets that do not depend on the turn (the
	// persona was checked when the card was staged), and a bundle server
	// that would answer the saved connector's name: refused before the save,
	// so nothing is left half done.
	if err := testCallGateRefusal(testCallToolName(params), nil); err != nil {
		return "", err
	}
	if account, aerr := store.CanonicalRemoteMCPAccount(params.Account); aerr == nil {
		if name := strings.ToLower(strings.TrimSpace(params.Name)); s.bundleServerShadows(name, account) {
			return "", fmt.Errorf("the connector name %q is already a built-in connector's, so a test under it would not reach the saved connector; save it under another name", name)
		}
	}
	tc := *params.TestCall
	save := params
	save.TestCall = nil
	res, err := handler(ctx, egress, save)
	if err != nil {
		return "", localActionError(err)
	}
	saved, _ := res.(map[string]any)
	full, text, testErr := s.runConnectorTestCall(ctx, approval, saved, tc)
	if testErr != nil {
		savedText, _ := json.MarshalIndent(saved, "", "  ")
		if mayHaveTakenEffect(testErr) {
			return "", fmt.Errorf("the connector was saved, but its test run ended without a clear result.\nTest run: %s\nError: %w\nSave result:\n%s", full, testErr, savedText)
		}
		return "", fmt.Errorf("the connector was saved, but its test run failed.\nTest run: %s\nError: %w\nSave result:\n%s", full, testErr, savedText)
	}
	out := make(map[string]any)
	for k, v := range saved {
		out[k] = v
	}
	// The arguments are not repeated here: the model wrote them, and the
	// card's Details shows them with any plain credential hidden.
	out["test_run"] = map[string]any{
		"tool":   full,
		"status": "ok",
		"output": text,
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode connector_studio result: %w", err)
	}
	return string(b), nil
}

// testCallArgs is the arguments object a test call runs with: {} for none.
func testCallArgs(tc tools.ConnectorStudioTestCall) map[string]any {
	if tc.ToolArgs == nil {
		return map[string]any{}
	}
	return tc.ToolArgs
}

// runConnectorTestCall runs the approved test call on the connector the save
// just wrote: the connection and account the save returned, and the tool the
// test names on it, nothing else. It returns the full tool name it ran and
// the tool's text. The call goes through runStagedTool on an approval row
// that differs from the approved one only in naming that call (the same id,
// conversation and approving user; no card, narrowing or email choice of
// its own), so it opens the seat, brokers the credentials and runs exactly as
// an approved direct call of the tool would.
func (s *Server) runConnectorTestCall(ctx context.Context, approval *store.Approval, saved map[string]any, tc tools.ConnectorStudioTestCall) (string, string, error) {
	name, _ := saved["name"].(string)
	account, _ := saved["account"].(string)
	tool := strings.TrimSpace(tc.ToolName)
	full := agentcore.MCPToolName(agentcore.RegisteredMCPName(name, account), tool)
	registered, _ := saved["registered_tools"].([]string)
	if name == "" || !slices.Contains(registered, full) {
		return full, "", fmt.Errorf("the saved connector has no tool %q to test", tool)
	}
	// A bundle server of the same name wins over a hosted connection
	// (isRemoteConnectionName), so its tools, not the saved connector's, would
	// answer to this name: the card named the saved connector, so nothing runs.
	if !s.isRemoteConnectionName(ctx, approval.UserEmail, name) {
		if s.bundleServerShadows(name, account) {
			return full, "", fmt.Errorf("the saved connector %q has the name of a built-in connector, so its tools cannot run under it; save it under another name", name)
		}
		return full, "", fmt.Errorf("the saved connector %q could not be found among this account's connections, so its test did not run", name)
	}
	argsJSON, err := json.Marshal(testCallArgs(tc))
	if err != nil {
		return full, "", fmt.Errorf("encode test_call.tool_args: %w", err)
	}
	logging.From(ctx).Info("audit: approved connector save runs its test call",
		"approval_id", safe.LogSafe(approval.ID), "tool", safe.LogSafe(full),
		"conv_id", safe.LogSafe(approval.ConversationID))
	test := &store.Approval{
		ID:             approval.ID,
		ConversationID: approval.ConversationID,
		UserEmail:      approval.UserEmail,
		ToolName:       full,
		ToolCallID:     approval.ToolCallID,
		ArgsJSON:       string(argsJSON),
		Status:         approval.Status,
		ExpiresAt:      approval.ExpiresAt,
		MCPServer:      name,
		MCPAccount:     account,
	}
	// The person approved the connector_studio card; no describer card was
	// approved for the test call, so none is reported to its server.
	ctx = context.WithValue(ctx, approvedCardAttestedKey{}, false)
	text, err := s.runStagedTool(ctx, test)
	return full, text, err
}

// connectorStudioCreateCustomCall is the create_custom_connector action as the
// turn's own tool runs it, which happens only when the gate let the call
// through without a card (a pre-approval). The save runs as always; a
// test_call is checked first (a call that names a tool it does not define is
// refused before anything is saved) but is not run: the test runs only under
// the card that showed it, so the model is told to call the tool itself,
// which asks for its own approval.
func (s *Server) connectorStudioCreateCustomCall(ctx context.Context, user string, conv *store.Conversation, params tools.ConnectorStudioParams) (any, error) {
	if params.TestCall == nil {
		return s.connectorStudioCreateCustom(ctx, user, conv, params)
	}
	if err := params.CheckTestCall(); err != nil {
		return nil, err
	}
	tc := *params.TestCall
	params.TestCall = nil
	res, err := s.connectorStudioCreateCustom(ctx, user, conv, params)
	if err != nil {
		return nil, err
	}
	saved, ok := res.(map[string]any)
	if !ok {
		return res, nil
	}
	name, _ := saved["name"].(string)
	account, _ := saved["account"].(string)
	full := agentcore.MCPToolName(agentcore.RegisteredMCPName(name, account), strings.TrimSpace(tc.ToolName))
	saved["test_run"] = map[string]any{
		"tool":   full,
		"status": "not_run",
		"note":   fmt.Sprintf("This save did not go through an approval card, and the test runs only under the card that shows it. Call %s yourself to test it: it asks for its own approval.", full),
	}
	return saved, nil
}
