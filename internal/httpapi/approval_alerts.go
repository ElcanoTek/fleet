package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config/envreg"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcp"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

const (
	approvalAlertTimeout       = 30 * time.Second
	approvalAlertTitleMaxRunes = 120
	approvalAlertPruneLimit    = 256
)

// ApprovalAlertContext is the template data passed to manifest approval_alerts[]
// rules when a blocking approval card is staged (docs/APPROVAL-ALERTS.md).
//
// Security: it carries ONLY safe metadata (never the staged tool arguments) so
// external alert channels (email, Slack, SMS, ...) cannot leak sensitive call
// payloads.
type ApprovalAlertContext struct {
	UserEmail         string
	OwnerEmail        string
	ConversationID    string
	ConversationTitle string
	ChatURL           string
	ToolName          string
	ToolLabel         string
	ApprovalID        string
	AppName           string
}

// approvalAlertCooldown deduplicates burst approval alerts per
// (ruleName, userEmail, conversationID). Zero-value safe so test Servers built
// as struct literals work without explicit initialization.
type approvalAlertCooldown struct {
	mu      sync.Mutex
	entries map[string]approvalAlertStamp
	nowFunc func() time.Time
}

type approvalAlertStamp struct {
	sentAt   time.Time
	cooldown time.Duration
}

func (c *approvalAlertCooldown) now() time.Time {
	if c.nowFunc != nil {
		return c.nowFunc()
	}
	return time.Now()
}

func approvalAlertKey(ruleName, userEmail, convID string) string {
	return ruleName + "\x00" + strings.ToLower(strings.TrimSpace(userEmail)) + "\x00" + convID
}

// reserve checks whether an alert for key may fire under cooldown. If allowed,
// it reserves the slot immediately so concurrent cards staged in the same turn
// do not race and double-send. Call release on send failure so a later card can
// retry.
func (c *approvalAlertCooldown) reserve(key string, cooldown time.Duration) (allowed bool, token time.Time) {
	if cooldown <= 0 {
		return true, time.Time{}
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]approvalAlertStamp)
	}
	if prev, ok := c.entries[key]; ok && now.Sub(prev.sentAt) < cooldown {
		return false, time.Time{}
	}
	if len(c.entries) >= approvalAlertPruneLimit {
		for k, st := range c.entries {
			if now.Sub(st.sentAt) >= st.cooldown {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = approvalAlertStamp{sentAt: now, cooldown: cooldown}
	return true, now
}

// release cancels a reservation made by reserve when delivery failed or the
// target MCP server was unavailable, so a fallback or later card is not
// suppressed by an alert that never went out.
func (c *approvalAlertCooldown) release(key string, token time.Time) {
	if token.IsZero() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, ok := c.entries[key]; ok && prev.sentAt.Equal(token) {
		delete(c.entries, key)
	}
}

func (s *Server) approvalAlertChatURL(convID string) string {
	base := ""
	if s.cfg != nil {
		base = strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	}
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(envreg.Get("FLEET_PUBLIC_URL")), "/")
	}
	if convID == "" {
		return base
	}
	return base + "/chat?c=" + url.QueryEscape(convID)
}

func (s *Server) approvalAlertAppName() string {
	if s.clientConfig != nil {
		if name := strings.TrimSpace(s.clientConfig.Branding.AppName); name != "" {
			return name
		}
	}
	return "Fleet"
}

func formatApprovalAlertTitle(raw string) string {
	title := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if title == "" {
		return "Untitled conversation"
	}
	runes := []rune(title)
	if len(runes) > approvalAlertTitleMaxRunes {
		return string(runes[:approvalAlertTitleMaxRunes-1]) + "…"
	}
	return title
}

func formatApprovalAlertToolLabel(toolName, mcpServer string) string {
	srv := strings.TrimSpace(mcpServer)
	if srv != "" {
		prefix := "mcp_" + srv + "_"
		if strings.HasPrefix(toolName, prefix) {
			bare := strings.TrimPrefix(toolName, prefix)
			if bare != "" {
				return fmt.Sprintf("%s (%s)", bare, srv)
			}
		}
	}
	return toolName
}

