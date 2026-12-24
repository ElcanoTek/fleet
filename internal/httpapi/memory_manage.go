// Memory settings and bulk actions: GET/PUT /memories/prefs,
// POST /memories/proposals/dismiss, POST /memories/team-chats and POST /memories/consolidate/{preview,apply}
// (docs/MEMORY.md). The one-memory routes are in memories.go.

package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

const (
	// maxBulkMemoryIDs bounds the memories one bulk request may name.
	maxBulkMemoryIDs = 200
	// maxConsolidateMemories is how many memories one preview reads.
	maxConsolidateMemories = 200
	// maxConsolidateActions bounds one apply; a preview offers no more.
	maxConsolidateActions = 30
	// memoryBulkMaxBody holds 200 ids with their hashes and 30 merged texts.
	memoryBulkMaxBody = 1 << 20
	// memoryPreviewRunes is how much of a memory a consolidation action quotes.
	memoryPreviewRunes = 300
)

// decodeBulkBody is decodeJSONBody for a bounded body.
func decodeBulkBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, memoryBulkMaxBody)
	if !decodeJSONBody(w, r, dst) {
		return false
	}
	// Drain what follows the JSON value so it cannot sit unread.
	_, _ = io.Copy(io.Discard, r.Body)
	return true
}

// handleMemoryPrefs serves GET and PUT /memories/prefs. A setting the PUT body
// leaves out keeps its value.
func (s *Server) handleMemoryPrefs(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodGet:
		prefs, err := s.store.GetUserMemoryPrefs(r.Context(), user)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		writeJSON(w, r, prefs)
	case http.MethodPut:
		var req struct {
			AutoSuggest         *bool `json:"auto_suggest"`
			AutoSavePreferences *bool `json:"auto_save_preferences"`
		}
		if !decodeBulkBody(w, r, &req) {
			return
		}
		prefs, err := s.store.SetUserMemoryPrefs(r.Context(), user, store.UserMemoryPrefsPatch{
			AutoSuggest: req.AutoSuggest, AutoSavePreferences: req.AutoSavePreferences,
		})
		if err != nil {
			writeMemoryStoreError(w, r, err)
			return
		}
		writeJSON(w, r, prefs)
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleDismissMemoryProposals serves POST /memories/proposals/dismiss: "Don't
// save" for many proposals at once.
func (s *Server) handleDismissMemoryProposals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeBulkBody(w, r, &req) {
		return
	}
	if len(req.IDs) > maxBulkMemoryIDs {
		http.Error(w, fmt.Sprintf("at most %d items", maxBulkMemoryIDs), http.StatusBadRequest)
		return
	}
	n, err := s.store.DismissMemoryProposals(r.Context(), userFromCtx(r.Context()), req.IDs)
	if err != nil {
		writeMemoryStoreError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"dismissed": n})
}

// handleMemoriesTeamChats serves POST /memories/team-chats: allow many saved
// memories in the user's team's chats, or stop allowing them (ADR-0129). The
// memories are named, never "all": the user allows what they were shown.
func (s *Server) handleMemoriesTeamChats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		IDs       []string `json:"ids"`
		TeamChats *bool    `json:"team_chats"`
	}
	if !decodeBulkBody(w, r, &req) {
		return
	}
	if req.TeamChats == nil {
		http.Error(w, "team_chats is required", http.StatusBadRequest)
		return
	}
	if len(req.IDs) > maxBulkMemoryIDs {
		http.Error(w, fmt.Sprintf("at most %d items", maxBulkMemoryIDs), http.StatusBadRequest)
		return
	}
	n, err := s.store.SetMemoriesTeamChats(r.Context(), userFromCtx(r.Context()), req.IDs, *req.TeamChats)
	if err != nil {
		writeMemoryStoreError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"updated": n})
}

