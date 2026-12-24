// Per-conversation tool-call audit read path (#224):
// GET /conversations/{id}/audit. Split out of server.go (#1127); the write
// side (deriving audit rows from turn history) lives in tool_audit.go.

package httpapi

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// auditDefaultLimit / auditMaxLimit bound the per-conversation audit page size.
const (
	auditDefaultLimit = 50
	auditMaxLimit     = 200
)

// handleConversationAudit serves GET /conversations/{id}/audit — the persistent,
// queryable tool-call audit log for one conversation (#224).
//
// Membership scope: it 404s a conversation the caller doesn't own (store.Get is
// scoped by user_email), so one user can never read another's tool history. This
// reuses the exact ownership check every other conversation sub-route uses
// (handleStream, the GET conversationByID body) — there is no separate, weaker
// authorization path.
//
// Query params (all optional): tool (filter to one tool name), from (RFC3339 or
// YYYY-MM-DD lower bound on started_at), limit (default 50, max 200). A
// malformed `from` or a non-integer / non-positive `limit` is a 400, the same
// contract the sibling /events page keeps — silently degrading either to "no
// filter" handed a client with a typo the wrong rows and no signal. The
// response shape mirrors the stored row, with redacted args/result summaries —
// raw secret values never reach this endpoint (see deriveToolCallEntries).
func (s *Server) handleConversationAudit(w http.ResponseWriter, r *http.Request, convID string) {
	user := userFromCtx(r.Context())
	if _, ok := s.conversationOr404(w, r, user, convID, false, "conversation not found"); !ok {
		return
	}

	toolFilter := r.URL.Query().Get("tool")
	fromUnix, err := parseAuditFrom(r.URL.Query().Get("from"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	limit := auditDefaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			http.Error(w, fmt.Sprintf("limit must be a positive integer (max %d)", auditMaxLimit), http.StatusBadRequest)
			return
		}
		limit = n
	}
	// An over-cap limit is clamped, not rejected: the documented contract is
	// "max 200", and a client asking for more gets the biggest page there is.
	if limit > auditMaxLimit {
		limit = auditMaxLimit
	}

	entries, err := s.store.ListToolCalls(r.Context(), convID, toolFilter, fromUnix, limit)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}

	// Named "rows" (not "tools") to avoid shadowing the package-level `tools`
	// import used elsewhere in this file.
	rows := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		row := map[string]any{
			"id":             e.ID,
			"turn_id":        e.TurnID,
			"tool_name":      e.ToolName,
			"args_summary":   e.ArgsSummary,
			"result_summary": e.ResultSummary,
			"is_error":       e.IsError,
			"started_at":     e.StartedAt,
		}
		if e.DurationMS != nil {
			row["duration_ms"] = *e.DurationMS
		}
		if e.StartedAtMS != nil {
			row["started_at_ms"] = *e.StartedAtMS
		}
		if e.QueueWaitMS != nil {
			row["queue_wait_ms"] = *e.QueueWaitMS
		}
		if e.InnerToolName != "" {
			row["inner_tool_name"] = e.InnerToolName
		}
		rows = append(rows, row)
	}
	writeJSON(w, r, map[string]any{"tool_calls": rows})
}

// parseAuditFrom parses the `from` audit query param, accepting either a full
// RFC3339 timestamp or a bare YYYY-MM-DD date. Returns the unix-second lower
// bound — 0 (no floor) when the value is absent — or an error naming the two
// accepted shapes when it is present but unparseable. It used to degrade a
// malformed value to "no lower bound", which answered a typo with the whole
// unfiltered log and no hint that the filter was ignored.
func parseAuditFrom(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Unix(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.Unix(), nil
	}
	return 0, fmt.Errorf("from must be an RFC3339 timestamp or a YYYY-MM-DD date")
}
