package store

import (
	"context"
	"time"
)

// Chat inputs a budget holds (docs/BUDGETS.md). A row whose sender's budget is
// at its limit stays queued, in its place, stamped with when the budget opens;
// the drain passes over it. The stamp is per sender and chat, so in a
// Multiplayer chat another participant's inputs go on.
//
// budget_held_until has three states: NULL, an ordinary input; a time, held;
// 0, released. A release does not go back to NULL because the row is then owed
// a start that only the releasing process knows about: should it stop before
// it starts the chat's queue, nothing would tell the row from the ordinary
// ones a restart leaves waiting on purpose (docs/INPUT-QUEUE.md).

// BudgetHold is one sender's held inputs in one chat.
type BudgetHold struct {
	UserEmail      string
	ConversationID string
	// Until is when the budget was last seen to open (Unix seconds); 0 for
	// inputs released already that have not run yet.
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

// BudgetHeldInputs lists every hold: a chat already released first, then the
// one waiting longest.
func (s *Store) BudgetHeldInputs(ctx context.Context) ([]BudgetHold, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT user_email, conversation_id, MAX(budget_held_until)
		   FROM chat_input_queue
		  WHERE state = 'queued' AND budget_held_until IS NOT NULL
		  GROUP BY user_email, conversation_id
		  ORDER BY (MAX(budget_held_until) = 0) DESC, MIN(accepted_seq) NULLS FIRST, conversation_id`)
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

// ReleaseBudgetHold lets the inputs userEmail has held in one chat run, and
// reports how many. The caller starts the chat's queue on every way out; the
// rows stay marked as released (0), so BudgetHeldInputs finds them should it
// not get to.
func (s *Store) ReleaseBudgetHold(ctx context.Context, userEmail, convID string) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_input_queue SET budget_held_until = 0, updated_at = $3
		  WHERE user_email = $1 AND conversation_id = $2 AND state = 'queued' AND budget_held_until > 0`,
		userEmail, convID, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// HasBudgetHeldInput reports whether userEmail has an input in this chat that
// a budget held and that has not started, released or not: one a new message of
// theirs must go behind. A row being launched counts, since its turn may not be
// registered yet; one bound to its turn does not: that turn is running, and can
// be steered like any other.
func (s *Store) HasBudgetHeldInput(ctx context.Context, userEmail, convID string) (bool, error) {
	var held bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM chat_input_queue
		  WHERE user_email = $1 AND conversation_id = $2
		    AND (state = 'queued' OR (state = 'running' AND turn_id LIKE $3))
		    AND budget_held_until IS NOT NULL)`,
		userEmail, convID, ClaimTurnPrefix+"%").Scan(&held)
	return held, err
}

// BudgetHolding counts what a budget at its limit holds in one account's
// chats until it opens, for the budgets page: queued inputs, and the active
// patrols and timers with a run due before then. One due later misses nothing.
// A waiting timer's last look is set to the opening itself (the scheduler's
// chatScheduleBudgetRetry), so one due exactly then counts if the budget is
// what it waits for.
func (s *Store) BudgetHolding(ctx context.Context, userEmail string, opens time.Time) (queued, patrols int, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT (SELECT count(*) FROM chat_input_queue
		          WHERE user_email = $1 AND state = 'queued' AND budget_held_until > 0),
		        (SELECT count(*) FROM `+chatSchedulesTable+` c
		          WHERE user_email = $1 AND status = 'active'
		            AND (next_run_at < $2 OR (next_run_at = $2 AND cron_expr = ''
		                 AND (SELECT r.reason FROM `+chatScheduleRunsTable+` r
		                       WHERE r.schedule_id = c.id ORDER BY r.fired_at DESC, r.id DESC LIMIT 1) = 'budget')))`,
		userEmail, opens.Unix()).Scan(&queued, &patrols)
	return queued, patrols, err
}