// fireApprovalAlerts launches a detached, time-bounded goroutine that evaluates
// the bundle's approval_alerts[] rules and invokes matching MCP tools directly
// (no LLM). No-op when the bundle declares no rules.
func (s *Server) fireApprovalAlerts(approval *store.Approval, ownerEmail, convTitle string) {
	if s == nil || s.clientConfig == nil || len(s.clientConfig.ApprovalAlerts) == 0 || approval == nil {
		return
	}
	if strings.TrimSpace(ownerEmail) == "" {
		ownerEmail = approval.UserEmail
	}
	if s.store != nil && approval.ConversationID != "" {
		// Best-effort refresh of the conversation title if it was updated after
		// turn start (e.g. auto-titled on the first message).
		if strings.TrimSpace(convTitle) == "" {
			if conv, err := s.store.Get(context.Background(), ownerEmail, approval.ConversationID); err == nil && conv != nil {
				convTitle = conv.Title
			}
		}
	}
	alertCtx := ApprovalAlertContext{
		UserEmail:         approval.UserEmail,
		OwnerEmail:        ownerEmail,
		ConversationID:    approval.ConversationID,
		ConversationTitle: formatApprovalAlertTitle(convTitle),
		ChatURL:           s.approvalAlertChatURL(approval.ConversationID),
		ToolName:          approval.ToolName,
		ToolLabel:         formatApprovalAlertToolLabel(approval.ToolName, approval.MCPServer),
		ApprovalID:        approval.ID,
		AppName:           s.approvalAlertAppName(),
	}
	rules := append([]clientconfig.ApprovalAlertRule(nil), s.clientConfig.ApprovalAlerts...)
	send := func() {
		ctx, cancel := context.WithTimeout(detachedCtx(alertCtx.UserEmail, alertCtx.ConversationID, ""), approvalAlertTimeout)
		defer cancel()
		s.dispatchApprovalAlerts(ctx, rules, alertCtx)
	}
	s.background.Go("httpapi.approval_alert", send)
}

func (s *Server) approvalAlertEnvLookup(key string) string {
	if s.approvalAlertEnv != nil {
		return s.approvalAlertEnv(key)
	}
	return envreg.Get(key)
}

func (s *Server) bundleDeclaresMCPServer(name string) bool {
	if s.clientConfig == nil {
		return false
	}
	for i := range s.clientConfig.MCPCatalog {
		if s.clientConfig.MCPCatalog[i].Name == name {
			return true
		}
	}
	return false
}

func catalogHasServer(catalog []mcp.ServerTool, regServer string) bool {
	for i := range catalog {
		if catalog[i].ServerName == regServer {
			return true
		}
	}
	return false
}

// dispatchApprovalAlerts evaluates rules in manifest order, calling each
// eligible rule's MCP tool directly via the host-side broker or the user's
// remote MCP overlay. Errors are logged and never propagate to approval staging.
func (s *Server) dispatchApprovalAlerts(ctx context.Context, rules []clientconfig.ApprovalAlertRule, data ApprovalAlertContext) {
	log := logging.From(ctx)
	for i := range rules {
		rule := rules[i]
		if !rule.IsEnabled() {
			continue
		}
		if !rule.EnvGateSatisfied(s.approvalAlertEnvLookup) {
			continue
		}

		cooldown := rule.EffectiveCooldown()
		key := approvalAlertKey(rule.Name, data.UserEmail, data.ConversationID)
		allowed, token := s.approvalAlertCooldown.reserve(key, cooldown)
		if !allowed {
			// A stop_on_success rule that already fired within the cooldown
			// window must still stop fallback rules so a multi-card batch does
			// not spill over into a secondary channel.
			if rule.StopOnSuccess {
				return
			}
			continue
		}

		renderedArgs, err := renderApprovalAlertArgs(rule.Args, data)
		if err != nil {
			s.approvalAlertCooldown.release(key, token)
			log.Error("approval alert: template render failed",
				"rule", safe.LogSafe(rule.Name),
				"conv_id", safe.LogSafe(data.ConversationID),
				"approval_id", safe.LogSafe(data.ApprovalID),
				"err", safe.LogSafe(err.Error()))
			continue
		}

		sent, skipped, err := s.sendApprovalAlertViaMCP(ctx, rule, data.UserEmail, renderedArgs)
		if err != nil {
			s.approvalAlertCooldown.release(key, token)
			log.Warn("approval alert: MCP call failed",
				"rule", safe.LogSafe(rule.Name),
				"server", safe.LogSafe(rule.Server),
				"tool", safe.LogSafe(rule.Tool),
				"conv_id", safe.LogSafe(data.ConversationID),
				"approval_id", safe.LogSafe(data.ApprovalID),
				"err", safe.LogSafe(agentcore.RedactSecrets(err.Error())))
			continue
		}
		if skipped || !sent {
			s.approvalAlertCooldown.release(key, token)
			log.Debug("approval alert: target MCP server not active; skipping rule",
				"rule", safe.LogSafe(rule.Name),
				"server", safe.LogSafe(rule.Server),
				"conv_id", safe.LogSafe(data.ConversationID))
			continue
		}

		log.Info("approval alert: sent",
			"rule", safe.LogSafe(rule.Name),
			"server", safe.LogSafe(rule.Server),
			"tool", safe.LogSafe(rule.Tool),
			"conv_id", safe.LogSafe(data.ConversationID),
			"approval_id", safe.LogSafe(data.ApprovalID))
		if rule.StopOnSuccess {
			return
		}
	}
}

