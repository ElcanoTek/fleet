// Admin endpoints — operator-facing observability for the 10-20 user box.
//
// Security: gated by the ADMIN_EMAILS env allowlist. An authenticated user
// whose email isn't in that list gets 403 on /admin/*. Not meant as a
// proper RBAC layer — the server is single-tenant by design.

package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// adminStats is the JSON shape the /admin page renders. Intentionally
// flat so it's easy to template on the frontend.
type adminStats struct {
	Users            []userStat                     `json:"users"`
	DailyCache       []dailyCacheStat               `json:"daily_cache,omitempty"`
	TopConversations []store.ConversationOutlierRow `json:"top_conversations,omitempty"`
	TopTasks         []TaskOutlierStat              `json:"top_tasks,omitempty"`
}

// TaskOutlierStat is one high-spend, high-token, high-iteration, or failing
// background task surfaced on /analytics.
type TaskOutlierStat struct {
	TaskID     string `json:"task_id"`
	Title      string `json:"title"`
	OwnerEmail string `json:"owner_email"`
	// OwnerDeleted marks a task whose creator id no account has now —
	// normally a deleted account's (docs/USAGE-ANALYTICS.md names the
	// import and identity-merge exceptions): its OwnerEmail is empty, and it
	// is not a task with no account.
	OwnerDeleted bool   `json:"owner_deleted,omitempty"`
	Status       string `json:"status"`
	Model        string `json:"model"`
	Recurrence   string `json:"recurrence,omitempty"`
	// Timezone is the task's own zone, the one Recurrence fires in (unless
	// the cron carries an inline CRON_TZ= prefix).
	Timezone         string  `json:"timezone,omitempty"`
	Iterations       int64   `json:"iterations"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	ErrorMessage     string  `json:"error_message,omitempty"`
}

type dailyCacheStat struct {
	Day                  string  `json:"day"`
	Turns                int64   `json:"turns"`
	CostUSD              float64 `json:"cost_usd"`
	PromptTokens         int64   `json:"prompt_tokens"`
	CachedTokens         int64   `json:"cached_tokens"`
	UncachedPromptTokens int64   `json:"uncached_prompt_tokens"`
	CacheHitRatePct      float64 `json:"cache_hit_rate_pct"`
}

type userStat struct {
	Email                    string  `json:"email"`
	ConversationCount        int     `json:"conversation_count"`
	TaskCount                int     `json:"task_count"`
	PinnedCount              int     `json:"pinned_count"`
	LastActivity             int64   `json:"last_activity"` // unix seconds
	TotalCostUSD             float64 `json:"total_cost_usd"`
	TotalTurns               int     `json:"total_turns"`
	TotalPromptTokens        int64   `json:"total_prompt_tokens"`
	TotalCachedTokens        int64   `json:"total_cached_tokens"`
	TotalCacheCreationTokens int64   `json:"total_cache_creation_tokens"`
	TotalReasoningTokens     int64   `json:"total_reasoning_tokens"`
	// UncachedPromptTokens is max(0, total_prompt_tokens - total_cached_tokens) —
	// input tokens that missed the prompt cache.
	UncachedPromptTokens int64 `json:"uncached_prompt_tokens"`
	// CacheHitRatePct is cached_tokens / prompt_tokens * 100 — the share of
	// input tokens served from the prompt cache. 0 when no prompt tokens.
	CacheHitRatePct float64 `json:"cache_hit_rate_pct"`
	// Struggle counts (docs/CHAT-ESCALATION.md): messages the classifier
	// scored as frustration with the assistant, turns a free struggle signal
	// fired on, and accepted switches to the advanced model.
	FrustratedMessages int `json:"frustrated_messages"`
	StruggleSignals    int `json:"struggle_signals"`
	AdvancedSwitches   int `json:"advanced_switches"`
}

// isAdmin returns true when the authenticated user is in the ADMIN_EMAILS
// allowlist (ignored where central Auth manages accounts). Case-insensitive. This is the out-of-band bootstrap gate: it
// works before any DB role is assigned (so the first operator can mint other
// admins) and complements — does not replace — the users.role = 'admin' path
// checked in adminMiddleware (#237).
func (s *Server) isAdmin(email string) bool {
	// Where central Auth manages accounts, Fleet Admin comes from Auth alone
	// (users.role = 'admin' through its push); an env allowlist would grant
	// what Auth may have taken away (ADR-0095).
	if s.cfg == nil || s.accountsManagedByAuth() || len(s.cfg.AdminEmails) == 0 {
		return false
	}
	needle := pgtext.EmailKey(email)
	for _, a := range s.cfg.AdminEmails {
		if a == needle {
			return true
		}
	}
	return false
}

// callerIsAdmin reports whether the request's authenticated user is an admin:
// the ADMIN_EMAILS env allowlist OR a users.role = 'admin' account (#237) —
// the two are an OR, never a downgrade of the env bootstrap. The role comes
// from the request context, so it is only set behind membershipMiddleware.
func (s *Server) callerIsAdmin(ctx context.Context) bool {
	return s.isAdmin(userFromCtx(ctx)) || roleFromCtx(ctx) == store.RoleAdmin
}

// adminMiddleware rejects non-admin users with 403. Runs after membershipMiddleware
// (which enriches the request with the DB role), so admin is granted to either
// the ADMIN_EMAILS env allowlist OR a users.role = 'admin' account (#237) — the
// two are an OR, never a downgrade of the env bootstrap.
func (s *Server) adminMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.callerIsAdmin(r.Context()) {
			http.Error(w, "forbidden — not an admin", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleAdminStats aggregates conversation + cost data per user.
// Kept as a single query-oriented endpoint so the frontend can render the
// whole table in one round trip.
func (s *Server) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	stats, err := s.store.AdminStats(r.Context())
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	users := make([]userStat, 0, len(stats))
	for _, row := range stats {
		var hitRate float64
		if row.TotalPromptTokens > 0 {
			hitRate = float64(row.TotalCachedTokens) / float64(row.TotalPromptTokens) * 100.0
		}
		uncached := max(int64(0), row.TotalPromptTokens-row.TotalCachedTokens)
		users = append(users, userStat{
			Email:                    row.Email,
			ConversationCount:        row.ConversationCount,
			TaskCount:                row.TaskCount,
			PinnedCount:              row.PinnedCount,
			LastActivity:             row.LastActivity,
			TotalCostUSD:             row.TotalCostUSD,
			TotalTurns:               row.TotalTurns,
			TotalPromptTokens:        row.TotalPromptTokens,
			TotalCachedTokens:        row.TotalCachedTokens,
			TotalCacheCreationTokens: row.TotalCacheCreationTokens,
			TotalReasoningTokens:     row.TotalReasoningTokens,
			UncachedPromptTokens:     uncached,
			CacheHitRatePct:          hitRate,
			FrustratedMessages:       row.FrustratedMessages,
			StruggleSignals:          row.StruggleSignals,
			AdvancedSwitches:         row.AdvancedSwitches,
		})
	}
	var dailyCache []dailyCacheStat
	if us, ok := s.store.(interface {
		UsageSummary(ctx context.Context, from, to time.Time, groupBy string) ([]store.UsageRow, error)
	}); ok {
		now := time.Now().UTC()
		if dayRows, err := us.UsageSummary(r.Context(), now.Add(-14*24*time.Hour), now, "day"); err == nil {
			dailyCache = make([]dailyCacheStat, 0, len(dayRows))
			for _, d := range dayRows {
				var hitRate float64
				if d.PromptTokens > 0 {
					hitRate = float64(d.CachedTokens) / float64(d.PromptTokens) * 100.0
				}
				dailyCache = append(dailyCache, dailyCacheStat{
					Day:                  d.Key,
					Turns:                d.Turns,
					CostUSD:              d.CostUSD,
					PromptTokens:         d.PromptTokens,
					CachedTokens:         d.CachedTokens,
					UncachedPromptTokens: max(int64(0), d.PromptTokens-d.CachedTokens),
					CacheHitRatePct:      hitRate,
				})
			}
		}
	}
	var topConversations []store.ConversationOutlierRow
	if tc, ok := s.store.(interface {
		TopConversations(ctx context.Context, limit int) ([]store.ConversationOutlierRow, error)
	}); ok {
		if rows, err := tc.TopConversations(r.Context(), 30); err == nil {
			topConversations = rows
		}
	}
	var topTasks []TaskOutlierStat
	if s.taskOutliers != nil {
		if rows, err := s.taskOutliers(r.Context(), 30); err == nil {
			topTasks = rows
		}
	}
	writeJSON(w, r, adminStats{
		Users:            users,
		DailyCache:       dailyCache,
		TopConversations: topConversations,
		TopTasks:         topTasks,
	})
}

// listDecisionModels is the OpenRouter decision-model listing, a seam for tests.
var listDecisionModels = agentcore.ListDecisionModels

// handleAdminDecisionModels lists OpenRouter's paid decision models for the
// escalation classifier picker (docs/CHAT-ESCALATION.md), so a new model is
// selectable the day OpenRouter lists it. The listing is public and cached
// for an hour; a failure returns an empty list with the error, and the
// picker still accepts a typed slug.
func (s *Server) handleAdminDecisionModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	models, err := listDecisionModels(r.Context())
	if err != nil {
		logging.From(r.Context()).Error("admin decision models: failed", "err", safe.LogSafe(err.Error()))
		writeJSON(w, r, map[string]any{"models": []agentcore.DecisionModel{}, "error": "could not load the decision model list from OpenRouter"})
		return
	}
	writeJSON(w, r, map[string]any{"models": models})
}

// adminUser is the JSON shape of one row in the admin Users tab (#237).
type adminUser struct {
	Email     string `json:"email"`
	Role      string `json:"role"`
	TeamID    string `json:"team_id"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// OpsScope is the account's Operations Center access for a non-admin:
	// "none" | "view" | "run" (#2049 M4). An admin has full Operations Center
	// access and reports "none" here: read OpsCenterRole.
	OpsScope string `json:"ops_scope"`
	// OpsCenterAdmin reports whether the account is an Operations Center
	// admin — since the one identity table, exactly whether role is admin.
	// Kept alongside OpsCenterRole for older clients.
	OpsCenterAdmin bool `json:"ops_center_admin"`
	// OpsCenterRole is the account's Operations Center access in its legacy
	// names: "admin" | "client" (run) | "readonly" (view) | "" (none).
	OpsCenterRole string `json:"ops_center_role"`
}

