package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/ElcanoTek/fleet/internal/store"
)

type adminSweepStore interface {
	AdminSweepDeadWork(ctx context.Context, opts store.SweepOptions) (store.SweepReport, error)
	AdminSweepPause(ctx context.Context, a store.AdminActor, req store.AdminSweepPauseRequest) (store.AdminSweepPauseResult, error)
}

func (s *Server) adminSweep() (adminSweepStore, bool) {
	st, ok := s.store.(adminSweepStore)
	return st, ok
}

// handleAdminSweep serves GET /admin/sweep: scans active chat patrols and
// recurring scheduled tasks for failing, stalled, duplicate, or high-burn
// unattended work. Strictly read-only.
func (s *Server) handleAdminSweep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, ok := s.adminSweep()
	if !ok {
		http.Error(w, "dead-task sweep is not available", http.StatusNotImplemented)
		return
	}
	q := r.URL.Query()
	days, _ := strconv.Atoi(q.Get("days"))
	minBad, _ := strconv.Atoi(q.Get("min_bad_runs"))
	idleHuman, _ := strconv.Atoi(q.Get("idle_human_days"))
	highSpend, _ := strconv.ParseFloat(q.Get("high_spend_usd"), 64)
	kind := strings.ToLower(strings.TrimSpace(q.Get("kind")))
	if kind != "" && kind != store.SweepKindPatrol && kind != store.SweepKindTask {
		http.Error(w, "kind must be patrol or task", http.StatusBadRequest)
		return
	}
	includeHealthy := q.Get("include_healthy") == "1" || q.Get("include_healthy") == "true"

	rep, err := st.AdminSweepDeadWork(r.Context(), store.SweepOptions{
		LookbackDays:   days,
		HighSpendUSD:   highSpend,
		MinBadRuns:     minBad,
		IdleHumanDays:  idleHuman,
		IncludeHealthy: includeHealthy,
		Kind:           kind,
		Owner:          q.Get("owner"),
	})
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, rep)
}

// handleAdminSweepPause serves POST /admin/sweep/pause: politely pauses one or
// more patrols and/or recurring tasks, optionally pinning a credits/usage-limits
// note on each paused patrol's chat.
func (s *Server) handleAdminSweepPause(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, ok := s.adminSweep()
	if !ok {
		http.Error(w, "dead-task sweep is not available", http.StatusNotImplemented)
		return
	}
	var body struct {
		Items               []store.SweepPauseItem `json:"items"`
		Reason              string                 `json:"reason"`
		PinNote             *bool                  `json:"pin_note"`
		NoteText            string                 `json:"note_text"`
		ReplaceExistingNote bool                   `json:"replace_existing_note"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if len(body.Items) == 0 {
		http.Error(w, "items must contain at least one patrol or task", http.StatusBadRequest)
		return
	}
	if len(body.Items) > store.MaxSweepPauseBatch {
		http.Error(w, "too many items in one sweep pause request", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Reason) == "" {
		http.Error(w, "reason is required", http.StatusBadRequest)
		return
	}
	pinNote := true
	if body.PinNote != nil {
		pinNote = *body.PinNote
	}
	res, err := st.AdminSweepPause(r.Context(), s.adminActor(r), store.AdminSweepPauseRequest{
		Items:               body.Items,
		Reason:              body.Reason,
		PinNote:             pinNote,
		NoteText:            body.NoteText,
		ReplaceExistingNote: body.ReplaceExistingNote,
	})
	if err != nil {
		adminChatError(w, r, err)
		return
	}
	writeJSON(w, r, res)
}
