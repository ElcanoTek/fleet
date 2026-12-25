package httpapi

import (
	"fmt"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// Connector auto-recommendation (#512): when a chat message is relevant to an
// Optional MCP connector the user has NOT enabled, add a note to the turn context
// so the agent can suggest connecting it — via the EXISTING /settings/connections
// OAuth flow, never auto-connecting. Detection reuses the #506 BM25 index over the
// connector catalog's {name, display, description}; it is deterministic, needs no
// network, and is DEFAULT ON (FLEET_CONNECTOR_RECOMMENDATIONS_ENABLED).

const maxConnectorRecommendations = 2

// recommendConnectors ranks the Optional MCP catalog against the user's message
// (BM25) and returns up to `limit` connectors that are RELEVANT but NOT already
// enabled for this turn. An already-enabled connector is never recommended; a
// message with no term overlap yields nothing (BM25 excludes zero-score hits).
//
// enabled is keyed by LOWERCASED server name (see enabledConnectorSet): the
// persisted opt-in list is lowercased on write (seedConversationMCP /
// setOptionalMCPServers) while catalog names keep their bundle spelling, so a
// case-sensitive lookup would let a connector the chat already has through as
// "NOT connected".
// connectorQueryStopWords filters high-frequency English function words out of
// connector recommendation queries so generic sentences ("check this on the
// list for one") do not falsely match connector descriptions ("Turn this on,
// then ask for an image...").
var connectorQueryStopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "by": true, "can": true, "could": true, "do": true, "does": true,
	"for": true, "from": true, "get": true, "has": true, "have": true, "hey": true,
	"hi": true, "how": true, "i": true, "if": true, "in": true, "into": true,
	"is": true, "it": true, "its": true, "just": true, "let": true, "make": true,
	"me": true, "my": true, "no": true, "not": true, "now": true, "of": true,
	"on": true, "one": true, "or": true, "our": true, "out": true, "please": true,
	"see": true, "so": true, "some": true, "still": true, "that": true, "the": true,
	"their": true, "them": true, "then": true, "there": true, "these": true, "they": true,
	"this": true, "to": true, "too": true, "turn": true, "up": true, "us": true,
	"use": true, "was": true, "we": true, "what": true, "when": true, "where": true,
	"which": true, "who": true, "will": true, "with": true, "would": true, "yes": true,
	"you": true, "your": true,
}

func stripConnectorStopWords(msg string) string {
	fields := strings.Fields(msg)
	kept := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.Trim(strings.ToLower(f), ".,!?;:\"'()[]{}")
		if len(clean) < 2 || connectorQueryStopWords[clean] {
			continue
		}
		kept = append(kept, f)
	}
	return strings.Join(kept, " ")
}

func recommendConnectors(userMessage string, catalog []agent.OptionalServerInfo, enabled map[string]bool, limit int) []agent.OptionalServerInfo {
	msg := stripConnectorStopWords(strings.TrimSpace(userMessage))
	if msg == "" || len(catalog) == 0 || limit <= 0 {
		return nil
	}
	byName := make(map[string]agent.OptionalServerInfo, len(catalog))
	docs := make([]tools.BM25Doc, 0, len(catalog))
	for _, srv := range catalog {
		lower := strings.ToLower(strings.TrimSpace(srv.Name))
		if lower == "" || lower == agent.OptionalNativeImageGenName || enabled[lower] {
			continue // native toggle or already enabled — nothing to recommend
		}
		byName[srv.Name] = srv
		docs = append(docs, tools.BM25Doc{
			ID:   srv.Name,
			Text: srv.Name + " " + srv.DisplayName + " " + srv.Description,
		})
	}
	if len(docs) == 0 {
		return nil
	}
	out := make([]agent.OptionalServerInfo, 0, limit)
	for _, hit := range tools.NewBM25Index(docs).Search(msg, limit) {
		if srv, ok := byName[hit.ID]; ok {
			out = append(out, srv)
		}
	}
	return out
}

// appendConnectorRecommendationBlock appends a note listing the
// relevant-but-unconnected connectors so the agent can suggest the user connect
// them. The note is guidance/DATA for the model — it explicitly states the tools
// are NOT available yet, so the agent can't hallucinate access. No-op when empty.
func appendConnectorRecommendationBlock(message string, recs []agent.OptionalServerInfo) string {
	if len(recs) == 0 {
		return message
	}
	var b strings.Builder
	b.WriteString(message)
	b.WriteString("\n\n---\n**Possibly-relevant connectors (NOT currently connected):**\n")
	for _, srv := range recs {
		name := strings.TrimSpace(srv.DisplayName)
		if name == "" {
			name = srv.Name
		}
		if desc := strings.TrimSpace(srv.Description); desc != "" {
			fmt.Fprintf(&b, "- **%s** — %s\n", name, desc)
		} else {
			fmt.Fprintf(&b, "- **%s**\n", name)
		}
	}
	b.WriteString("\nThese connectors are NOT enabled for this chat, so you do NOT have their tools. " +
		"If the request needs one, tell the user it's available and suggest they connect it from the " +
		"Connections settings page (/settings/connections) — do NOT claim you can use it until they do.\n")
	return b.String()
}

// enabledConnectorSet unions the connector name lists into one lookup set keyed
// by lowercased, trimmed name — the normalization the opt-in list is persisted
// under — so membership is decided the way the turn actually resolves servers.
func enabledConnectorSet(lists ...[]string) map[string]bool {
	enabled := make(map[string]bool)
	for _, list := range lists {
		for _, n := range list {
			if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
				enabled[n] = true
			}
		}
	}
	return enabled
}

// applyConnectorRecommendations appends connector recommendations to userMessage
// when the feature is enabled (#512), else returns it unchanged. A method so
// postChat stays a single statement (no added complexity).
//
// The "already enabled" set is the UNION of the conversation's persisted opt-in
// list (conv.OptionalMCPServersEnabled — the set the turn really runs with,
// see runTurnAsync) and the request's creation-time seed. The request seed
// alone is wrong on every turn after the first: a follow-up message and a
// queue-drained turn (launchQueuedTurn) never carry enabled_optional, so
// judging by the seed told the model a connector the chat HAS was "NOT
// enabled" and had it steer the user to reconnect it.
func (s *Server) applyConnectorRecommendations(userMessage, rawMessage string, persistedEnabled, requestEnabled []string) string {
	if !s.cfg.LiveConnectorRecommendationsEnabled() || s.agent == nil {
		return userMessage
	}
	hidden := agentcore.InteractiveHiddenTools()
	// When enable_mcp_connectors is available (the default), every connected
	// bundled optional connector is already listed in system-prompt Layer 2
	// ("Available Optional MCP Connectors") with instructions to call
	// enable_mcp_connectors directly. Appending this legacy per-turn
	// "/settings/connections" note would duplicate the system prompt, pollute
	// user injected_context, and contradict enable_mcp_connectors.
	if !agentcore.InteractiveHiddenIn(hidden, tools.EnableMCPConnectorsToolName) {
		return userMessage
	}
	enabled := enabledConnectorSet(persistedEnabled, requestEnabled)
	// A connector whose every tool interactive_hidden_tools keeps out of chat
	// is not recommended: connecting it would give this chat no tool, and the
	// picker does not list it (mcp_servers_hidden.go).
	catalog := chatVisibleConnectors(s.agent.MCPServerCatalog(), hidden)
	recs := recommendConnectors(rawMessage, catalog, enabled, maxConnectorRecommendations)
	return appendConnectorRecommendationBlock(userMessage, recs)
}
