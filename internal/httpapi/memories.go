// Personal memory endpoints: GET/POST /memories and the /memories/{id} item
// routes (accept / undo / PATCH / DELETE). Split out of server.go (#1127).

package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
)

// ── /memories ─────────────────────────────────────────────────────────────

type memoryRequest struct {
	Content string `json:"content"`
	Kind    string `json:"kind"`
	// TeamChats allows the memory in the user's team's chats (ADR-0129). Left
	// out, the instance's default decides (allowInTeamChats).
	TeamChats *bool `json:"team_chats"`
}

// memoryPatchRequest is the PATCH /memories/{id} body: nil fields untouched
// (#515). valid_from/valid_to use 0 to clear the bound; retired=true is manual
// retirement (kept for audit, excluded from injection), false restores.
type memoryPatchRequest struct {
	Content   *string `json:"content"`
	Kind      *string `json:"kind"`
	Pinned    *bool   `json:"pinned"`
	Retired   *bool   `json:"retired"`
	ValidFrom *int64  `json:"valid_from"`
	ValidTo   *int64  `json:"valid_to"`
	TeamChats *bool   `json:"team_chats"`
}

// writeMemoryStoreError answers a failed memory / project store call with the
// status the failure deserves. The store distinguishes three things the old
// blanket `400 err.Error()` collapsed: the row is not there (404), the caller
// is not allowed (403 — a project member who is not its owner), and the
// caller's input was bad (400). Anything else is the store's fault and is a
// 500 — a Postgres outage used to be reported to the UI as "Bad Request", and
// the UI showed the user their own mistake.
func writeMemoryStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case writeAccountGone(w, err):
	case errors.Is(err, store.ErrMemoryNotFound), errors.Is(err, store.ErrMemoryProposalNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, store.ErrProjectNotOwner):
		http.Error(w, "only the project owner can do that", http.StatusForbidden)
	case errors.Is(err, store.ErrMemoryNotPermitted):
		http.Error(w, err.Error(), http.StatusForbidden)
	case store.IsInputError(err):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		writeInternalErrorFromHelper(w, r, err)
	}
}

// memoryView is a memory in GET /memories: the record, and what fleet makes of
// it now.
type memoryView struct {
	store.Memory
	// Expired: its validity window has ended, so it is no longer injected.
	Expired bool `json:"expired,omitempty"`
	// Injection is "always" for a memory every turn is given, "relevance" for
	// one a turn gets when it fits, and absent for one no turn gets.
	Injection string `json:"injection,omitempty"`
}

func memoryViews(memories []store.Memory, now time.Time) []memoryView {
	always, rest := memoryTiers(memories, now)
	injection := make(map[string]string, len(always)+len(rest))
	for i := range always {
		injection[always[i].ID] = "always"
	}
	for i := range rest {
		injection[rest[i].ID] = "relevance"
	}
	out := make([]memoryView, len(memories))
	for i, m := range memories {
		out[i] = memoryView{Memory: m, Expired: m.Expired(now), Injection: injection[m.ID]}
	}
	return out
}

