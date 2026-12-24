package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

const (
	approvalAlertPerRuleTimeout = 15 * time.Second
	approvalAlertMinTotalBudget = 30 * time.Second
	approvalAlertMaxTotalBudget = 60 * time.Second
	approvalAlertTitleMaxRunes  = 120
	approvalAlertPruneLimit     = 256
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
	RecipientEmail    string
	Participants      string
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

// approvalAlertError is an internal background-dispatch error (never returned
// in an HTTP response, so kept distinct from browser-facing fmt.Errorf strings).
type approvalAlertError struct{ msg string }

func (e approvalAlertError) Error() string { return e.msg }

func approvalAlertKey(ruleName, userEmail, convID string) string {
	return ruleName + "\x00" + pgtext.EmailKey(userEmail) + "\x00" + convID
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
// the effective approval_alerts[] rules (admin workspace override when present,
// else the bundle manifest's approval_alerts) and invokes matching MCP tools
// directly (no LLM). All DB lookups (admin override, title refresh, Multiplayer
// participants) run inside the bounded goroutine so approval staging never
// blocks on database work.
func (s *Server) fireApprovalAlerts(approval *store.Approval, ownerEmail, convTitle string) {
	if s == nil || approval == nil {
		return
	}
	if s.store == nil && (s.clientConfig == nil || len(s.clientConfig.ApprovalAlerts) == 0) {
		return
	}
	if strings.TrimSpace(ownerEmail) == "" {
		ownerEmail = approval.UserEmail
	}
	ap := *approval
	send := func() {
		ctx, cancel := context.WithTimeout(detachedCtx(ap.UserEmail, ap.ConversationID, ""), approvalAlertMaxTotalBudget)
		defer cancel()

		rules := s.effectiveApprovalAlertRulesForDispatch(ctx)
		if len(rules) == 0 {
			return
		}
		totalBudget := time.Duration(len(rules)) * approvalAlertPerRuleTimeout
		if totalBudget < approvalAlertMinTotalBudget {
			totalBudget = approvalAlertMinTotalBudget
		}
		if totalBudget > approvalAlertMaxTotalBudget {
			totalBudget = approvalAlertMaxTotalBudget
		}
		dispatchCtx, dispatchCancel := context.WithTimeout(ctx, totalBudget)
		defer dispatchCancel()

		title, participants := s.resolveApprovalAlertMetadata(dispatchCtx, ownerEmail, ap.UserEmail, ap.ConversationID, convTitle)
		alertCtx := ApprovalAlertContext{
			UserEmail:         ap.UserEmail,
			OwnerEmail:        ownerEmail,
			RecipientEmail:    ap.UserEmail,
			Participants:      strings.Join(participants, ", "),
			ConversationID:    ap.ConversationID,
			ConversationTitle: formatApprovalAlertTitle(title),
			ChatURL:           s.approvalAlertChatURL(ap.ConversationID),
			ToolName:          ap.ToolName,
			ToolLabel:         formatApprovalAlertToolLabel(ap.ToolName, ap.MCPServer),
			ApprovalID:        ap.ID,
			AppName:           s.approvalAlertAppName(),
		}
		egress := s.approvalHostEgress(dispatchCtx, &ap)
		s.dispatchApprovalAlerts(dispatchCtx, rules, alertCtx, participants, egress)
	}
	s.background.Go("httpapi.approval_alert", send)
}

func (s *Server) manifestApprovalAlertRules() []clientconfig.ApprovalAlertRule {
	if s == nil || s.clientConfig == nil || len(s.clientConfig.ApprovalAlerts) == 0 {
		return []clientconfig.ApprovalAlertRule{}
	}
	out := make([]clientconfig.ApprovalAlertRule, len(s.clientConfig.ApprovalAlerts))
	for i := range s.clientConfig.ApprovalAlerts {
		out[i] = s.clientConfig.ApprovalAlerts[i].Clone()
	}
	return out
}

func (s *Server) effectiveApprovalAlertRulesForDispatch(ctx context.Context) []clientconfig.ApprovalAlertRule {
	if st := s.approvalAlertsStore(); st != nil {
		rec, ok, err := st.ApprovalAlertsConfig(ctx)
		if err != nil {
			logging.From(ctx).Warn("approval alert: failed to read workspace override; falling back to manifest rules",
				"err", safe.LogSafe(err.Error()))
		} else if ok {
			var rules []clientconfig.ApprovalAlertRule
			if uerr := json.Unmarshal(rec.RulesJSON, &rules); uerr != nil {
				logging.From(ctx).Warn("approval alert: invalid workspace override JSON; falling back to manifest rules",
					"err", safe.LogSafe(uerr.Error()))
			} else {
				return rules
			}
		}
	}
	return s.manifestApprovalAlertRules()
}

// resolveApprovalAlertMetadata fetches the latest conversation title (when
// missing) and the authorized Multiplayer participant list under the bounded
// alert context. Private, archived, or lockdown chats never expand beyond the
// owner/actor, and explicitly excluded Multiplayer users are always filtered
// out. Lockdown is lockdownApplies, so FLEET_LOCKDOWN_ONLY covers a chat
// created before the switch was turned on.
func (s *Server) resolveApprovalAlertMetadata(ctx context.Context, ownerEmail, actorEmail, convID, fallbackTitle string) (string, []string) {
	title := fallbackTitle
	var extra []string
	if s.store != nil && convID != "" {
		if conv, err := s.store.Get(ctx, ownerEmail, convID); err == nil && conv != nil {
			if strings.TrimSpace(title) == "" {
				title = conv.Title
			}
			if !s.lockdownApplies(conv.Lockdown) {
				extra = s.authorizedAlertParticipants(ctx, conv)
			}
		}
	}
	return title, mergeAlertParticipants(ownerEmail, actorEmail, extra)
}

// authorizedAlertParticipants keeps the chat's listed participants who may
// open it now. The stored list is only what the owner typed: it is checked
// for shape, not against accounts, and disabling an account or making it a
// viewer leaves it in place. So each name goes through the check that lets a
// participant into the chat (GetMultiplayerConversation: a live, enabled,
// non-viewer account, not excluded, on the chat's team), and anyone who fails
// it, or whose check errors, gets no alert: an alert carries the chat's
// title, link and roster.
func (s *Server) authorizedAlertParticipants(ctx context.Context, conv *store.Conversation) []string {
	candidates := activeMultiplayerParticipants(conv)
	out := make([]string, 0, len(candidates))
	for _, p := range candidates {
		mc, err := s.store.GetMultiplayerConversation(ctx, p, conv.ID)
		if err != nil {
			logging.From(ctx).Warn("approval alert: participant access check failed; not alerting them",
				"conv_id", safe.LogSafe(conv.ID), "err", safe.LogSafe(err.Error()))
			continue
		}
		if mc != nil {
			out = append(out, p)
		}
	}
	return out
}

// approvalAlertRecipientCanSignIn reports whether email names an enabled
// account, the bar membershipMiddleware sets for opening any chat. The owner
// and the person whose card it is are added to an alert without the
// Multiplayer check participants go through, and a Multiplayer chat stays
// open to its participants after its owner's account is disabled, so this is
// what keeps a disabled owner from being sent the chat's title, link and
// roster. A failed lookup counts as no (the alert discloses the chat). With
// no store there is no directory to ask, so every recipient passes.
func (s *Server) approvalAlertRecipientCanSignIn(ctx context.Context, email string) bool {
	if s.store == nil {
		return true
	}
	u, err := s.store.GetUser(ctx, email)
	if err != nil {
		if !errors.Is(err, store.ErrUserNotFound) {
			logging.From(ctx).Warn("approval alert: recipient account check failed; not alerting them",
				"err", safe.LogSafe(err.Error()))
		}
		return false
	}
	return u != nil && u.Enabled
}

func activeMultiplayerParticipants(conv *store.Conversation) []string {
	if conv == nil || !conv.Multiplayer || conv.Lockdown || conv.ArchivedAt != nil {
		return nil
	}
	excluded := make(map[string]bool, len(conv.MultiplayerExcluded))
	for _, ex := range conv.MultiplayerExcluded {
		if e := pgtext.EmailKey(ex); e != "" {
			excluded[e] = true
		}
	}
	out := make([]string, 0, len(conv.MultiplayerParticipants))
	for _, p := range conv.MultiplayerParticipants {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || excluded[pgtext.EmailKey(trimmed)] {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func mergeAlertParticipants(ownerEmail, actorEmail string, roster []string) []string {
	seen := make(map[string]bool, len(roster)+2)
	out := make([]string, 0, len(roster)+2)
	add := func(email string) {
		e := strings.TrimSpace(email)
		if e == "" {
			return
		}
		key := pgtext.EmailKey(e)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, e)
	}
	add(ownerEmail)
	add(actorEmail)
	for _, m := range roster {
		add(m)
	}
	return out
}

func recipientsForAlertRule(rule clientconfig.ApprovalAlertRule, data ApprovalAlertContext, participants []string) (recipients []string, channelOnce bool) {
	switch rule.EffectiveAudience() {
	case clientconfig.ApprovalAlertAudienceOnce:
		return []string{data.UserEmail}, true
	case clientconfig.ApprovalAlertAudienceOwner:
		if strings.TrimSpace(data.OwnerEmail) != "" {
			return []string{data.OwnerEmail}, false
		}
		return []string{data.UserEmail}, false
	case clientconfig.ApprovalAlertAudienceParticipants:
		if len(participants) > 0 {
			return participants, false
		}
		return mergeAlertParticipants(data.OwnerEmail, data.UserEmail, nil), false
	default:
		return []string{data.UserEmail}, false
	}
}

func (s *Server) approvalAlertEnvLookup(key string) string {
	if s.approvalAlertEnv != nil {
		return s.approvalAlertEnv(key)
	}
	return envreg.Unregistered(key)
}

func (s *Server) bundleDeclaresMCPServer(name string) bool {
	if s.clientConfig != nil {
		for i := range s.clientConfig.MCPCatalog {
			if s.clientConfig.MCPCatalog[i].Name == name {
				return true
			}
		}
		for _, meta := range s.clientConfig.ConnectorMeta() {
			if meta.Name == name {
				return true
			}
		}
	}
	if s.agent != nil {
		for _, st := range s.agent.MCPCatalog() {
			if st.ServerName == name {
				return true
			}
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
func (s *Server) dispatchApprovalAlerts(ctx context.Context, rules []clientconfig.ApprovalAlertRule, data ApprovalAlertContext, participants []string, egress tools.HostEgress) {
	log := logging.From(ctx)
	handledRecipients := map[string]bool{}
	prefsCache := map[string]store.UserApprovalAlertPrefs{}
	isMutedFor := func(email, ruleName string) bool {
		key := pgtext.EmailKey(email)
		if key == "" {
			return false
		}
		prefs, ok := prefsCache[key]
		if !ok {
			if st := s.userApprovalAlertPrefsStore(); st != nil {
				if loaded, err := st.GetUserApprovalAlertPrefs(ctx, email); err == nil {
					prefs = loaded
				}
			}
			prefsCache[key] = prefs
		}
		return prefs.IsRuleMuted(ruleName)
	}
	liveCache := map[string]bool{}
	canSignIn := func(email string) bool {
		key := pgtext.EmailKey(email)
		live, ok := liveCache[key]
		if !ok {
			live = s.approvalAlertRecipientCanSignIn(ctx, email)
			liveCache[key] = live
		}
		return live
	}
	for i := range rules {
		rule := rules[i]
		if !rule.IsEnabled() {
			continue
		}
		if !rule.EnvGateSatisfied(s.approvalAlertEnvLookup) {
			continue
		}

		recipients, channelOnce := recipientsForAlertRule(rule, data, participants)
		cooldown := rule.EffectiveCooldown()
		for _, recipient := range recipients {
			recipientKey := pgtext.EmailKey(recipient)
			if handledRecipients[recipientKey] {
				continue
			}
			if isMutedFor(recipient, rule.Name) {
				log.Debug("approval alert: muted by user preference; skipping",
					"rule", safe.LogSafe(rule.Name),
					"conv_id", safe.LogSafe(data.ConversationID))
				continue
			}
			// A rule addressed to people (not a shared channel) reaches only
			// someone who can still sign in to open the chat.
			if !channelOnce && !canSignIn(recipient) {
				log.Debug("approval alert: recipient account is not enabled; skipping",
					"rule", safe.LogSafe(rule.Name),
					"conv_id", safe.LogSafe(data.ConversationID))
				continue
			}
			cooldownTarget := recipient
			if channelOnce {
				cooldownTarget = "*"
			}
			key := approvalAlertKey(rule.Name, cooldownTarget, data.ConversationID)
			allowed, token := s.approvalAlertCooldown.reserve(key, cooldown)
			if !allowed {
				// A stop_on_success rule that already fired within the cooldown
				// window must still stop fallback rules so a multi-card batch does
				// not spill over into a secondary channel.
				if rule.StopOnSuccess {
					if channelOnce {
						return
					}
					handledRecipients[recipientKey] = true
				}
				continue
			}

			deliveryData := data
			deliveryData.RecipientEmail = recipient
			renderedArgs, err := renderApprovalAlertArgs(rule.Args, deliveryData)
			if err != nil {
				s.approvalAlertCooldown.release(key, token)
				log.Error("approval alert: template render failed",
					"rule", safe.LogSafe(rule.Name),
					"conv_id", safe.LogSafe(data.ConversationID),
					"approval_id", safe.LogSafe(data.ApprovalID),
					"err", safe.LogSafe(err.Error()))
				continue
			}

			ruleCtx, ruleCancel := context.WithTimeout(ctx, approvalAlertPerRuleTimeout)
			sent, skipped, err := s.sendApprovalAlertViaMCP(ruleCtx, rule, recipient, renderedArgs, egress)
			ruleCancel()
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
				if channelOnce {
					return
				}
				handledRecipients[recipientKey] = true
			}
		}
	}
}

func (s *Server) sendApprovalAlertViaMCP(
	ctx context.Context,
	rule clientconfig.ApprovalAlertRule,
	userEmail string,
	args map[string]any,
	egress tools.HostEgress,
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
		regServer := agentcore.RegisteredMCPName(rule.Server, rule.Account)
		broker := s.agent.MCPBroker()
		catalog := s.agent.MCPCatalog()
		var release func()
		// Open a selection-specific scope (for both default and named accounts)
		// so user-dependent env keys (${FLEET_USER_EMAIL}) and named seats are
		// always resolved through the broker. Retain the shared broker only
		// when the engine has no scope opener (tests).
		scope, err := s.agent.OpenApprovalMCPScope(ctx, agentcore.MCPSelection{{
			Server:  rule.Server,
			Account: rule.Account,
		}}, "", agentcore.NewMCPUserIdentity(userEmail))
		if err != nil {
			return false, false, err
		}
		if scope != nil {
			broker = scope.Broker
			catalog = scope.Catalog
			release = func() {
				closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), approvalScopeCloseTimeout)
				defer cancel()
				_ = scope.Close(closeCtx)
			}
		}
		if release != nil {
			defer release()
		}
		if broker == nil || !catalogHasServer(catalog, regServer) {
			return false, true, nil
		}
		text, isErr, callErr := broker.CallMCP(ctx, regServer, rule.Tool, args)
		if callErr != nil {
			return false, false, callErr
		}
		if isErr {
			return false, false, approvalAlertError{msg: "tool returned error: " + strings.TrimSpace(text)}
		}
		return true, false, nil

	case clientconfig.ApprovalAlertSourceRemote:
		if s.agent == nil || strings.TrimSpace(userEmail) == "" {
			return false, true, nil
		}
		account := rule.Account
		if account == "" {
			// OpenApprovalRemoteMCPScope uses Exact=true (empty account = literal
			// unlabeled seat). When a rule omits account, resolve the user's
			// default connected seat from metadata so named seats (e.g. Slack
			// labeled "work") still receive alerts while execution stays in the
			// credential-owning broker.
			account = s.defaultRemoteAlertAccount(ctx, userEmail, rule.Server)
		}
		// Route remote alerts through the engine's broker-owned remote scope
		// boundary (AGENTS.md: credentials stay out-of-process in the broker,
		// never executed in-process on the HTTP server).
		ov, err := s.agent.OpenApprovalRemoteMCPScope(ctx, userEmail, rule.Server, account, egress)
		if err != nil {
			return false, false, err
		}
		if ov == nil || !ov.Active() {
			return false, true, nil
		}
		defer ov.Close()

		broker := ov.CallBroker()
		if broker == nil {
			return false, true, nil
		}
		regName := findRemoteAlertServer(ov, rule.Server, account)
		if regName == "" {
			return false, true, nil
		}
		text, isErr, callErr := broker.CallMCP(ctx, regName, rule.Tool, args)
		if callErr != nil {
			return false, false, callErr
		}
		if isErr {
			return false, false, approvalAlertError{msg: "tool returned error: " + strings.TrimSpace(text)}
		}
		return true, false, nil

	default:
		return false, false, approvalAlertError{msg: "unknown approval alert source " + source}
	}
}

func (s *Server) defaultRemoteAlertAccount(ctx context.Context, userEmail, serverName string) string {
	if s.remoteMCP == nil || !s.remoteMCP.Enabled() {
		return ""
	}
	conns, err := s.remoteMCP.ConnectedServersForUser(ctx, userEmail)
	if err != nil {
		return ""
	}
	hasUnlabeled := false
	fallback := ""
	hasFallback := false
	for _, c := range conns {
		if c.Name != serverName {
			continue
		}
		if c.Default {
			return c.Account
		}
		if c.Account == "" {
			hasUnlabeled = true
		}
		if !hasFallback {
			fallback = c.Account
			hasFallback = true
		}
	}
	if hasUnlabeled {
		return ""
	}
	return fallback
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
			return nil, approvalAlertError{msg: path + ": " + err.Error()}
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return nil, approvalAlertError{msg: path + ": " + err.Error()}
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
