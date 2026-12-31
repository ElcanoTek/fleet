// Top-level route registration + the outermost HTTP middleware for the chat
// server. Split out of server.go (#1127); the registration order and
// middleware nesting in Routes are load-bearing and documented inline.

package httpapi

import (
	"net/http"
	"strings"

	"github.com/ElcanoTek/fleet/internal/apiversion"
	"github.com/ElcanoTek/fleet/internal/httpmw"
	"github.com/ElcanoTek/fleet/internal/otelsetup"
	"github.com/ElcanoTek/fleet/internal/version"
)

// Routes returns the top-level http.Handler.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.healthz)
	// Version discovery (#321): unauthenticated, like /healthz. Also served at
	// /v1/api-info via the apiversion.Router wrapper in cmd/fleet.
	mux.HandleFunc("/api-info", apiversion.InfoHandler(version.Version()))

	// auth = a request principal naming a user (the gateway's, or one the
	// listener edge resolved). member adds the scoped-tier user-list gate.
	// The /auth/* sign-in legs stay off member so the password pre-login path
	// can answer for not-yet-known emails without leaking the user-list (see
	// membershipMiddleware), and are gateway-only (gatewayMiddleware).
	auth := s.authMiddleware
	member := s.membershipMiddleware
	// mutate adds the read-only-role gate (#237): a "viewer" account may read
	// everything it could before but is 403'd on any state-changing method. It is
	// method-aware, so it safely wraps mixed read+write handlers. It must sit
	// INSIDE member (member enriches the role mutate reads).
	mutate := s.rejectViewerWrites
	mux.Handle("/chat", auth(member(mutate(s.rateLimitMiddleware(http.HandlerFunc(s.postChat))))))
	mux.Handle("/attachments", auth(member(mutate(s.rateLimitMiddleware(http.HandlerFunc(s.postAttachments))))))
	// Skip re-sending a file this user already uploaded (attachments_reuse.go):
	// same gates and rate window as the upload it replaces.
	mux.Handle("/attachments/reuse", auth(member(mutate(s.rateLimitMiddleware(http.HandlerFunc(s.postAttachmentReuse))))))
	mux.Handle("/conversations", auth(member(mutate(http.HandlerFunc(s.listOrCreateConversations)))))
	mux.Handle("/conversations/", auth(member(mutate(http.HandlerFunc(s.conversationByID)))))
	mux.Handle("/search", auth(member(http.HandlerFunc(s.search))))
	// Projects / Spaces (#509): shared team workspaces binding instructions +
	// curated connectors + shared memory + membership (team RBAC).
	mux.Handle("/projects", auth(member(mutate(http.HandlerFunc(s.projects)))))
	mux.Handle("/projects/", auth(member(mutate(http.HandlerFunc(s.projectByID)))))
	mux.Handle("/memories", auth(member(mutate(http.HandlerFunc(s.memories)))))
	mux.Handle("/memories/", auth(member(mutate(http.HandlerFunc(s.memoryByID)))))
	mux.Handle("/memories/prefs", auth(member(mutate(http.HandlerFunc(s.handleMemoryPrefs)))))
	mux.Handle("/memories/team-chats", auth(member(mutate(http.HandlerFunc(s.handleMemoriesTeamChats)))))
	mux.Handle("/memories/proposals/dismiss", auth(member(mutate(http.HandlerFunc(s.handleDismissMemoryProposals)))))
	// The preview is a model call, so it shares /chat's per-user rate limit
	// (and the handler allows one in flight per user).
	mux.Handle("/memories/consolidate/preview", auth(member(mutate(s.rateLimitMiddleware(http.HandlerFunc(s.handleMemoryConsolidatePreview))))))
	mux.Handle("/memories/consolidate/apply", auth(member(mutate(http.HandlerFunc(s.handleMemoryConsolidateApply)))))
	// Cross-chat shared file library (docs/SHARED-FILES.md): list/download are
	// member-level (every chat can already read the files), upload/rename/
	// delete are admin-only — gated in-handler because the collection route
	// mixes both tiers. mutate still keeps viewers read-only.
	mux.Handle("/shared-files", auth(member(mutate(http.HandlerFunc(s.handleSharedFiles)))))
	mux.Handle("/shared-files/", auth(member(mutate(http.HandlerFunc(s.handleSharedFileItem)))))
	mux.Handle("/personas", auth(member(http.HandlerFunc(s.listPersonas))))
	// Bundle skill roster (#513 phase 1): name + description per skill, for the
	// composer "/" autocomplete. Read-only over the operator-owned bundle.
	mux.Handle("/skills", auth(member(http.HandlerFunc(s.listSkills))))
	mux.Handle("/skills/", auth(member(http.HandlerFunc(s.skillByName))))
	// User-authored skills (the builder, docs/SKILLS.md phase 2).
	mux.Handle("/user-skills", auth(member(mutate(http.HandlerFunc(s.userSkillsCollection)))))
	mux.Handle("/user-skills/", auth(member(mutate(http.HandlerFunc(s.userSkillByID)))))
	// User-authored personas (docs/USER-PERSONAS.md).
	mux.Handle("/user-personas", auth(member(mutate(http.HandlerFunc(s.userPersonasCollection)))))
	mux.Handle("/user-personas/", auth(member(mutate(http.HandlerFunc(s.userPersonaByID)))))
	// Dynamic model discovery (#251): the model catalog, routed through the
	// backend so the API key stays server-side and the allow-list is applied
	// before the response reaches the browser.
	mux.Handle("/api/v1/models", auth(member(http.HandlerFunc(s.handleModels))))
	mux.Handle("/mcp-servers", auth(member(http.HandlerFunc(s.listMCPServerCatalog))))
	// Patrol Launchpad (docs/PATROL-LAUNCHPAD.md): drafts a new patrol's
	// instructions from the wizard's answers. Returns a draft; persists nothing.
	// It is a model call, so it shares /chat's per-user rate limit (and the
	// handler allows one draft in flight per user).
	mux.Handle("/patrol-draft", auth(member(mutate(s.rateLimitMiddleware(http.HandlerFunc(s.handlePatrolDraft))))))
	// The Patrols hub's index: the caller's live patrols across their chats.
	mux.Handle("/patrols", auth(member(http.HandlerFunc(s.handlePatrols))))
	// Having looked is not a change to anything, so a Viewer may say so too.
	mux.Handle("/patrols/seen", auth(member(http.HandlerFunc(s.handlePatrolsSeen))))
	mux.Handle("/patrols/", auth(member(http.HandlerFunc(s.handlePatrolByID))))
	// The sidebar's "Ready" marks (docs/READY-REPLIES.md). Having looked is not
	// a change to anything, so a Viewer may say so here too.
	mux.Handle("/ready-replies", auth(member(http.HandlerFunc(s.handleReadyReplies))))
	mux.Handle("/ready-replies/seen", auth(member(http.HandlerFunc(s.handleReadyReplySeen))))
	// Trust-labeled MCP directory (#538): bundled connectors vs curated
	// third-party hosted servers, for the settings catalog UI.
	mux.Handle("/mcp-catalog", auth(member(http.HandlerFunc(s.mcpCatalog))))
	mux.Handle("/mcp/ms365-config", auth(member(mutate(http.HandlerFunc(s.handleMS365Config)))))
	// Per-user connector availability prefs (unified connector UX).
	mux.Handle("/connector-prefs", auth(member(mutate(http.HandlerFunc(s.connectorPrefs)))))
	// Per-user saved left-rail layout (internal/sidebar, migration 0202).
	mux.Handle("/sidebar", auth(member(mutate(http.HandlerFunc(s.handleSidebar)))))
	// Per-user approval alert mute preferences (migration 0220).
	mux.Handle("/approval-alert-prefs", auth(member(mutate(http.HandlerFunc(s.handleApprovalAlertPrefs)))))
	// The same for patrol alerts (docs/PATROL-ALERTS.md). A Viewer is sent
	// those about the patrols they set up before, so they may turn them off.
	mux.Handle("/patrol-alert-prefs", auth(member(http.HandlerFunc(s.handlePatrolAlertPrefs))))
	mux.Handle("/reply-alert-prefs", auth(member(http.HandlerFunc(s.handleReplyAlertPrefs))))
	mux.Handle("/approval-messengers", auth(member(http.HandlerFunc(s.handleApprovalMessengers))))
	mux.Handle("/approval-messengers/{name}", auth(member(mutate(http.HandlerFunc(s.handleApprovalMessenger)))))
	mux.Handle("/approval-messengers/{name}/code", auth(member(mutate(http.HandlerFunc(s.handleApprovalMessengerCode)))))
	// The recipients the caller chose not to be asked about (docs/EMAIL-GRANTS.md).
	mux.Handle("/email-grants", auth(member(http.HandlerFunc(s.emailGrants))))
	mux.Handle("/email-grants/", auth(member(mutate(http.HandlerFunc(s.emailGrantByID)))))
	// Per-user remote (hosted) MCP servers + OAuth (#443). The /oauth/mcp/callback
	// completion is POSTed here by the browser-facing web-tier callback route.
	mux.Handle("/remote-mcp-servers", auth(member(mutate(http.HandlerFunc(s.remoteMCPServers)))))
	mux.Handle("/remote-mcp-servers/", auth(member(mutate(http.HandlerFunc(s.remoteMCPServerByID)))))
	mux.Handle("/oauth/mcp/callback", auth(member(mutate(http.HandlerFunc(s.remoteMCPOAuthCallback)))))
	// Co-Piloted live browser sessions (local Playwright + headless Chromium).
	mux.Handle("/browser-sessions/", auth(member(mutate(http.HandlerFunc(s.handleBrowserSessions)))))
	// Browser Web Push (#292): subscribe/unsubscribe/renew manage only the
	// caller's own rows, status reads only the caller's own rows, and the VAPID
	// public key is a non-secret read. All answer 501 until the operator
	// configures VAPID keys (fleet generate-vapid-keys).
	mux.Handle("/push/subscribe", auth(member(mutate(http.HandlerFunc(s.pushSubscribe)))))
	mux.Handle("/push/unsubscribe", auth(member(mutate(http.HandlerFunc(s.pushUnsubscribe)))))
	mux.Handle("/push/renew", auth(member(mutate(http.HandlerFunc(s.pushRenew)))))
	mux.Handle("/push/status", auth(member(http.HandlerFunc(s.pushStatus))))
	mux.Handle("/push/vapid-public-key", auth(member(http.HandlerFunc(s.pushVAPIDPublicKey))))
	mux.Handle("/server-config", auth(member(http.HandlerFunc(s.serverConfig))))
	// /agent-capacity is the sidebar's live "N of M agents busy" reading of
	// the shared admission limiter: counts only, so every member may read it.
	mux.Handle("/agent-capacity", auth(member(http.HandlerFunc(s.handleAgentCapacity))))
	mux.Handle("/client-config", auth(member(http.HandlerFunc(s.clientConfigHandler))))
	// /theme.css themes the shell (incl. the pre-auth login page) from the
	// bundle palette, so it is token-gated but identity-less — see themeCSS.
	mux.Handle("/theme.css", s.tokenOnlyMiddleware(http.HandlerFunc(s.themeCSS)))
	// /brand/logo is the same trust class as /theme.css — a deployment-wide,
	// non-secret brand asset the pre-auth shell may render — so it shares the
	// token-gated, identity-less chain. 404 when the bundle declares no logo.
	mux.Handle("/brand/logo", s.tokenOnlyMiddleware(http.HandlerFunc(s.brandLogo)))
	// /brand/share-image is the bundle's og:image. Same trust class again, and
	// necessarily so: link-unfurl scrapers (Slack, iMessage, Discord, Teams) are
	// anonymous, so an og:image behind a session gate would render no preview at
	// all. 404 when the bundle declares none, and the web falls back to fleet's
	// own neutral card.
	mux.Handle("/brand/share-image", s.tokenOnlyMiddleware(http.HandlerFunc(s.brandShareImage)))
	// /brand/loading-logo is the bundle's animated "working" mark. Same chain as
	// the other brand assets; the browser gateway keeps its route behind the
	// session gate, because only the chat shows it.
	mux.Handle("/brand/loading-logo", s.tokenOnlyMiddleware(http.HandlerFunc(s.brandLoadingLogo)))
	// /brand/meta is the deployment's white-label identity (name, login copy,
	// share strings, per-mode background) for the web's SERVER-SIDE metadata.
	// Same trust class again: the login card renders pre-session and unfurl
	// scrapers are anonymous, so /client-config's member gate is unreachable
	// from those surfaces. Every field is public by construction — see
	// brand_meta.go.
	mux.Handle("/brand/meta", s.tokenOnlyMiddleware(http.HandlerFunc(s.brandMeta)))
	// Demo-mode rebranding (docs/BRANDING.md). demoModeOnly is outermost, so
	// with FLEET_DEMO_MODE off these answer 404 to everyone, as if unregistered.
	mux.Handle("/demo-branding", s.demoModeOnly(auth(member(mutate(http.HandlerFunc(s.handleDemoBranding))))))
	mux.Handle("/demo-branding/logo", s.demoModeOnly(auth(member(mutate(http.HandlerFunc(s.handleDemoBrandingLogo))))))
	// Public read-only conversation sharing (#226). Token-gated (shared secret —
	// only the trusted web tier reaches it) but IDENTITY-less, like /theme.css:
	// the share token in the path is the authorization, and the handler enforces
	// its own per-token rate limit + expiry. The web tier exposes /shared/{token}
	// to logged-out viewers.
	mux.Handle("/shared/", s.tokenOnlyMiddleware(http.HandlerFunc(s.handleSharedConversation)))
	// Inbound webhook-triggered conversations (#268). Like /shared, this is
	// registered OUTSIDE the auth(member(mutate(…))) chain because external
	// callers (GitHub, Slack, CI) cannot present a Fleet session token — the
	// per-trigger HMAC / Slack signing secret proves authenticity instead (see
	// postWebhook + docs/adr/0016). It is EXEMPT from the OpenAPI route-parity
	// test, which walks only the orchestrator chi router, not this chat mux.
	mux.Handle("/webhooks/", http.HandlerFunc(s.postWebhook))
	// The connected chat apps' signed requests (docs/SLACK-APPROVALS.md): exact
	// paths under /webhooks/, which a trigger slug (no slash) cannot name.
	// Like postWebhook they carry no session; each handler verifies the app's
	// signature first. Without a connected app they do not exist.
	s.mountMessengerRoutes(mux)
	mux.Handle("/auth/membership", auth(member(http.HandlerFunc(s.handleMembership))))
	// Self-serve identity + team (#1157): /me reports the caller's own role and
	// team; PUT /me/team creates-or-leaves a team without an admin round trip
	// (joining an existing one stays admin-gated inside store.SetOwnTeam).
	// mutate keeps a read-only viewer read-only here too.
	mux.Handle("/me", auth(member(http.HandlerFunc(s.handleMe))))
	mux.Handle("/me/team", auth(member(mutate(http.HandlerFunc(s.handleMyTeam)))))
	mux.Handle("/chat/autonomous-accept", auth(member(mutate(http.HandlerFunc(s.handleAutonomousAccept)))))
	mux.Handle("/auth/verify", s.gatewayUserMiddleware(http.HandlerFunc(s.handleAuthVerify)))
	// /auth/session-epoch is off member for the same reason as /auth/verify:
	// the web tier's mint paths call it before a session exists, and it must answer
	// for a not-yet-provisioned email without leaking the user-list.
	mux.Handle("/auth/session-epoch", s.gatewayUserMiddleware(http.HandlerFunc(s.handleSessionEpoch)))
	mux.Handle("/auth/external-session-epoch", s.gatewayUserMiddleware(http.HandlerFunc(s.handleExternalSessionEpoch)))
	mux.Handle("/auth/external-session-revoke", s.gatewayUserMiddleware(http.HandlerFunc(s.handleExternalSessionRevoke)))
	mux.Handle("/auth/external-access", s.gatewayUserMiddleware(http.HandlerFunc(s.handleExternalAccess)))
	mux.Handle("/auth/external-team-rename", s.providerEventMiddleware(http.HandlerFunc(s.handleExternalTeamRename)))
	mux.Handle("/admin/stats", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminStats)))))
	mux.Handle("/admin/decision-models", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminDecisionModels)))))
	mux.Handle("/admin/health-summary", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleHealthSummary)))))
	mux.Handle("/admin/server-stats", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleServerStats)))))
	// Storage visibility + reclaim (uploads / temp files / workspaces /
	// old unpinned chats). Read is a walk of the data trees; the cleanup
	// POST is destructive but only for cleanup-eligible rows (pinned /
	// archived / shared / project chats are never touched).
	mux.Handle("/admin/storage", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminStorage)))))
	mux.Handle("/admin/storage/cleanup", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminStorageCleanup)))))
	mux.Handle("/admin/doctor", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleDoctor)))))
	// Admin Users tab (#237): GET list / POST create on the collection;
	// PATCH role-team / DELETE / PUT …/password on the item. Admin-gated like
	// the other /admin/* endpoints; role writes also drive the ops-center seam.
	// Chat administration (ADR-0115): every user's chats and patrols, an
	// administrator's message / stop / transfer requests, notices, settings
	// changes, and the record of each. Admin-gated like the other /admin/*.
	mux.Handle("/admin/chats", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminChats)))))
	mux.Handle("/admin/chats/", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminChatItem)))))
	mux.Handle("/admin/patrols/", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminPatrolItem)))))
	mux.Handle("/admin/chat-requests/", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminChatRequest)))))
	mux.Handle("/admin/chat-actions", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminChatActions)))))
	mux.Handle("/admin/chat-overview", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminChatOverview)))))
	mux.Handle("/admin/sweep", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminSweep)))))
	mux.Handle("/admin/sweep/pause", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminSweepPause)))))
	mux.Handle("/admin/users", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminUsers)))))
	mux.Handle("/admin/users/", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminUserItem)))))
	// Team rename: relabels users.team_id + projects.team_id atomically.
	mux.Handle("/admin/teams/rename", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminTeamRename)))))
	// Migration status (#256): applied vs pending chat-DB migrations. Admin-gated
	// like the other /admin/* reads; strictly read-only (applies nothing).
	mux.Handle("/admin/migrations", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleMigrations)))))
	// Admin-managed LLM providers: CRUD is admin-gated; the names+models read
	// the model picker unions in is member-level (no secret material).
	mux.Handle("/admin/llm-providers", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminLLMProviders)))))
	mux.Handle("/admin/llm-providers/", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminLLMProviderItem)))))
	mux.Handle("/llm-provider-models", auth(member(http.HandlerFunc(s.handleLLMProviderModels))))
	// Admin-managed workspace feature settings (internal/settings): the Features
	// panel. Admin-gated like the rest of /admin/*; values are feature toggles
	// only, never secrets.
	mux.Handle("/admin/settings", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminSettings)))))
	mux.Handle("/admin/settings/", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminSettingItem)))))
	// Workspace default left-rail layout: admin-gated; applies to everyone
	// who has not saved a layout of their own.
	mux.Handle("/admin/sidebar", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminSidebar)))))
	mux.Handle("/admin/models/rollout", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminModelRollout)))))
	// Admin-managed task notification settings (internal/notifyadmin): secrets
	// are write-only + sealed at rest; the test endpoint sends one real
	// delivery attempt host-side.
	mux.Handle("/admin/notify-settings", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminNotifySettings)))))
	mux.Handle("/admin/notify-settings/test", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminNotifySettingsTest)))))
	// Admin-managed direct-MCP approval alert rules (docs/APPROVAL-ALERTS.md):
	// overrides manifest approval_alerts[] live in workspace_settings.
	mux.Handle("/admin/approval-alerts", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminApprovalAlerts)))))
	mux.Handle("/admin/approval-alerts/test", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminApprovalAlertsTest)))))
	// Guardrail probe: run the live detector over a synthetic sample.
	mux.Handle("/admin/guardrail/test", auth(member(s.adminMiddleware(http.HandlerFunc(s.handleAdminGuardrailProbe)))))
	// ipFilterMiddleware (#314) is the outermost application-layer filter: it sits
	// just inside recoverMiddleware and before bodyLimitMiddleware, so a blocked
	// client IP is dropped before any body parsing, route dispatch, or auth
	// comparison. It is a no-op (returns next unwrapped) when no allow/deny lists
	// are configured, so default behavior is unchanged. /healthz stays exempt.
	// otelsetup.Middleware (#186) wraps the routed mux so the server span sees the
	// matched route pattern; it sits inside bodyLimitMiddleware (after recover/IP
	// filter/body cap) and is a no-op-cost non-recording span when tracing is off,
	// while always setting the X-Request-Id response header.
	//
	// recoverMiddleware is applied twice. The inner one sits just inside
	// otelsetup.Middleware, so a handler panic is reported with the
	// request's request_id, trace_id and span_id; the outer one is the last
	// resort for a panic in the IP filter, the body cap or the tracing
	// middleware itself.
	return recoverMiddleware(s.ipFilterMiddleware(bodyLimitMiddleware(otelsetup.Middleware(recoverMiddleware(mux)))))
}

