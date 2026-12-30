// Read-only deployment-config endpoints: /personas, /server-config and
// /client-config — the small "what does this server expose" payloads the web
// shell reads at startup. Split out of server.go (#1127).

package httpapi

import (
	"net/http"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/store"
)

// ── /personas ──────────────────────────────────────────────────────────────

type personasResponse struct {
	Personas []string `json:"personas"`
	Default  string   `json:"default"`
	// UserPersonas are the caller's own ACTIVE personas (docs/USER-PERSONAS.md),
	// selected by their Ref ("user:<name>"). Proposals are not listed: they
	// cannot run until approved.
	UserPersonas []userPersonaSummary `json:"user_personas"`
}

// serverConfigResponse is the small "what does this server expose" payload
// the frontend reads at startup to decide which capability-gated UI to
// render. Currently just the lockdown affordance — extend if more
// operator-toggled UI surfaces appear.
//
//   - LockdownAvailable: lockdown UI should be shown (sandbox image is
//     configured).
//   - LockdownOnly: lockdown is enforced for every chat — frontend
//     hides the regular "+" button and always shows the badge.
//   - LockdownAllowedModels: the effective slug allow-list (the operator's
//     list, else the live model tiers — config.LockdownModels), used by the
//     model picker filter; its first entry is the lockdown default.
type serverConfigResponse struct {
	LockdownAvailable     bool     `json:"lockdown_available"`
	LockdownOnly          bool     `json:"lockdown_only"`
	LockdownAllowedModels []string `json:"lockdown_allowed_models"`
	// UploadMaxBytes: per-file /attachments cap. The composer uses it to
	// reject oversize files client-side instead of discovering the limit
	// after a full upload round-trip ends in a 413.
	UploadMaxBytes int64 `json:"upload_max_bytes"`
	// TeamChatsSharedByDefault: when enabled on this Fleet instance,
	// non-lockdown chats created by team members automatically start shared
	// with their team and unfiled chats can be shared directly with the team.
	TeamChatsSharedByDefault bool `json:"team_chats_shared_by_default"`
	// ConversationTTLDays: how many days of inactivity before a temporary
	// chat is deleted (CONVERSATION_TTL_DAYS), so the rail quotes this
	// deployment's period instead of the default.
	ConversationTTLDays int `json:"conversation_ttl_days"`
	// ConversationExpiryWarningDays: how many days before that deletion the
	// interface starts flagging the chat (0 = no warning). Already held below
	// the period above, so a client can use it as is.
	ConversationExpiryWarningDays int `json:"conversation_expiry_warning_days"`
	// ConversationUnpinnedCap: the most temporary chats one person keeps
	// (CONVERSATION_UNPINNED_CAP); past it the least recently active go
	// first. Sent so the rail can say so before it happens.
	ConversationUnpinnedCap int  `json:"conversation_unpinned_cap"`
	AutonomousAccepted      bool `json:"autonomous_accepted"`
	AutonomousPolicyVersion int  `json:"autonomous_policy_version"`
	// ApprovalMessengers: the reader has linked a chat app
	// (docs/SLACK-APPROVALS.md), so a card on their screen can be answered
	// outside every browser, and an open chat that shows one checks for that.
	// Omitted otherwise.
	ApprovalMessengers bool `json:"approval_messengers,omitempty"`
}

func (s *Server) serverConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	accepted := s.hasAcceptedAutonomous(r.Context(), userFromCtx(r.Context()))
	resp := serverConfigResponse{
		LockdownAvailable:             s.cfg.LockdownAvailable(),
		LockdownOnly:                  s.cfg.LockdownOnly,
		UploadMaxBytes:                s.cfg.UploadMaxBytes,
		TeamChatsSharedByDefault:      s.cfg.LiveTeamChatsSharedByDefault(),
		ConversationTTLDays:           s.cfg.ConversationTTL,
		ConversationExpiryWarningDays: s.cfg.ExpiryWarningDays(),
		ConversationUnpinnedCap:       s.cfg.UnpinnedCap,
		AutonomousAccepted:            accepted,
		AutonomousPolicyVersion:       store.CurrentAutonomousPolicyVersion,
	}
	resp.ApprovalMessengers = s.linkedToMessenger(r.Context(), userFromCtx(r.Context()))
	if resp.LockdownAvailable {
		resp.LockdownAllowedModels = append(resp.LockdownAllowedModels, s.cfg.LockdownModels()...)
	}
	writeJSON(w, r, resp)
}

