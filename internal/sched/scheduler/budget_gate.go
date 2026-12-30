package scheduler

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/metrics"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// Budgets that stop everything (docs/BUDGETS.md), at the one place a task's
// next run starts by itself: the promotion of a due task. A run that is
// already going, or is woken from a pause, never comes through here.

// SetStartGate wires the budget check a due task passes before it is promoted.
// It returns *budget.ExceededError while the task's budget holds new work, and
// any other error when that could not be read. Call before Start.
func (s *Scheduler) SetStartGate(gate func(ctx context.Context, task *models.Task) error) {
	s.startGate = gate
}

// tickGate is the budget check of one ProcessScheduledTasks pass.
type tickGate struct {
	s       *Scheduler
	answers map[tickPrincipal]error
}

// tickPrincipal is what the answer depends on: who made the task.
type tickPrincipal struct {
	user, parent uuid.UUID
	key          string
}

func (s *Scheduler) newTickGate() *tickGate {
	return &tickGate{s: s, answers: map[tickPrincipal]error{}}
}

// admit reports whether a due task may be promoted, and settles one that may
// not:
//
//   - a recurring task skips this occurrence, with the reason, and moves to
//     its next slot, as a declined run_if gate does;
//   - a one-shot has no next slot, so it stays due with the reason recorded
//     once, and starts at the first pass after the budget opens;
//   - with the budget unreadable the task stays due and nothing is recorded:
//     an unverified budget admits no work, and the next pass asks again.
func (g *tickGate) admit(task *models.Task) bool {
	s := g.s
	if s.startGate == nil {
		return true
	}
	who := tickPrincipal{}
	if task.CreatedBy != nil {
		who.user = *task.CreatedBy
	}
	if task.CreatedByKeyID != nil {
		who.key = *task.CreatedByKeyID
	}
	if task.CreatedByTaskID != nil && task.CreatedBy == nil && task.CreatedByKeyID == nil {
		who.parent = *task.CreatedByTaskID
	}
	err, asked := g.answers[who]
	if !asked {
		ctx, cancel := s.storeCtx()
		err = s.startGate(ctx, task)
		cancel()
		g.answers[who] = err
	}
	if err == nil {
		return true
	}
	var exceeded *budget.ExceededError
	if !errors.As(err, &exceeded) {
		logging.From(s.ctx).Error("Scheduled task not started: its budget could not be checked", "task_id", task.ID, "err", err)
		return false
	}
	reason := exceeded.SkipReason()
	if task.Recurrence != "" {
		s.skipOccurrence(task, reason, exceeded.EndReason(), "budget")
		return false
	}
	if task.LastSkipReason != nil && *task.LastSkipReason == reason {
		return false
	}
	ctx, cancel := s.settleCtx()
	defer cancel()
	switch _, recorded, err := s.storage.RecordSkip(ctx, task.ID, reason, time.Time{}, task.ScheduledFor); {
	case err != nil:
		logging.From(ctx).Error("Error recording skip for task", "task_id", task.ID, "err", err)
	case recorded:
		metrics.RecordTaskSkipped("budget")
		logging.From(ctx).Info("scheduler: task held by its budget", "task_id", task.ID, "opens_at", exceeded.WindowEnd.UTC().Format(time.RFC3339))
	}
	return false
}