// maxJSONBodyBytes caps non-upload request bodies on the chat server, matching
// the orchestrator's MaxJSONBodySize (both servers boot in the same process). A
// chat message plus attachment METADATA (the bytes go through /attachments,
// which sets its own multipart cap) fits comfortably; this just removes a
// post-auth single-request OOM lever on the single-host box.
const maxJSONBodyBytes = 1 << 20 // 1 MB

func bodyLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			// /attachments has its own (larger) multipart cap; don't double-limit.
			// POST /shared-files is the shared library's upload (same multipart
			// shape, same in-handler cap) — but ONLY the POST: the collection
			// route's other methods and every /shared-files/{id} mutation are
			// small JSON and keep the 1 MB cap.
			// An approval decision (POST /conversations/{id}/approvals/{id}
			// or /approval-groups/{groupId}) can name up to 500 (5000 for a
			// group) narrowed values, so each has its own, larger cap sized
			// for what it accepts (maxApprovalBody, maxApprovalGroupBody,
			// docs/APPROVAL-NARROWING.md), applied by its handler.
			if !strings.HasPrefix(r.URL.Path, "/attachments") &&
				(r.Method != http.MethodPost || r.URL.Path != "/shared-files") &&
				// The demo logo's cap is on the file; its handler also bounds
				// the multipart body around it.
				(r.Method != http.MethodPost || r.URL.Path != "/demo-branding/logo") &&
				(r.Method != http.MethodPost || !isApprovalDecisionPath(r.URL.Path)) {
				r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// isApprovalDecisionPath reports whether path is an approval decision:
// /conversations/{id}/approvals/{approvalId} or
// /conversations/{id}/approval-groups/{groupId}, exactly (not the stop
// route below an approval, which carries no body).
func isApprovalDecisionPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/conversations/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 3 && parts[0] != "" && (parts[1] == "approvals" || parts[1] == "approval-groups") && parts[2] != ""
}

// recoverMiddleware converts a panic in a SYNCHRONOUS chat handler into a 500
// rather than letting it crash the single-host process. (The detached turn
// goroutine has its own recovery; see runTurnAsync.) It is the same
// httpmw.RecoverWith the orchestrator router's Recoverer is built from — one
// structured safe event per panic (#241), labelled with the route, never the
// value or stack — answering with the chat API's JSON error body.
var recoverMiddleware = httpmw.RecoverWith("httpapi.handler", func(w http.ResponseWriter, r *http.Request) {
	writeJSONStatus(w, r, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
})
