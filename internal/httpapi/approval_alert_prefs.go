// Per-user approval alert preferences (Settings → General): lets any member
// mute all approval alerts or mute individual workspace rules for themselves
// without affecting other people.

package httpapi

import (
	"context"
	"net/http"

	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/store"
)

type userApprovalAlertPrefsStore interface {
	GetUserApprovalAlertPrefs(ctx context.Context, userEmail string) (store.UserApprovalAlertPrefs, error)
	SetUserApprovalAlertPrefs(ctx context.Context, userEmail string, muted bool, mutedRules []string) (store.UserApprovalAlertPrefs, error)
}

func (s *Server) userApprovalAlertPrefsStore() userApprovalAlertPrefsStore {
	if s == nil || s.store == nil {
		return nil
	}
	st, _ := s.store.(userApprovalAlertPrefsStore)
	return st
}

// userApprovalAlertRuleSummary is the safe, template-free projection of an
// active workspace rule shown to members in Settings → General so they can
// opt out of noisy channels (e.g. shared Slack or email) individually.
type userApprovalAlertRuleSummary struct {
	Name     string `json:"name"`
	Server   string `json:"server"`
	Source   string `json:"source"`
	Audience string `json:"audience"`
}

type userApprovalAlertPrefsResponse struct {
	Muted      bool                           `json:"muted"`
	MutedRules []string                       `json:"muted_rules"`
	Rules      []userApprovalAlertRuleSummary `json:"rules"`
}

type userApprovalAlertPrefsPutBody struct {
	Muted      bool     `json:"muted"`
	MutedRules []string `json:"muted_rules"`
}

// handleApprovalAlertPrefs serves GET and PUT /approval-alert-prefs for the
// authenticated member.
func (s *Server) handleApprovalAlertPrefs(w http.ResponseWriter, r *http.Request) {
	st := s.userApprovalAlertPrefsStore()
	if st == nil {
		http.Error(w, "approval alert preferences unavailable", http.StatusNotImplemented)
		return
	}
	email := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodGet:
		prefs, err := st.GetUserApprovalAlertPrefs(r.Context(), email)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, s.buildUserApprovalAlertPrefsResponse(r.Context(), prefs))

	case http.MethodPut:
		var body userApprovalAlertPrefsPutBody
		if !decodeJSONBody(w, r, &body) {
			return
		}
		prefs, err := st.SetUserApprovalAlertPrefs(r.Context(), email, body.Muted, body.MutedRules)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, s.buildUserApprovalAlertPrefsResponse(r.Context(), prefs))

	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) buildUserApprovalAlertPrefsResponse(ctx context.Context, prefs store.UserApprovalAlertPrefs) userApprovalAlertPrefsResponse {
	rules := s.effectiveApprovalAlertRulesForDispatch(ctx)
	summaries := make([]userApprovalAlertRuleSummary, 0, len(rules))
	for i := range rules {
		r := rules[i]
		if !r.IsEnabled() || !r.EnvGateSatisfied(s.approvalAlertEnvLookup) {
			continue
		}
		src := r.EffectiveSource()
		if src == clientconfig.ApprovalAlertSourceAuto {
			if s.bundleDeclaresMCPServer(r.Server) {
				src = clientconfig.ApprovalAlertSourceBundle
			} else {
				src = clientconfig.ApprovalAlertSourceRemote
			}
		}
		summaries = append(summaries, userApprovalAlertRuleSummary{
			Name:     r.Name,
			Server:   r.Server,
			Source:   src,
			Audience: r.EffectiveAudience(),
		})
	}
	mutedRules := prefs.MutedRules
	if mutedRules == nil {
		mutedRules = []string{}
	}
	return userApprovalAlertPrefsResponse{
		Muted:      prefs.Muted,
		MutedRules: mutedRules,
		Rules:      summaries,
	}
}