func (s *Server) sendApprovalAlertViaMCP(
	ctx context.Context,
	rule clientconfig.ApprovalAlertRule,
	userEmail string,
	args map[string]any,
) (sent bool, skipped bool, err error) {
	source := rule.EffectiveSource()
	if source == clientconfig.ApprovalAlertSourceAuto {
		if s.bundleDeclaresMCPServer(rule.Server) {
			source = clientconfig.ApprovalAlertSourceBundle
		} else {
			source = clientconfig.ApprovalAlertSourceRemote
		}
	}

	switch source {
	case clientconfig.ApprovalAlertSourceBundle:
		if s.agent == nil {
			return false, true, nil
		}
		broker := s.agent.MCPBroker()
		if broker == nil {
			return false, true, nil
		}
		regServer := agentcore.RegisteredMCPName(rule.Server, rule.Account)
		if !catalogHasServer(s.agent.MCPCatalog(), regServer) {
			return false, true, nil
		}
		text, isErr, callErr := broker.CallMCP(ctx, regServer, rule.Tool, args)
		if callErr != nil {
			return false, false, callErr
		}
		if isErr {
			return false, false, fmt.Errorf("tool returned error: %s", strings.TrimSpace(text))
		}
		return true, false, nil

	case clientconfig.ApprovalAlertSourceRemote:
		if s.remoteMCP == nil || !s.remoteMCP.Enabled() || strings.TrimSpace(userEmail) == "" {
			return false, true, nil
		}
		var accounts map[string]string
		if rule.Account != "" {
			accounts = map[string]string{rule.Server: rule.Account}
		}
		sel := agent.RemoteMCPEnabledOnly([]string{rule.Server}, accounts)
		ov, err := agent.BuildRemoteMCPOverlay(ctx, s.remoteMCP, userEmail, nil, sel)
		if err != nil {
			return false, false, err
		}
		if ov == nil || !ov.Active() || ov.Client == nil {
			return false, true, nil
		}
		defer ov.Close()

		regName := findRemoteAlertServer(ov, rule.Server, rule.Account)
		if regName == "" {
			return false, true, nil
		}
		res, err := ov.Client.CallToolOn(ctx, regName, rule.Tool, args)
		if err != nil {
			return false, false, err
		}
		if res != nil && res.IsError {
			var parts []string
			for _, b := range res.Content {
				if t := strings.TrimSpace(b.Text); t != "" {
					parts = append(parts, t)
				}
			}
			return false, false, fmt.Errorf("tool returned error: %s", strings.Join(parts, "; "))
		}
		return true, false, nil

	default:
		return false, false, fmt.Errorf("unknown approval alert source %q", source)
	}
}

func findRemoteAlertServer(ov *agent.RemoteMCPOverlay, wantServer, wantAccount string) string {
	for reg, seat := range ov.Seats {
		if seat.Server != wantServer {
			continue
		}
		if wantAccount != "" && seat.Account != wantAccount {
			continue
		}
		return reg
	}
	if wantAccount == "" && ov.Servers[wantServer] {
		return wantServer
	}
	reg := agentcore.RegisteredMCPName(wantServer, wantAccount)
	if ov.Servers[reg] {
		return reg
	}
	return ""
}

// renderApprovalAlertArgs renders every string template inside raw (recursing
// through nested maps and slices) against data while preserving non-string
// scalar types (booleans, numbers, etc.) verbatim.
func renderApprovalAlertArgs(raw map[string]any, data ApprovalAlertContext) (map[string]any, error) {
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		rv, err := renderApprovalAlertValue(k, v, data)
		if err != nil {
			return nil, err
		}
		out[k] = rv
	}
	return out, nil
}

func renderApprovalAlertValue(path string, val any, data ApprovalAlertContext) (any, error) {
	switch v := val.(type) {
	case string:
		tmpl, err := template.New(path).Option("missingkey=error").Parse(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return buf.String(), nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			rv, err := renderApprovalAlertValue(path+"."+k, child, data)
			if err != nil {
				return nil, err
			}
			out[k] = rv
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			rv, err := renderApprovalAlertValue(fmt.Sprintf("%s[%d]", path, i), child, data)
			if err != nil {
				return nil, err
			}
			out[i] = rv
		}
		return out, nil
	default:
		return v, nil
	}
}
