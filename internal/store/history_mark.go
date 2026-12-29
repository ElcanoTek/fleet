package store

import (
	"context"
	"strings"
)

// HistoryMark says how far a conversation's stored history goes: enough for a
// client that holds a transcript to tell, without reading it again, whether
// the server has something else (docs/CHAT-STREAM-RECOVERY.md, "Coming back
// to an idle chat"). It is read from the messages themselves, so every writer
// moves it: a turn run on another device or by a patrol, a notice, a summary,
// and an Edit or Retry that deleted rows. conversations.updated_at cannot
// serve: a rename or a pin moves it too, and it counts whole seconds.
//
// The outcome row of a settled approval (a tool_result appended outside any
// turn, so with no turn_id) is left out. The card is what changes on screen,
// OpenCards reports it, and counting the row would tell the tab that pressed
// Approve that its own click was news.
type HistoryMark struct {
	// LastID is the newest counted entry's id, 0 when there is none. Ids are
	// never reused.
	LastID int64 `json:"last_id"`
	// Rows and IDSum are how many entries are counted and the sum of their
	// ids. A client that followed a turn knows that turn's rows and adds them
	// to what it held, so these give away what changed before that turn: rows
	// it did not see, rows deleted, and, by the sum alone, a turn run again
	// (as many rows as it replaced, always with higher ids).
	Rows  int64 `json:"rows"`
	IDSum int64 `json:"id_sum"`
}

// HistoryMark reads a conversation's mark. Callers check access first.
func (s *Store) HistoryMark(ctx context.Context, convID string) (HistoryMark, error) {
	var m HistoryMark
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(max(id), 0), count(*), COALESCE(sum(id), 0)::bigint FROM messages
		 WHERE conversation_id = $1 AND NOT (type = 'tool_result' AND turn_id IS NULL)`,
		convID,
	).Scan(&m.LastID, &m.Rows, &m.IDSum)
	return m, err
}

// OpenCards names the cards of a conversation that are not settled yet, for
// one person: the counterpart of HistoryMark for what a card's own row says.
// The lists hold what the conversation read serves as pending or executing.
type OpenCards struct {
	// Approvals are the pending approvals.
	Approvals []string `json:"approvals"`
	// Running are the approved calls whose outcome is not recorded yet.
	Running []string `json:"running"`
	// Memories are the memory proposals waiting for an answer.
	Memories []string `json:"memories"`
}

// ListOpenCards reads the person's open cards in a conversation: ids only, no
// card bodies, in a fixed order (the client compares answers as text).
func (s *Store) ListOpenCards(ctx context.Context, userEmail, convID string) (OpenCards, error) {
	out := OpenCards{Approvals: []string{}, Running: []string{}, Memories: []string{}}
	rows, err := s.db.QueryContext(ctx,
		`SELECT CASE WHEN status = 'pending' THEN 'approval' ELSE 'running' END, id
		   FROM approvals
		  WHERE conversation_id = $1 AND LOWER(user_email) = LOWER($2)
		    AND (status = 'pending' OR (status = 'approved' AND is_err IS NULL AND result_text = $3))
		 UNION ALL
		 SELECT 'memory', id FROM memories
		  WHERE user_email = $4 AND conversation_id = $1 AND source = 'proposed'
		  ORDER BY 1, 2`,
		convID, strings.TrimSpace(userEmail), ApprovalExecutingSentinel, normalizeEmail(userEmail),
	)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return out, err
		}
		switch kind {
		case "approval":
			out.Approvals = append(out.Approvals, id)
		case "running":
			out.Running = append(out.Running, id)
		default:
			out.Memories = append(out.Memories, id)
		}
	}
	return out, rows.Err()
}
