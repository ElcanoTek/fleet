package main

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/notify"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	schedmodels "github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/sched/storage"
)

// taskStartGate is the budget check of a run that starts by itself: a due
// scheduled task (the scheduler) and a task another run creates (the runner's
// create_task). One function for both, so they ask about the same person: the
// task's creator or key, or, for a task a run created, whoever made the run
// that began the chain (docs/BUDGETS.md).
func taskStartGate(schedStorage *storage.Storage, enforcer *budget.Enforcer) func(context.Context, *schedmodels.Task) error {
	return func(ctx context.Context, task *schedmodels.Task) error {
		p, err := schedStorage.TaskBudgetPrincipals(ctx, task)
		if err != nil {
			return fmt.Errorf("read whose budget the task is on: %w", err)
		}
		return enforcer.CheckUnattended(ctx, p)
	}
}

// budgetLimitMailer emails the account a budget is about that its limit was
// reached: its own address only, and only while the account can sign in.
func budgetLimitMailer(schedStorage *storage.Storage, n *notify.Notifier, appName string) func(context.Context, *budget.ExceededError) {
	return func(ctx context.Context, x *budget.ExceededError) {
		if !n.ReplyEnabled() {
			return
		}
		u, err := schedStorage.GetIdentity(ctx, x.Budget.PrincipalID)
		if err != nil || u == nil || !u.Enabled {
			return
		}
		err = n.SendToPerson(ctx, x.Budget.PrincipalID, "["+appName+"] Budget limit reached", budget.StoppedMessage(x)+"\n")
		var refused *textproto.Error
		switch {
		case errors.As(err, &refused):
			// A refusal often repeats the address; its code says enough.
			logging.From(ctx).Error("budget: limit-reached email refused", "budget_id", x.Budget.ID, "code", refused.Code)
		case err != nil:
			logging.From(ctx).Error("budget: limit-reached email failed", "budget_id", x.Budget.ID, "err", err)
		}
	}
}
