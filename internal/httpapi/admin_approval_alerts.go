// Admin-managed approval alert rules (docs/APPROVAL-ALERTS.md): the Approval
// alerts panel of the web admin page. GET returns the effective ordered rules
// (admin workspace override when saved, else the bundle manifest's
// approval_alerts[] defaults), the manifest defaults, per-rule env-gate status,
// and discovered bundle/remote MCP servers; PUT validates and saves a workspace
// override (applied LIVE on the next approval card, no restart); DELETE clears
// the override to revert to bundle defaults; POST /test fires one real
// synthetic alert to the calling admin bypassing cooldown.
//
// Everything here is admin-gated (adminMiddleware) and secret-free by
// construction: credentials stay in the out-of-process MCP broker and remote
// MCP store, never in rule configs or HTTP responses.

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

type approvalAlertsConfigStore interface {
	ApprovalAlertsConfig(ctx context.Context) (store.ApprovalAlertsConfigRecord, bool, error)
	SetApprovalAlertsConfig(ctx context.Context, rulesJSON []byte, updatedBy string) (store.ApprovalAlertsConfigRecord, error)
	DeleteApprovalAlertsConfig(ctx context.Context) error
}

func (s *Server) approvalAlertsStore() approvalAlertsConfigStore {
	if s == nil || s.store == nil {
		return nil
	}
	st, _ := s.store.(approvalAlertsConfigStore)
	return st
}

type adminApprovalAlertServerOption struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Source      string   `json:"source"` // "bundle" or "remote"
	Active      bool     `json:"active"`
	Tools       []string `json:"tools,omitempty"`
}

type adminApprovalAlertsResponse struct {
	Source           string                           `json:"source"` // "admin" or "manifest"
	Rules            []clientconfig.ApprovalAlertRule `json:"rules"`
	ManifestRules    []clientconfig.ApprovalAlertRule `json:"manifest_rules"`
	EnvGates         map[string]bool                  `json:"env_gates"`
	UpdatedAt        int64                            `json:"updated_at,omitempty"`
	UpdatedBy        string                           `json:"updated_by,omitempty"`
	AvailableServers []adminApprovalAlertServerOption `json:"available_servers"`
}

type adminApprovalAlertsPutBody struct {
	Rules []clientconfig.ApprovalAlertRule `json:"rules"`
}

type adminApprovalAlertTestBody struct {
	Rule clientconfig.ApprovalAlertRule `json:"rule"`
}

