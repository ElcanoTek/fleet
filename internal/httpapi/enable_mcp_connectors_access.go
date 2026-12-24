package httpapi

import (
	"slices"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
)

// What an enable_mcp_connectors card says a connector can do. Derived here,
// from the connector's tools and the installed agent policy, never from what
// the model wrote: the person approves on it.
const (
	// connectorAccessReadOnly: every tool the chat would get is one the
	// bundle declares read-only.
	connectorAccessReadOnly = "read_only"
	// connectorAccessWrite: at least one tool makes changes, and none is
	// declared read-only.
	connectorAccessWrite = "write"
	// connectorAccessMixed: tools that make changes beside read-only ones.
	connectorAccessMixed = "mixed"
	// connectorAccessUndeclared: no tool is known to make changes, but not
	// every one is declared read-only. The card says so rather than "read-only".
	connectorAccessUndeclared = "undeclared"
)

// connectorScopeConversation is the scope of every enable_mcp_connectors
// approval: the connectors are turned on for the one conversation.
const connectorScopeConversation = "conversation"

// connectorAccess classifies the tools of info this chat would get (those
// interactive_hidden_tools and the persona leave it, under any account the
// chat runs the connector as).
//
// A tool makes changes when it is critical, or when its server's own hints
// say so (OptionalServerInfo.MutatingTools). It is read-only only when the
// bundle declares it so (agent_policy.parallel_safe_tools): a server's
// readOnlyHint is advice a server may misstate, so it never earns a connector
// the "read-only" label. Every other tool is undeclared.
func connectorAccess(info agent.OptionalServerInfo, hidden []string, policy *agentcore.PersonaToolPermissions) string {
	var reads, writes, undeclared bool
	for _, seat := range info.ToolSeats() {
		regServer := agentcore.RegisteredMCPName(info.Name, seat)
		for _, t := range info.Tools {
			full := agentcore.MCPToolName(regServer, t)
			if agentcore.InteractiveHiddenIn(hidden, full) || !agentcore.PersonaPermitsTool(policy, full) {
				continue
			}
			switch {
			case agentcore.IsCriticalTool(full) || slices.Contains(info.MutatingTools, t):
				writes = true
			case agentcore.IsParallelSafeTool(full) || agentcore.IsParallelSafeTool(agentcore.MCPToolName(info.Name, t)):
				reads = true
			default:
				undeclared = true
			}
		}
	}
	switch {
	case writes && reads:
		return connectorAccessMixed
	case writes:
		return connectorAccessWrite
	case reads && !undeclared:
		return connectorAccessReadOnly
	default:
		return connectorAccessUndeclared
	}
}

// connectorAccessFor maps each named connector to its connectorAccess. A name
// the catalog does not hold is left out: the card then claims nothing for it.
func connectorAccessFor(names []string, catalog []agent.OptionalServerInfo, hidden []string, policy *agentcore.PersonaToolPermissions) map[string]string {
	out := make(map[string]string, len(names))
	for _, n := range names {
		for _, info := range catalog {
			if strings.EqualFold(strings.TrimSpace(info.Name), strings.TrimSpace(n)) {
				out[n] = connectorAccess(info, hidden, policy)
				break
			}
		}
	}
	return out
}

// requestedAlwaysOn returns the requested connectors that are always on (name
// and display name), which validateEnableMCPConnectors accepts and drops.
func (s *Server) requestedAlwaysOn(requested []string) (names []string, display map[string]string) {
	display = map[string]string{}
	provider, ok := s.agent.(alwaysOnMCPServerCatalogProvider)
	if !ok || provider == nil {
		return nil, display
	}
	for _, info := range provider.AlwaysOnMCPServerCatalog() {
		name := strings.TrimSpace(info.Name)
		if name == "" || !info.Available {
			continue
		}
		if !slices.ContainsFunc(requested, func(r string) bool {
			r = strings.ToLower(strings.TrimSpace(r))
			return r == strings.ToLower(name) || r == agentcore.PromptSafeName(strings.ToLower(name))
		}) {
			continue
		}
		names = append(names, name)
		if dn := strings.TrimSpace(info.DisplayName); dn != "" {
			display[name] = dn
		}
	}
	return names, display
}

// connectorLabel is how a card names a connector: its display name, with the
// id beside it when they differ.
func connectorLabel(name string, displayNames map[string]string) string {
	if dn := strings.TrimSpace(displayNames[name]); dn != "" && !strings.EqualFold(dn, name) {
		return dn + " (" + name + ")"
	}
	return name
}
