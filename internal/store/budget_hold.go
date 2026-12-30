package store

import (
	"context"
	"time"
)

// Chat inputs a budget holds (docs/BUDGETS.md). A row whose sender's budget is
// at its limit stays queued, in its place, stamped with when the budget opens;
// the drain passes over it. The stamp is per sender and chat, so in a
// Multiplayer chat another participant's inputs go on.

// BudgetHold is one sender's held inputs in one chat.
type BudgetHold struct {
	UserEmail      string
	ConversationID string
	// Until is when the budget was last seen to open (Unix seconds).
	Until int64
}

// HoldInputsForBudget puts a claimed row back in the queue and holds it, and
// with it every other input its sender has queued in the chat: they would run
// one after another only to be refused, and must not overtake this one. One
// statement, guarded on the row's claim like MarkClaimedInputTerminal.
func (s *Store) HoldInputsForBudget(ctx context.Context, row InputQueueRow, until int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE chat_input_queue SET state = 'queued', budget_held_until = $5, updated_at = $6
		  WHERE conversation_id = $1 AND user_email = $2 AND mode <> 'direct'
		    AND (state = 'queued' OR (id = $3 AND state = 'running' AND turn_id = $4))`,
		row.ConversationID, row.UserEmail, row.ID, row.TurnID, until, time.Now().Unix())
	return err
}

// BudgetHeldInputs lists every hold, the one waiting longest first.
func (s *Store) BudgetHeldInputs(ctx context.Context) ([]BudgetHold, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT user_email, conversation_id, MAX(budget_held_until)
		   FROM chat_input_queue
		  WHERE state = 'queued' AND budget_held_until IS NOT NULL
		  GROUP BY user_email, conversation_id
		  ORDER BY MIN(accepted_seq) NULLS FIRST, conversation_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BudgetHold
	for rows.Next() {
		var h BudgetHold
		if err := rows.Scan(&h.UserEmail, &h.ConversationID, &h.Until); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ExtendBudgetHold records a new opening time on everything userEmail has
// held: the budget is still at its limit in the window after the one a row was
// held in, or a different budget holds it now.
func (s *Store) ExtendBudgetHold(ctx context.Context, userEmail string, until int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE chat_input_queue SET budget_held_until = $2
		  WHERE user_email = $1 AND state = 'queued'
		    AND budget_held_until IS NOT NULL AND budget_held_until <> $2`,
		userEmail, until)
	return err
}

// ReleaseBudgetHold makes the inputs userEmail has held in one chat ordinary
// queued ones again, and reports how many. The caller kicks the drain.
func (s *Store) ReleaseBudgetHold(ctx context.Context, userEmail, convID string) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_input_queue SET budget_held_until = NULL, updated_at = $3
		  WHERE user_email = $1 AND conversation_id = $2 AND budget_held_until IS NOT NULL`,
		userEmail, convID, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// BudgetHolding counts what a budget at its limit holds in one account's
// chats, for the budgets page: queued inputs it holds, and the active patrols
// and timers whose slots it skips.
func (s *Store) BudgetHolding(ctx context.Context, userEmail string) (queued, patrols int, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT (SELECT count(*) FROM chat_input_queue
		          WHERE user_email = $1 AND state = 'queued' AND budget_held_until IS NOT NULL),
		        (SELECT count(*) FROM `+chatSchedulesTable+`
		          WHERE user_email = $1 AND status = 'active')`,
		userEmail).Scan(&queued, &patrols)
	return queued, patrols, err
}
