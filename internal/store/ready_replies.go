package store

import (
	"context"
)

// Ready replies (docs/READY-REPLIES.md): the chats in which a reply finished
// and that its person has not looked at since. A row is the mark; there is no
// other state. Times are unix milliseconds.

// MarkReplyReady records that a reply to userEmail finished in convID. A later
// reply moves the time forward, never back. A deleted chat is not marked.
func (s *Store) MarkReplyReady(ctx context.Context, userEmail, convID string, finishedAtMs int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO chat.ready_replies AS r (user_email, conversation_id, finished_at)
		 SELECT $1, id, $3 FROM chat.conversations WHERE id = $2 AND deleted_at IS NULL
		 ON CONFLICT (user_email, conversation_id)
		 DO UPDATE SET finished_at = GREATEST(r.finished_at, EXCLUDED.finished_at)`,
		userEmail, convID, finishedAtMs)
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

// ListReadyReplies returns when the reply userEmail has not looked at yet
// finished, by conversation id.
func (s *Store) ListReadyReplies(ctx context.Context, userEmail string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.conversation_id, r.finished_at
		   FROM chat.ready_replies r
		   JOIN chat.conversations c ON c.id = r.conversation_id
		  WHERE r.user_email = $1 AND c.deleted_at IS NULL`, userEmail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}
