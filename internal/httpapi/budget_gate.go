package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/store"
)

// Budgets that stop everything, in chat (docs/BUDGETS.md). The decision is the
// Enforcer's; this file is what chat does with it:
//
//   - a message, Send now, Edit, Retry or Run now is refused (402) before it
//     changes anything, so what the person wrote is still where it was;
//   - an input that was accepted and is about to run is held: it stays in the
//     queue, marked, and goes on by itself once the budget opens;
//   - a budget that cannot be read refuses or defers in the same way. The
//     spend is in the database the turn itself needs, so a turn let through
//     then would be unmetered or fail anyway, and nothing is lost by waiting:
//     the text stays in the composer and a held input is tried again;
//   - reading, stopping, approving and declining never ask, and neither does
//     a turn that is already running.
//
// The person whose budget counts is the one the turn is metered to: the sender
// of the message, who in a Multiplayer chat need not be the chat's owner.

// BudgetGate is the budget check chat needs (*budget.Enforcer).
type BudgetGate interface {
	CheckStart(ctx context.Context, p models.BudgetPrincipals) error
	CheckUnattended(ctx context.Context, p models.BudgetPrincipals) error
}

// checkBudgetStart asks whether user may start work now, as someone who is
// told the answer. exceeded is the budget that holds it, nil when none does.
func (s *Server) checkBudgetStart(ctx context.Context, user string) (exceeded *budget.ExceededError, err error) {
	if s.budgetGate == nil {
		return nil, nil
	}
	return budgetAnswer(s.budgetGate.CheckStart(ctx, models.BudgetPrincipals{User: user}))
}

// checkBudgetUnattended is checkBudgetStart for work nobody is watching start:
// the budget's person is told, once per window.
func (s *Server) checkBudgetUnattended(ctx context.Context, user string) (exceeded *budget.ExceededError, err error) {
	if s.budgetGate == nil {
		return nil, nil
	}
	return budgetAnswer(s.budgetGate.CheckUnattended(ctx, models.BudgetPrincipals{User: user}))
}

func budgetAnswer(err error) (*budget.ExceededError, error) {
	var exceeded *budget.ExceededError
	if errors.As(err, &exceeded) {
		return exceeded, nil
	}
	return nil, err
}

// What was refused, for the sentence the caller reads.
const (
	budgetRefusedMessage = "message"
	budgetRefusedRunNow  = "run_now"
)

// refuseForBudget answers a request that would start a turn while user's
// budget is at its limit, or cannot be read, and reports whether it did.
func (s *Server) refuseForBudget(w http.ResponseWriter, r *http.Request, user string) bool {
	exceeded, err := s.checkBudgetStart(r.Context(), user)
	switch {
	case err != nil:
		logging.From(r.Context()).Error("chat: budget check failed", "err", safe.LogSafe(err.Error()))
		w.Header().Set("Retry-After", "10")
		writeJSONStatus(w, r, http.StatusServiceUnavailable, map[string]any{
			"code":  "budget_unavailable",
			"error": "your budget could not be checked, so nothing was sent; try again in a moment",
		})
		return true
	case exceeded != nil:
		writeBudgetReached(w, r, exceeded.Budget.PrincipalID, exceeded.Budget.Window, exceeded.WindowEnd, budgetRefusedMessage)
		return true
	default:
		return false
	}
}

// setBudgetRetryAfter points Retry-After at the end of the budget's window.
func setBudgetRetryAfter(w http.ResponseWriter, opensAt time.Time) {
	w.Header().Set("Retry-After", strconv.Itoa(int(max(time.Until(opensAt), time.Second).Seconds())))
}

// writeBudgetReached is the 402 for work a budget at its limit does not let
// start: whose budget, and when it opens. The browser words it itself from the
// fields, in the reader's language and time zone; error is for every other
// client. window is "" where the caller does not know which budget it was.
func writeBudgetReached(w http.ResponseWriter, r *http.Request, person, window string, opensAt time.Time, what string) {
	setBudgetRetryAfter(w, opensAt)
	until := opensAt.UTC().Format(time.RFC3339)
	text := fmt.Sprintf("the budget of %s has reached its limit, so this was not sent; it opens again at %s, or when an administrator raises the limit", person, until)
	if what == budgetRefusedRunNow {
		text = fmt.Sprintf("the budget of %s has reached its limit, so this did not run; it opens again at %s, or when an administrator raises the limit", person, until)
	}
	writeJSONStatus(w, r, http.StatusPaymentRequired, map[string]any{
		"code":     "budget_reached",
		"error":    text,
		"person":   person,
		"window":   window,
		"opens_at": opensAt.Unix(),
	})
}