type adminApprovalAlertTestResponse struct {
	OK        bool   `json:"ok"`
	Skipped   bool   `json:"skipped,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Code      string `json:"code"`
	Detail    string `json:"detail,omitempty"`
}

// handleAdminApprovalAlerts serves /admin/approval-alerts:
//   - GET: returns effective rules, manifest defaults, env-gate status, and
//     discovered MCP servers/tools.
//   - PUT: validates and persists a workspace override of the ordered rules.
//   - DELETE: removes the workspace override, reverting to bundle defaults.
func (s *Server) handleAdminApprovalAlerts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		resp, err := s.buildAdminApprovalAlertsView(r.Context(), userFromCtx(r.Context()))
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, resp)

	case http.MethodPut:
		st := s.approvalAlertsStore()
		if st == nil {
			http.Error(w, "approval alert settings unavailable", http.StatusNotImplemented)
			return
		}
		var body adminApprovalAlertsPutBody
		if !decodeJSONBody(w, r, &body) {
			return
		}
		rules := body.Rules
		if rules == nil {
			rules = []clientconfig.ApprovalAlertRule{}
		}
		if err := s.validateAdminApprovalAlertRules(rules); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		raw, err := json.Marshal(rules)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		if _, err := st.SetApprovalAlertsConfig(r.Context(), raw, userFromCtx(r.Context())); err != nil {
			writeInternalError(w, r, err)
			return
		}
		resp, err := s.buildAdminApprovalAlertsView(r.Context(), userFromCtx(r.Context()))
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, resp)

	case http.MethodDelete:
		st := s.approvalAlertsStore()
		if st == nil {
			http.Error(w, "approval alert settings unavailable", http.StatusNotImplemented)
			return
		}
		if err := st.DeleteApprovalAlertsConfig(r.Context()); err != nil {
			writeInternalError(w, r, err)
			return
		}
		resp, err := s.buildAdminApprovalAlertsView(r.Context(), userFromCtx(r.Context()))
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, resp)

	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAdminApprovalAlertsTest serves POST /admin/approval-alerts/test:
// validates the submitted rule, renders its templates with synthetic safe
// metadata for the calling admin, and executes one live MCP call bypassing
// cooldown.
func (s *Server) handleAdminApprovalAlertsTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body adminApprovalAlertTestBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	rules := []clientconfig.ApprovalAlertRule{body.Rule}
	if err := s.validateAdminApprovalAlertRules(rules); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rule := rules[0]
	if !rule.EnvGateSatisfied(s.approvalAlertEnvLookup) {
		writeJSON(w, r, adminApprovalAlertTestResponse{
			OK:      false,
			Skipped: true,
			Code:    "env_gate_blocked",
			Detail:  strings.Join(rule.EnabledEnv, ", "),
		})
		return
	}

	caller := userFromCtx(r.Context())
	alertCtx := s.syntheticApprovalAlertContext(caller)
	renderedArgs, err := renderApprovalAlertArgs(rule.Args, alertCtx)
	if err != nil {
		logging.From(r.Context()).Warn("approval alert test: template render failed",
			"rule", safe.LogSafe(rule.Name),
			"err", safe.LogSafe(err.Error()))
		writeJSON(w, r, adminApprovalAlertTestResponse{
			OK:   false,
			Code: "template_error",
		})
		return
	}

	ruleCtx, cancel := context.WithTimeout(r.Context(), approvalAlertPerRuleTimeout)
	defer cancel()
	start := time.Now()
	egress, _ := s.browserHostEgress(false)
	sent, skipped, callErr := s.sendApprovalAlertViaMCP(ruleCtx, rule, caller, renderedArgs, egress)
	latencyMS := time.Since(start).Milliseconds()
	if callErr != nil {
		logging.From(r.Context()).Warn("approval alert test: MCP call failed",
			"rule", safe.LogSafe(rule.Name),
			"server", safe.LogSafe(rule.Server),
			"tool", safe.LogSafe(rule.Tool),
			"err", safe.LogSafe(agentcore.RedactSecrets(callErr.Error())))
		writeJSON(w, r, adminApprovalAlertTestResponse{
			OK:        false,
			LatencyMS: latencyMS,
			Code:      "call_failed",
		})
		return
	}
	if skipped || !sent {
		writeJSON(w, r, adminApprovalAlertTestResponse{
			OK:        false,
			Skipped:   true,
			LatencyMS: latencyMS,
			Code:      "skipped_inactive",
		})
		return
	}
	writeJSON(w, r, adminApprovalAlertTestResponse{
		OK:        true,
		LatencyMS: latencyMS,
		Code:      "delivered",
	})
}

func (s *Server) syntheticApprovalAlertContext(caller string) ApprovalAlertContext {
	return ApprovalAlertContext{
		UserEmail:         caller,
		OwnerEmail:        caller,
		RecipientEmail:    caller,
		Participants:      caller,
		ConversationID:    "test-approval-alert",
		ConversationTitle: "Test approval alert",
		ChatURL:           s.approvalAlertChatURL(""),
		ToolName:          "test_approval_alert",
		ToolLabel:         "test_approval_alert",
		ApprovalID:        "test-approval-alert",
		AppName:           s.approvalAlertAppName(),
	}
}

func (s *Server) validateAdminApprovalAlertRules(rules []clientconfig.ApprovalAlertRule) error {
	bundleServers := s.knownBundleApprovalAlertServers()
	if err := clientconfig.ValidateApprovalAlertRules(rules, clientconfig.ApprovalAlertValidationOptions{
		BundleServers:      bundleServers,
		CheckBundleServers: len(bundleServers) > 0,
		ResolveAuto:        false,
	}); err != nil {
		return err
	}
	// Execute every rule's templates against a synthetic context so misspelled
	// template variables (e.g. {{.RecipentEmail}}) are rejected before saving
	// instead of failing silently at runtime.
	sample := s.syntheticApprovalAlertContext("admin@example.com")
	for i := range rules {
		if _, err := renderApprovalAlertArgs(rules[i].Args, sample); err != nil {
			return approvalAlertError{msg: "approval_alerts[" + rules[i].Name + "]: " + err.Error()}
		}
	}
	return nil
}

func (s *Server) knownBundleApprovalAlertServers() map[string][]string {
	out := map[string][]string{}
	if s.clientConfig != nil {
		for i := range s.clientConfig.MCPCatalog {
			srv := &s.clientConfig.MCPCatalog[i]
			out[srv.Name] = srv.Tools
		}
		for _, meta := range s.clientConfig.ConnectorMeta() {
			if _, exists := out[meta.Name]; !exists {
				out[meta.Name] = meta.Tools
			}
		}
	}
	if s.agent != nil {
		for _, st := range s.agent.MCPCatalog() {
			if st.RemoteOverlay {
				continue
			}
			if _, exists := out[st.ServerName]; !exists {
				out[st.ServerName] = nil
			}
		}
	}
	return out
}

func (s *Server) buildAdminApprovalAlertsView(ctx context.Context, caller string) (adminApprovalAlertsResponse, error) {
	manifestRules := s.manifestApprovalAlertRules()
	resp := adminApprovalAlertsResponse{
		Source:           "manifest",
		Rules:            manifestRules,
		ManifestRules:    manifestRules,
		EnvGates:         map[string]bool{},
		AvailableServers: s.availableApprovalAlertServers(ctx, caller),
	}
	if st := s.approvalAlertsStore(); st != nil {
		rec, ok, err := st.ApprovalAlertsConfig(ctx)
		if err != nil {
			return adminApprovalAlertsResponse{}, err
		}
		if ok {
			var stored []clientconfig.ApprovalAlertRule
			if err := json.Unmarshal(rec.RulesJSON, &stored); err == nil {
				if stored == nil {
					stored = []clientconfig.ApprovalAlertRule{}
				}
				resp.Source = "admin"
				resp.Rules = stored
				resp.UpdatedAt = rec.UpdatedAt
				resp.UpdatedBy = rec.UpdatedBy
			}
		}
	}
	for i := range resp.Rules {
		r := resp.Rules[i]
		resp.EnvGates[r.Name] = r.EnvGateSatisfied(s.approvalAlertEnvLookup)
	}
	return resp, nil
}

func (s *Server) availableApprovalAlertServers(ctx context.Context, caller string) []adminApprovalAlertServerOption {
	type key struct{ source, name string }
	byKey := map[key]*adminApprovalAlertServerOption{}
	addTool := func(opt *adminApprovalAlertServerOption, toolName string) {
		toolName = strings.TrimSpace(toolName)
		if toolName == "" || slices.Contains(opt.Tools, toolName) {
			return
		}
		opt.Tools = append(opt.Tools, toolName)
	}
	ensure := func(source, name, displayName string) *adminApprovalAlertServerOption {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		k := key{source: source, name: name}
		opt := byKey[k]
		if opt == nil {
			opt = &adminApprovalAlertServerOption{
				Name:        name,
				DisplayName: strings.TrimSpace(displayName),
				Source:      source,
			}
			byKey[k] = opt
		} else if opt.DisplayName == "" && strings.TrimSpace(displayName) != "" {
			opt.DisplayName = strings.TrimSpace(displayName)
		}
		return opt
	}

	if s.clientConfig != nil {
		for _, meta := range s.clientConfig.ConnectorMeta() {
			opt := ensure(clientconfig.ApprovalAlertSourceBundle, meta.Name, meta.DisplayName)
			if opt == nil {
				continue
			}
			for _, t := range meta.Tools {
				addTool(opt, t)
			}
		}
		for i := range s.clientConfig.MCPCatalog {
			srv := &s.clientConfig.MCPCatalog[i]
			opt := ensure(clientconfig.ApprovalAlertSourceBundle, srv.Name, srv.DisplayName)
			if opt == nil {
				continue
			}
			for _, t := range srv.Tools {
				addTool(opt, t)
			}
		}
		for _, entry := range s.clientConfig.RemoteMCPCatalog {
			ensure(clientconfig.ApprovalAlertSourceRemote, entry.Name, entry.DisplayName)
		}
	}

	if s.agent != nil {
		for _, st := range s.agent.MCPCatalog() {
			if st.RemoteOverlay {
				continue
			}
			opt := ensure(clientconfig.ApprovalAlertSourceBundle, st.ServerName, "")
			if opt == nil {
				continue
			}
			opt.Active = true
			addTool(opt, st.Tool.Name)
		}
	}

	if s.remoteMCP != nil && s.remoteMCP.Enabled() && strings.TrimSpace(caller) != "" {
		if conns, err := s.remoteMCP.ConnectedServersForUser(ctx, caller); err == nil {
			for _, c := range conns {
				opt := ensure(clientconfig.ApprovalAlertSourceRemote, c.Name, "")
				if opt != nil {
					opt.Active = true
				}
			}
		}
	}

	out := make([]adminApprovalAlertServerOption, 0, len(byKey))
	for _, opt := range byKey {
		sort.Strings(opt.Tools)
		out = append(out, *opt)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Active != out[j].Active {
			return out[i].Active
		}
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Name < out[j].Name
	})
	return out
}