// ── /client-config ──────────────────────────────────────────────────────────

// clientConfigResponse is the white-label surface the web renders: branding
// strings + the chat empty-state catalog. Sourced from the loaded client
// bundle's manifest; neutral generic defaults when no bundle is wired.
type clientConfigResponse struct {
	Branding      clientConfigBranding       `json:"branding"`
	EmptyState    clientConfigEmptyState     `json:"empty_state"`
	Localizations clientconfig.Localizations `json:"localizations,omitempty"`
	// Models carries the workspace's effective model tiers (#1187) — the slug a
	// new conversation starts on and the escalation target — resolved from the
	// live agentcore holders the admin settings apply into. The web reads this
	// on every shell mount, which is what makes the admin setting live without
	// a rebuild: the compiled-in web constants remain only its fallback.
	Models                   clientConfigModels `json:"models"`
	TeamChatsSharedByDefault bool               `json:"team_chats_shared_by_default"`
	// DemoMode shows Settings → Branding (FLEET_DEMO_MODE). Omitted when off.
	DemoMode bool `json:"demo_mode,omitempty"`
}

type clientConfigModels struct {
	DefaultModel  string `json:"default_model"`
	AdvancedModel string `json:"advanced_model"`
	// TaskModel is the live task tier (agentcore.CurrentTaskModel): what the
	// Operations Center create form pre-fills as a new task's primary model.
	// Never empty — with no override it is the advanced tier.
	TaskModel string `json:"task_model"`
	// TaskFallbackModel is the scheduler's explicit fallback model override
	// (FLEET_TASK_FALLBACK_MODEL) when the operator set one, so the Operations
	// Center's create form pre-fills that override. Omitted when unset; the web
	// then follows AdvancedModel (the workspace's live fallback tier).
	TaskFallbackModel string `json:"task_fallback_model,omitempty"`
	// Pinned are the operator's extra picker rows (FLEET_PINNED_MODELS): slugs
	// the chat and task pickers list under the recommended tiers, with an
	// optional display label and tag pill. Omitted when none are configured,
	// so an older web build sees exactly the payload it saw before.
	Pinned []config.PinnedModel `json:"pinned,omitempty"`
}

type clientConfigBranding struct {
	AppName          string `json:"app_name"`
	LoginTitle       string `json:"login_title"`
	LoginTagline     string `json:"login_tagline"`
	ShareTitle       string `json:"share_title"`
	ShareDescription string `json:"share_description"`
	// LogoURL is the web path the shell renders as the brand mark, or "" when
	// the bundle declares no logo (the web then uses fleet's own). A URL rather
	// than the manifest's bundle-relative path: the browser cannot read the
	// bundle, and the web is a separate process, so the only thing it can act on
	// is the proxied route. Omitted from JSON when empty so an older web build
	// sees exactly what it saw before.
	LogoURL string `json:"logo_url,omitempty"`
	// LoadingLogoURL is the web path of the bundle's animated loading logo
	// (branding.loading_logo), omitted when it declares none; the web then
	// animates the mark above, or fleet's own.
	LoadingLogoURL string `json:"loading_logo_url,omitempty"`
	// SpinnerStyle and ThemeRevision come only from a demo rebrand
	// (demo_branding.go): the animation around the mark, and a counter that
	// tells an open page to fetch the palette again.
	SpinnerStyle  string `json:"spinner_style,omitempty"`
	ThemeRevision int64  `json:"theme_revision,omitempty"`
	// Support carries the bundle's optional support contact button and dialog
	// copy. Omitted when the bundle declares no branding.support block.
	Support *clientconfig.SupportContact `json:"support,omitempty"`
}

