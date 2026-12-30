package store

import (
	"context"
)

// Ready replies (docs/READY-REPLIES.md): the chats in which a reply finished
// and that its person has not looked at since. A row is the mark; there is no
// other state. Times are unix milliseconds.

// ReadyReply is one mark: when the reply finished, and its last stored row.
type ReadyReply struct {
	FinishedAt    int64 `json:"finished_at"`
	LastMessageID int64 `json:"last_message_id"`
}

// MarkReplyReady records that a reply to userEmail finished in convID. A later
// reply moves the mark forward, never back. A deleted chat is not marked.
func (s *Store) MarkReplyReady(ctx context.Context, userEmail, convID string, r ReadyReply) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO chat.ready_replies AS r (user_email, conversation_id, finished_at, last_message_id)
		 SELECT $1, id, $3, $4 FROM chat.conversations WHERE id = $2 AND deleted_at IS NULL
		 ON CONFLICT (user_email, conversation_id)
		 DO UPDATE SET finished_at = GREATEST(r.finished_at, EXCLUDED.finished_at),
		               last_message_id = GREATEST(r.last_message_id, EXCLUDED.last_message_id)`,
		userEmail, convID, r.FinishedAt, r.LastMessageID)
	return err
}

// ClearReplyReady records that userEmail has seen convID up to throughMs. A
// reply that finished after that keeps its mark. It touches only the caller's
// own row, so it needs no check that they may open the chat.
func (s *Store) ClearReplyReady(ctx context.Context, userEmail, convID string, throughMs int64) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM chat.ready_replies
		  WHERE user_email = $1 AND conversation_id = $2 AND finished_at <= $3`,
		userEmail, convID, throughMs)
	return err
}

// ListReadyReplies returns the marks of userEmail by conversation id. A reply
// whose rows were since deleted (Edit or Regenerate on another device) names
// the newest row left before it, counted as HistoryMark counts, so a page that
// shows what is there clears it.
func (s *Store) ListReadyReplies(ctx context.Context, userEmail string) (map[string]ReadyReply, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.conversation_id, r.finished_at,
		        COALESCE((SELECT MAX(m.id) FROM chat.messages m
		                   WHERE m.conversation_id = r.conversation_id AND m.id <= r.last_message_id
		                     AND NOT (m.type = 'tool_result' AND m.turn_id IS NULL)), 0)
		   FROM chat.ready_replies r
		   JOIN chat.conversations c ON c.id = r.conversation_id
		  WHERE r.user_email = $1 AND c.deleted_at IS NULL`, userEmail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ReadyReply{}
	for rows.Next() {
		var id string
		var r ReadyReply
		if err := rows.Scan(&id, &r.FinishedAt, &r.LastMessageID); err != nil {
			return nil, err
		}
		out[id] = r
	}
	return out, rows.Err()
}