func toAdminUser(u store.User) adminUser {
	opsRole := u.LegacyOpsRole()
	return adminUser{
		Email:          u.Email,
		Role:           u.Role,
		TeamID:         u.TeamID,
		CreatedAt:      u.CreatedAt,
		UpdatedAt:      u.UpdatedAt,
		OpsScope:       u.OpsScope,
		OpsCenterAdmin: opsRole == "admin",
		OpsCenterRole:  opsRole,
	}
}

// handleAdminUsers serves the /admin/users collection (#237): GET lists every
// provisioned account with its role, team and Operations Center access (all
// one row since #2049 M4), POST creates one. Admin-gated.
func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// fallthrough to the list below
	case http.MethodPost:
		s.handleAdminUserCreate(w, r)
		return
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	out := make([]adminUser, 0, len(users))
	for _, u := range users {
		out = append(out, toAdminUser(u))
	}
	writeJSON(w, r, map[string]any{"users": out})
}

// handleAdminUserItem dispatches the /admin/users/{email}[/password] item
// routes: PATCH (role/team, #237), DELETE (remove account), and
// PUT {email}/password (reset). Admin-gated.
func (s *Server) handleAdminUserItem(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimPrefix(r.URL.Path, "/admin/users/")
	// The single sub-resource: /admin/users/{email}/password.
	if rest, ok := strings.CutSuffix(email, "/password"); ok && rest != "" && !strings.Contains(rest, "/") {
		// A password is for signing in, which such an identity cannot do.
		if _, ok := pgtext.CheckedEmail(rest); !ok {
			http.Error(w, "invalid user identity", http.StatusBadRequest)
			return
		}
		if r.Method != http.MethodPut {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleAdminUserPassword(w, r, rest)
		return
	}
	if email == "" || strings.Contains(email, "/") {
		http.Error(w, "user email required", http.StatusBadRequest)
		return
	}
	// PATCH and DELETE normalise the email (trim, lowercase) and then match
	// that exact account, so an account stored before identities were
	// checked — with a control character, or with U+017F, which is already
	// lowercase — can still be changed or removed. A character that
	// lowercasing turns into an ASCII letter (U+0130, U+212A) is refused: no
	// stored email holds one, and lowercasing it would name the ASCII account.
	if pgtext.LowercasesOntoASCII(email) {
		http.Error(w, "invalid user identity", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		if s.accountsManagedByAuth() {
			http.Error(w, errRolesTeamsInAuth, http.StatusConflict)
			return
		}
		s.handleAdminUserPatch(w, r, email)
	case http.MethodDelete:
		if s.accountsManagedByAuth() {
			http.Error(w, errDeleteInAuth, http.StatusConflict)
			return
		}
		s.handleAdminUserDelete(w, r, email)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAdminUserPatch serves PATCH /admin/users/{email} — assign a role and/or
// team to one account (#237). Admin-gated. Body (both fields optional; a nil
// field is left untouched, an empty team_id clears the team):
//
//	{ "role": "viewer", "team_id": "growth" }
//
// Role, team and Operations Center access are written to the one identity row
// in ONE transaction (store.SetUserAccess, #2049 M4): admin is full Operations
// Center access; demoting an admin with no ops_role ends it. ops_role takes
// either vocabulary: none | view | run, or none | readonly | client | admin.
// Demoting YOURSELF is refused — the same lockout guard as self-deletion.
func (s *Server) handleAdminUserPatch(w http.ResponseWriter, r *http.Request, email string) {
	var body struct {
		Role   *string `json:"role"`
		TeamID *string `json:"team_id"`
		// OpsRole sets the Operations Center access explicitly, in either
		// vocabulary (identity.ParseOpsRole). OpsScope is the new name of the
		// same field (none | view | run); when both are sent OpsScope wins.
		OpsRole  *string `json:"ops_role"`
		OpsScope *string `json:"ops_scope"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	opsGrant, ok := opsGrantFromBody(w, body.OpsRole, body.OpsScope)
	if !ok {
		return
	}
	if body.Role == nil && body.TeamID == nil && opsGrant == nil {
		http.Error(w, "nothing to update (provide role, team_id and/or ops_scope)", http.StatusBadRequest)
		return
	}
	// Self-lockout guard. It fires on an ACTUAL demotion only: the Users tab
	// PATCHes role and team together, so editing your OWN team arrives carrying
	// your unchanged role — and for an ADMIN_EMAILS bootstrap admin that role is
	// the column default "member". A blanket "self + role != admin" refusal
	// therefore made an env-admin unable to set their own team at all (#1157).
	// The write only costs you access when it clears a users.role = 'admin' that
	// is your sole grant; the env allowlist survives any column write.
	if body.Role != nil && *body.Role != store.RoleAdmin &&
		pgtext.SameEmail(email, userFromCtx(r.Context())) {
		cur, err := s.store.GetUser(r.Context(), email)
		if err != nil {
			if errors.Is(err, store.ErrUserNotFound) {
				http.Error(w, "user not found", http.StatusNotFound)
				return
			}
			writeInternalError(w, r, err)
			return
		}
		if cur.Role == store.RoleAdmin && !s.isAdmin(cur.Email) {
			http.Error(w, "refusing to demote your own account", http.StatusBadRequest)
			return
		}
	}
	var affectedConvIDs []string
	if body.TeamID != nil || body.Role != nil {
		affectedConvIDs = s.activeMultiplayerAndPendingConvIDsBestEffort(r.Context())
	}
	u, err := s.store.SetUserAccess(r.Context(), email, body.Role, body.TeamID, opsGrant)
	if err != nil {
		switch {
		case store.IsInputError(err):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, store.ErrUserNotFound):
			http.Error(w, "user not found", http.StatusNotFound)
		default:
			writeInternalError(w, r, err)
		}
		return
	}
	if body.TeamID != nil || body.Role != nil {
		s.reconcileAllMultiplayerAccess(r.Context(), affectedConvIDs...)
	}
	// A viewer decides no approval, so its approve/deny-for-this-chat
	// decisions go, with any a running call would still record, as a Central
	// Auth demotion does; any other role or team change is checked against
	// the stored state.
	if body.TeamID != nil || body.Role != nil {
		change := chatAccessChange{Accounts: []string{u.Email}}
		if u.Role == store.RoleViewer {
			change.Lost = map[string][]string{"": {u.Email}}
		}
		s.revokeChatWideDecisions(r.Context(), change)
	}
	if body.Role != nil || opsGrant != nil {
		logging.From(r.Context()).Info("admin users: set role", "email", safe.LogSafe(u.Email), "role", safe.LogSafe(u.Role), "ops_scope", safe.LogSafe(u.OpsScope), "actor", safe.LogSafe(userFromCtx(r.Context())))
	}
	writeJSON(w, r, toAdminUser(*u))
}

// opsGrantFromBody validates the request's Operations Center grant: ops_scope
// (none | view | run) wins over the legacy ops_role (none | readonly | client
// | admin, or the new names). nil when neither was sent; ok=false when it
// wrote a 400.
func opsGrantFromBody(w http.ResponseWriter, opsRole, opsScope *string) (*string, bool) {
	if opsScope != nil {
		if !identity.ValidOpsScope(*opsScope) {
			http.Error(w, "invalid ops_scope (want none|view|run)", http.StatusBadRequest)
			return nil, false
		}
		return opsScope, true
	}
	if opsRole != nil {
		if _, _, ok := identity.ParseOpsRole(*opsRole); !ok {
			http.Error(w, "invalid ops_role (want none|readonly|client|admin, or none|view|run)", http.StatusBadRequest)
			return nil, false
		}
	}
	return opsRole, true
}
