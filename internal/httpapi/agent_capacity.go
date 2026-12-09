package httpapi

import (
	"net/http"

	"github.com/ElcanoTek/fleet/internal/admission"
)

// agentCapacityResponse is GET /agent-capacity: how many of the box's
// concurrent-agent slots (FLEET_MAX_CONCURRENT_AGENTS) are busy right now. It is
// the same pool that turns a chat message away with ErrAtCapacity, read live
// from the shared admission limiter, so the sidebar indicator and that error
// can never disagree.
//
// Counts only: no task names, owners or conversation ids, which is why every
// member may read it.
type agentCapacityResponse struct {
	// Total is the box-wide cap: agent turns of any kind that may run at once.
	Total int `json:"total"`
	// InUse is how many of them are running now; Available is the rest. A chat
	// message is admitted only while Available is above zero.
	InUse     int `json:"in_use"`
	Available int `json:"available"`
	// Scheduled is the share of InUse held by background tasks (the
	// Operations Center's scheduled runs); Interactive is the share held by
	// chat turns, which includes a patrol's or timer's run in its chat.
	Scheduled   int `json:"scheduled"`
	Interactive int `json:"interactive"`
	// ScheduledMax is how many slots scheduled work may hold at once; the
	// difference from Total is reserved for chat.
	ScheduledMax int `json:"scheduled_max"`
}

// WithAgentCapacity injects the shared admission limiter's usage reading behind
// GET /agent-capacity. nil leaves the endpoint answering 501, and the web hides
// the indicator.
func WithAgentCapacity(fn func() admission.Usage) Option {
	return func(s *Server) { s.agentCapacity = fn }
}

func (s *Server) handleAgentCapacity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.agentCapacity == nil {
		writeJSONStatus(w, r, http.StatusNotImplemented, map[string]string{
			"error":  "agent_capacity_unavailable",
			"detail": "this server does not report its agent pool",
		})
		return
	}
	u := s.agentCapacity()
	// Never cached: the reading is only true for the moment it was taken.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, r, agentCapacityResponse{
		Total:        u.Total,
		InUse:        u.InUse,
		Available:    max(u.Total-u.InUse, 0),
		Scheduled:    u.Scheduled,
		Interactive:  max(u.InUse-u.Scheduled, 0),
		ScheduledMax: u.ScheduledMax,
	})
}