// consolidationAction is one change of a clean-up, as the preview offers it
// and as apply takes it back.
type consolidationAction struct {
	Type string `json:"type"`
	// TargetID is the memory to retire or pin, SourceIDs those to merge.
	TargetID      string   `json:"target_id,omitempty"`
	SourceIDs     []string `json:"source_ids,omitempty"`
	MergedContent string   `json:"merged_content,omitempty"`
	MergedKind    string   `json:"merged_kind,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	// ContentHashes is store.MemoryContentHash of each memory named, by id.
	// Apply skips an action whose memory no longer matches: the user reviewed
	// another text.
	ContentHashes map[string]string `json:"content_hashes"`
	// Previews is the start of each memory's text, by id. Apply ignores it.
	Previews map[string]string `json:"previews,omitempty"`
}

// handleMemoryConsolidatePreview serves POST /memories/consolidate/preview: one
// model call that proposes a tidier list. It changes nothing.
func (s *Server) handleMemoryConsolidatePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user := userFromCtx(r.Context())
	all, err := s.store.ListMemories(r.Context(), user)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	saved := make([]store.Memory, 0, len(all))
	for i := range all {
		if all[i].Source != "proposed" && !all[i].Retired() {
			saved = append(saved, all[i])
		}
	}
	total := len(saved)
	saved = saved[:min(total, maxConsolidateMemories)]
	actions := []consolidationAction{}
	if len(saved) > 0 {
		if _, busy := s.memoryConsolidateInFlight.LoadOrStore(user, struct{}{}); busy {
			http.Error(w, "a memory clean-up is already being prepared; wait for it to finish", http.StatusTooManyRequests)
			return
		}
		defer s.memoryConsolidateInFlight.Delete(user)
		suggested, err := s.agent.SuggestMemoryConsolidation(r.Context(), consolidationInput(saved, time.Now()))
		if err != nil {
			logging.From(r.Context()).Warn("memory consolidation preview failed", "user", safe.LogSafe(user), "err", err)
			http.Error(w, "the assistant could not review your memories; try again", http.StatusBadGateway)
			return
		}
		for _, a := range suggested {
			actions = append(actions, newConsolidationAction(a, saved))
		}
	}
	// reviewed < total tells the user the oldest memories were not looked at.
	writeJSON(w, r, map[string]any{"actions": actions, "reviewed": len(saved), "total": total})
}

func consolidationInput(memories []store.Memory, now time.Time) []agent.ConsolidationMemory {
	in := make([]agent.ConsolidationMemory, len(memories))
	for i := range memories {
		m := &memories[i]
		in[i] = agent.ConsolidationMemory{
			Content: m.Content, Kind: m.Kind, Pinned: m.Pinned, Expired: m.Expired(now),
			SavedAt: time.Unix(m.LearnedAt, 0), Validity: memoryValidity(m),
		}
	}
	return in
}

// newConsolidationAction resolves a suggestion's positions to ids at once: a
// position means nothing once the list has changed.
func newConsolidationAction(a agent.ConsolidationAction, memories []store.Memory) consolidationAction {
	out := consolidationAction{
		Type: a.Type, MergedContent: a.MergedContent, MergedKind: a.MergedKind, Reason: a.Reason,
		ContentHashes: map[string]string{}, Previews: map[string]string{},
	}
	for _, i := range a.Memories {
		m := &memories[i]
		out.ContentHashes[m.ID] = store.MemoryConsolidationSnapshotHash(m)
		out.Previews[m.ID] = excerpt(m.Content, memoryPreviewRunes)
		if a.Type == store.ConsolidateMerge {
			out.SourceIDs = append(out.SourceIDs, m.ID)
		} else {
			out.TargetID = m.ID
		}
	}
	return out
}

// handleMemoryConsolidateApply serves POST /memories/consolidate/apply with the
// actions the user kept. The store checks each again (ApplyMemoryConsolidation).
func (s *Server) handleMemoryConsolidateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Actions []consolidationAction `json:"actions"`
	}
	if !decodeBulkBody(w, r, &req) {
		return
	}
	if len(req.Actions) > maxConsolidateActions {
		http.Error(w, fmt.Sprintf("at most %d items", maxConsolidateActions), http.StatusBadRequest)
		return
	}
	named := 0
	actions := make([]store.MemoryConsolidationAction, len(req.Actions))
	for i, a := range req.Actions {
		ids := a.SourceIDs
		switch a.Type {
		case store.ConsolidateMerge:
		case store.ConsolidateRetire, store.ConsolidatePin:
			ids = []string{a.TargetID}
		default:
			http.Error(w, "unknown memory clean-up action", http.StatusBadRequest)
			return
		}
		named += len(ids)
		actions[i] = store.MemoryConsolidationAction{
			Type: a.Type, IDs: ids, Hashes: a.ContentHashes, MergedContent: a.MergedContent, MergedKind: a.MergedKind,
		}
	}
	if named > maxBulkMemoryIDs {
		http.Error(w, fmt.Sprintf("at most %d items", maxBulkMemoryIDs), http.StatusBadRequest)
		return
	}
	res, err := s.store.ApplyMemoryConsolidation(r.Context(), userFromCtx(r.Context()), actions)
	if err != nil {
		writeMemoryStoreError(w, r, err)
		return
	}
	writeJSON(w, r, res)
}