func (s *Server) memories(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodGet:
		memories, err := s.store.ListMemories(r.Context(), user)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		out := map[string]any{
			"memories":      memoryViews(memories, time.Now()),
			"injection_cap": maxInjectedMemories,
			"team":          s.memoryTeamName(r.Context(), user),
		}
		// The chat the manager is opened from, and which memories it uses.
		if convID := strings.TrimSpace(r.URL.Query().Get("conversation_id")); convID != "" {
			if chat := s.chatMemoryUse(r.Context(), user, convID); chat != nil {
				out["chat"] = chat
			}
		}
		writeJSON(w, r, out)
	case http.MethodPost:
		var req memoryRequest
		if !decodeJSONBody(w, r, &req) {
			return
		}
		memory, err := s.store.CreateMemory(r.Context(), user, req.Content, "manual", req.Kind, s.allowInTeamChats(r.Context(), user, req.TeamChats))
		if err != nil {
			writeMemoryStoreError(w, r, err)
			return
		}
		writeJSON(w, r, memory)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) memoryByID(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/memories/"), "/")
	if rest == "" {
		http.Error(w, "memory id required", http.StatusBadRequest)
		return
	}
	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	sub := ""
	if len(parts) == 2 {
		sub = parts[1]
	}
	if sub == "accept" && r.Method == http.MethodPost {
		// Destination (Item D1): an optional {"project_id": ...} accepts the
		// proposal into that project's TEAM LEARNINGS instead of the caller's
		// personal memory — the choice the approval card now shows before the
		// user saves, rather than defaulting silently. Membership is
		// re-checked here; the body is optional, so a client that never sends
		// one keeps the personal behavior byte for byte.
		var dest struct {
			ProjectID string `json:"project_id"`
			// TeamChats allows the accepted personal memory in team chats.
			// Left out, the instance's default decides, not what the card
			// suggested: that is not an answer.
			TeamChats *bool `json:"team_chats"`
		}
		// A MALFORMED body is refused, not ignored. Swallowing the error fell
		// through to the personal-memory accept and answered 200 — so a client
		// that meant "save this to the team" was told it succeeded while the
		// memory went somewhere else. An empty body (the personal path) is
		// legitimate and is not an error.
		if !decodeOptionalJSONBody(w, r, &dest) {
			return
		}
		if projectID := strings.TrimSpace(dest.ProjectID); projectID != "" {
			p := s.projectForMember(w, r, user, projectID)
			if p == nil {
				return
			}
			memory, err := s.store.AcceptMemoryProposalIntoProject(r.Context(), user, id, p.ID)
			if err != nil {
				writeMemoryStoreError(w, r, err)
				return
			}
			writeJSON(w, r, map[string]any{"memory": memory, "supersede": store.SupersedeNone, "project_id": p.ID})
			return
		}
		memory, supersede, err := s.store.AcceptMemoryProposal(r.Context(), user, id, s.allowInTeamChats(r.Context(), user, dest.TeamChats))
		if err != nil {
			writeMemoryStoreError(w, r, err)
			return
		}
		// The envelope (vs the bare memory) carries the #515 stage-2 outcome:
		// what happened to the older fact this proposal claimed to replace
		// ("retired", or the guard that kept it — pinned/changed/missing/…).
		writeJSON(w, r, map[string]any{"memory": memory, "supersede": supersede})
		return
	}
	if sub == "undo" && r.Method == http.MethodPost {
		if err := s.store.UndoAutoMemory(r.Context(), user, id); err != nil {
			writeMemoryStoreError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		var req memoryPatchRequest
		if !decodeJSONBody(w, r, &req) {
			return
		}
		memory, err := s.store.UpdateMemory(r.Context(), user, id, store.MemoryPatch{
			Content:   req.Content,
			Kind:      req.Kind,
			Pinned:    req.Pinned,
			Retired:   req.Retired,
			ValidFrom: req.ValidFrom,
			ValidTo:   req.ValidTo,
			TeamChats: req.TeamChats,
		})
		if err != nil {
			writeMemoryStoreError(w, r, err)
			return
		}
		writeJSON(w, r, memory)
	case http.MethodDelete:
		if err := s.store.DeleteMemory(r.Context(), user, id); err != nil {
			writeMemoryStoreError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// memoryContents renders the memories one turn is given (selectMemories) as
// bullets, with a lightweight annotation carrying the kind (when not a plain
// fact) and the user-declared validity window so the model can weigh
// time-scoped facts. query is what the turn is about; "" means the newest.
func memoryContents(memories []store.Memory, query string) []string {
	return memoryContentsCapped(memories, query, 0)
}

// memoryContentsCapped is memoryContents with each memory's CONTENT cut to
// maxContentRunes (0 = no cut) before its annotation is appended, so a long
// memory keeps its kind and validity window. The Patrol Launchpad's drafter
// uses it to bound its prompt without making a dated fact look timeless.
func memoryContentsCapped(memories []store.Memory, query string, maxContentRunes int) []string {
	selected := selectMemories(memories, query, time.Now())
	out := make([]string, 0, len(selected))
	for i := range selected {
		content := strings.TrimSpace(selected[i].Content)
		if maxContentRunes > 0 {
			if r := []rune(content); len(r) > maxContentRunes {
				content = strings.TrimSpace(string(r[:maxContentRunes])) + "…"
			}
		}
		if note := memoryAnnotation(&selected[i]); note != "" {
			content += " (" + note + ")"
		}
		out = append(out, content)
	}
	return out
}

// memoryAnnotation builds the parenthetical suffix for one injected memory.
// Kept deliberately lean — most memories are plain facts and get NO suffix,
// so the 50-bullet prompt doesn't pay a per-line token tax.
func memoryAnnotation(m *store.Memory) string {
	var parts []string
	if m.Kind != "" && m.Kind != "fact" {
		parts = append(parts, m.Kind)
	}
	if validity := memoryValidity(m); validity != "" {
		parts = append(parts, validity)
	}
	return strings.Join(parts, ", ")
}

// memoryValidity is a memory's validity window in words, "" when open-ended.
func memoryValidity(m *store.Memory) string {
	var parts []string
	if m.ValidFrom != nil {
		parts = append(parts, "true since "+time.Unix(*m.ValidFrom, 0).UTC().Format("2006-01-02"))
	}
	if m.ValidTo != nil {
		parts = append(parts, "until "+time.Unix(*m.ValidTo, 0).UTC().Format("2006-01-02"))
	}
	return strings.Join(parts, ", ")
}