// brandLogoWebPath is the web-tier-proxied path the browser fetches the bundle mark
// from. It intentionally mirrors /api/theme: one public proxy per brand asset,
// so the login shell can render both before a session exists.
const brandLogoWebPath = "/api/brand/logo"

// brandLoadingLogoWebPath is the same for branding.loading_logo. Unlike the
// mark it needs a session: only the signed-in chat renders it.
const brandLoadingLogoWebPath = "/api/brand/loading-logo"

type clientConfigEmptyState struct {
	Cards         []map[string]any `json:"cards"`
	ProtocolPills []map[string]any `json:"protocol_pills"`
}

func (s *Server) clientConfigHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// No-bundle fallback branding flows through the SAME source of truth a sparse
	// manifest uses (clientconfig.applyBrandingDefaults), so the no-bundle and
	// sparse-bundle UIs cannot drift.
	d := clientconfig.DefaultBranding()
	resp := clientConfigResponse{
		Branding: clientConfigBranding{
			AppName:          d.AppName,
			LoginTitle:       d.LoginTitle,
			LoginTagline:     d.LoginTagline,
			ShareTitle:       d.ShareTitle,
			ShareDescription: d.ShareDescription,
		},
		EmptyState: clientConfigEmptyState{
			Cards:         []map[string]any{},
			ProtocolPills: []map[string]any{},
		},
		Models: clientConfigModels{
			DefaultModel:  agentcore.CurrentDefaultModel(),
			AdvancedModel: agentcore.CurrentAdvancedModel(),
			TaskModel:     agentcore.CurrentTaskModel(),
		},
	}
	if s.cfg != nil {
		resp.Models.TaskFallbackModel = strings.TrimSpace(s.cfg.TaskFallbackModel)
		resp.Models.Pinned = s.cfg.PinnedModels
		resp.TeamChatsSharedByDefault = s.cfg.LiveTeamChatsSharedByDefault()
	}
	if s.clientConfig != nil {
		b := s.clientConfig
		resp.Localizations = b.Localizations
		resp.Branding = clientConfigBranding{
			AppName:          b.Branding.AppName,
			LoginTitle:       b.Branding.LoginTitle,
			LoginTagline:     b.Branding.LoginTagline,
			ShareTitle:       b.Branding.ShareTitle,
			ShareDescription: b.Branding.ShareDescription,
		}
		// Advertise the logo only when a file actually backed it at load, so the
		// web never renders an <img> at a route that 404s.
		if b.BrandLogoPath != "" {
			resp.Branding.LogoURL = brandLogoWebPath
		}
		if b.BrandLoadingLogoPath != "" {
			resp.Branding.LoadingLogoURL = brandLoadingLogoWebPath
		}
		if b.Branding.Support != nil {
			sc := *b.Branding.Support
			resp.Branding.Support = &sc
		}
		if len(b.EmptyState.Cards) > 0 {
			resp.EmptyState.Cards = b.EmptyState.Cards
		}
		if len(b.EmptyState.ProtocolPills) > 0 {
			resp.EmptyState.ProtocolPills = b.EmptyState.ProtocolPills
		}
	}
	s.applyDemoClientConfig(&resp)
	writeJSON(w, r, resp)
}

func (s *Server) listPersonas(w http.ResponseWriter, r *http.Request) {
	// Read-only route: the mux registers the bare path, so the method check
	// lives here (as in listSkills) — without it a POST/PUT/DELETE answered 200.
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	names, err := s.agent.ListPersonas()
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	// The caller's own personas are a nice-to-have on this roster: a failed
	// read lists the bundle personas alone rather than failing the picker,
	// leaving user_personas nil so the client knows the personal roster was
	// unavailable rather than empty.
	var userPersonas []userPersonaSummary
	if list, err := s.store.ListUserPersonas(r.Context(), userFromCtx(r.Context())); err == nil {
		userPersonas = activeUserPersonaSummaries(list)
	} else {
		logging.From(r.Context()).Error("list user personas failed", "err", err)
	}
	writeJSON(w, r, personasResponse{
		Personas:     names,
		Default:      s.cfg.PersonaDefault,
		UserPersonas: userPersonas,
	})
}