// budgetRecheckAfter is how soon a queued input is tried again when the budget
// could not be read.
const budgetRecheckAfter = 15 * time.Second

// admitQueuedForBudget is the gate of a claimed queue row, before anything of
// its turn is prepared. A row it does not admit is back in the queue: held
// until the budget opens (releaseBudgetHolds), or, with the budget unreadable,
// to be claimed again shortly. The drain then goes on, for an input another
// participant has queued behind it.
func (s *Server) admitQueuedForBudget(ctx context.Context, convID string, row *store.InputQueueRow) bool {
	exceeded, err := s.checkBudgetUnattended(ctx, row.UserEmail)
	if err == nil && exceeded == nil {
		return true
	}
	if err != nil {
		logging.From(ctx).Error("input queue: budget check failed", "conv_id", safe.LogSafe(convID), "input_id", safe.LogSafe(row.ID), "err", safe.LogSafe(err.Error()))
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateQueued)
		s.rekickDrainAfter(convID, budgetRecheckAfter)
		return false
	}
	if err := s.store.HoldInputsForBudget(ctx, *row, exceeded.WindowEnd.Unix()); err != nil {
		logging.From(ctx).Error("input queue: budget hold failed", "conv_id", safe.LogSafe(convID), "input_id", safe.LogSafe(row.ID), "err", safe.LogSafe(err.Error()))
		s.terminalizeQueueRow(convID, row.ID, row.TurnID, store.InputStateQueued)
		s.rekickDrainAfter(convID, budgetRecheckAfter)
		return false
	}
	logging.From(ctx).Info("input queue: held by a budget", "conv_id", safe.LogSafe(convID), "input_id", safe.LogSafe(row.ID), "opens_at", exceeded.WindowEnd.UTC().Format(time.RFC3339))
	s.emitQueueUpdate(ctx, row.UserEmail, convID)
	s.rekickDrainAfter(convID, 0)
	return false
}

// releaseBudgetHolds lets held inputs go on once their sender's budget is open
// again: its window ended, or an administrator raised or removed the limit. It
// runs on every scheduler pass.
//
// One chat of a person at a time, the one waiting longest, and only while no
// turn of theirs is running: a budget that opens with ten chats waiting starts
// one turn, not ten, and each further one is checked against what the turns
// before it spent.
func (s *Server) releaseBudgetHolds(ctx context.Context) {
	holds, err := s.store.BudgetHeldInputs(ctx)
	if err != nil {
		logging.From(ctx).Error("budget holds: list failed", "err", safe.LogSafe(err.Error()))
		return
	}
	seen := make(map[string]bool, len(holds))
	for _, h := range holds {
		if seen[h.UserEmail] {
			continue
		}
		seen[h.UserEmail] = true
		// A hold can last weeks: an account disabled meanwhile starts nothing.
		if s.hasRunningTurn(h.UserEmail) || !s.approvalAlertRecipientCanSignIn(ctx, h.UserEmail) {
			continue
		}
		exceeded, err := s.checkBudgetUnattended(ctx, h.UserEmail)
		if err != nil {
			logging.From(ctx).Error("budget holds: check failed", "err", safe.LogSafe(err.Error()))
			continue
		}
		if exceeded != nil {
			if until := exceeded.WindowEnd.Unix(); until != h.Until {
				if err := s.store.ExtendBudgetHold(ctx, h.UserEmail, until); err != nil {
					logging.From(ctx).Error("budget holds: update failed", "err", safe.LogSafe(err.Error()))
				}
			}
			continue
		}
		n, err := s.store.ReleaseBudgetHold(ctx, h.UserEmail, h.ConversationID)
		if err != nil {
			logging.From(ctx).Error("budget holds: release failed", "conv_id", safe.LogSafe(h.ConversationID), "err", safe.LogSafe(err.Error()))
			continue
		}
		logging.From(ctx).Info("budget open again: held inputs go on", "conv_id", safe.LogSafe(h.ConversationID), "inputs", n)
		s.emitQueueUpdate(ctx, h.UserEmail, h.ConversationID)
		s.maybeDrainQueue(h.ConversationID)
	}
}

// hasRunningTurn reports whether a turn user sent is running in any chat.
func (s *Server) hasRunningTurn(user string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	for _, entry := range s.inflight {
		if entry.IsRunning() && entry.steer != nil && pgtext.SameEmail(entry.steer.user, user) {
			return true
		}
	}
	return false
}
