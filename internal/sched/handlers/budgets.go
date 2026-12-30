// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package handlers

// Per-principal rolling budgets (#601 part 2): the admin CRUD surface
// (GET/POST /admin/budgets, DELETE /admin/budgets/{budget_id}) and the shared
// task-create gate. Enforcement itself lives in internal/sched/budget — ONE
// Enforcer shared by every create path (POST /tasks, POST /tasks/batch, and
// the chat schedule_task seam wired in cmd/fleet), mirroring the
// priorityCapError shared-helper discipline so the paths cannot drift.
//
// Like GET /admin/usage, the CRUD endpoints register behind
// AdminOrUserAuthMiddleware with the admin gate enforced in-handler on
// PermissionAdmin (#458): the web tier can never send the admin X-API-Key,
// and budgets are global spend policy, so a non-admin member gets 403.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

// BudgetGate is the enforcement seam (satisfied by *budget.Enforcer), injected
// by cmd/fleet via SetBudgetGate. nil = no budget enforcement anywhere —
// today's behavior, byte-for-byte.
type BudgetGate interface {
	// CheckCreate admits (nil) or refuses (*budget.ExceededError) a task-create
	// for the given principals; any other error is an infrastructure failure.
	CheckCreate(ctx context.Context, p models.BudgetPrincipals) error
	// CheckUnattended is the same for a run an inbound event starts, over the
	// budgets that stop everything.
	CheckUnattended(ctx context.Context, p models.BudgetPrincipals) error
	// Statuses evaluates every configured budget with live window spend.
	Statuses(ctx context.Context) ([]models.BudgetStatus, error)
	// Ceilings are the live per-run ceilings that cap every budget.
	Ceilings() models.BudgetCeilings
}

// SetBudgetGate wires the budget enforcement seam. Call before serving traffic.
func (h *Handlers) SetBudgetGate(g BudgetGate) {
	h.budgetGate = g
}

// budgetCapError is the budget mirror of priorityCapError: the ONE helper the
// in-process create paths call so they cannot drift on how budgets gate task
// creation. It returns nil with no gate wired or no matching budget (today's
// behavior), *budget.ExceededError at a hard bound, and any other error when
// the budget could not be verified (the caller fails closed with a 500).
func (h *Handlers) budgetCapError(ctx context.Context, creator taskCreator) error {
	if h.budgetGate == nil {
		return nil
	}
	p := models.BudgetPrincipals{User: creator.creatorUsername}
	if creator.creatorKey != nil {
		p.Key = *creator.creatorKey
	}
	return h.budgetGate.CheckCreate(ctx, p)
}

// triggerBudgetRefused is the gate for a run an inbound webhook or email
// starts, on the budget of the trigger's template task (its creator or key).
// It writes the answer and reports true when the run must not start. Call it
// before the delivery is recorded: the sender's retry then runs once the
// budget opens. The sender is outside the deployment, so it learns that and
// when, never whose budget it is or what was spent.
func (h *Handlers) triggerBudgetRefused(w http.ResponseWriter, r *http.Request, trig *models.TaskTrigger) bool {
	if h.budgetGate == nil {
		return false
	}
	err := func() error {
		template, err := h.storage.GetTaskWithContext(r.Context(), trig.TaskID)
		if err != nil || template == nil {
			return err // a missing template is the spawn's own error to report
		}
		p, err := h.storage.TaskBudgetPrincipals(r.Context(), template)
		if err != nil {
			return err
		}
		return h.budgetGate.CheckUnattended(r.Context(), p)
	}()
	if err == nil {
		return false
	}
	var exceeded *budget.ExceededError
	if errors.As(err, &exceeded) {
		logging.From(r.Context()).Info("trigger run not started: its budget has reached its limit",
			"trigger_id", trig.ID, "task_id", trig.TaskID, "opens_at", exceeded.WindowEnd.UTC().Format(time.RFC3339))
		setBudgetRetryAfter(w, exceeded)
		writeError(w, http.StatusPaymentRequired, "The budget this trigger runs on has reached its limit; send the event again later")
		return true
	}
	logging.From(r.Context()).Error("trigger budget check failed", "trigger_id", trig.ID, "err", err)
	writeError(w, http.StatusInternalServerError, "Budget check failed")
	return true
}

// setBudgetRetryAfter points Retry-After at the window rollover, by the
// enforcer's clock and never below a second: RFC 9110 allows any non-negative
// delta, and dropping the header entirely reads as "retry immediately", which
// is never right for an exhausted window.
func setBudgetRetryAfter(w http.ResponseWriter, exceeded *budget.ExceededError) {
	wait := max(exceeded.RetryAfter, time.Second)
	w.Header().Set("Retry-After", fmt.Sprintf("%d", int(wait.Seconds())))
}

// writeBudgetRefusal maps a budgetCapError failure onto the wire: a hard-bound
// refusal is 402 Payment Required (the principal's spend allowance for the
// window is exhausted — distinct from the 429 the per-key rate limiter uses)
// with Retry-After pointing at the window rollover; anything else is an
// unverifiable budget, surfaced as 500 rather than admitting work unchecked.
func writeBudgetRefusal(w http.ResponseWriter, err error) {
	var exceeded *budget.ExceededError
	if errors.As(err, &exceeded) {
		setBudgetRetryAfter(w, exceeded)
		writeError(w, http.StatusPaymentRequired, exceeded.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, "Budget check failed")
}

// ListBudgets handles GET /admin/budgets: every configured budget with its
// live current-window evaluation (spend from the persisted metering, effective
// hard bounds after the global-ceiling clamp, soft-alert state), a label naming
// each principal whose id alone does not (labelBudgetPrincipals), and the
// ceilings themselves, so the form can warn before a limit above them is saved.
func (h *Handlers) ListBudgets(w http.ResponseWriter, r *http.Request) {
	if !h.principalFromRequest(r).hasPermission(models.PermissionAdmin) {
		writeError(w, http.StatusForbidden, "Admin access required")
		return
	}
	var (
		statuses []models.BudgetStatus
		ceilings models.BudgetCeilings
		err      error
	)
	if h.budgetGate != nil {
		ceilings = h.budgetGate.Ceilings()
		statuses, err = h.budgetGate.Statuses(r.Context())
	} else {
		// No gate wired (enforcement off): still list the raw configuration so
		// the admin surface never hides persisted rows; spend reads as zero.
		var budgets []models.Budget
		budgets, err = h.storage.ListBudgets(r.Context())
		for _, b := range budgets {
			statuses = append(statuses, models.BudgetStatus{Budget: b})
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list budgets")
		return
	}
	if statuses == nil {
		statuses = []models.BudgetStatus{}
	}
	h.labelBudgetPrincipals(r.Context(), statuses)
	writeJSON(w, r, http.StatusOK, map[string]any{"budgets": statuses, "ceilings": ceilings})
}

// UpsertBudget handles POST /admin/budgets: create or replace the budget for
// (scope, principal_id, window). An upsert resets the soft-alert marker so an
// edited budget re-arms its once-per-window alert. The principal must be one
// a budget can bind to (budget.ResolvePrincipal): an unknown account email or
// key_id, or a key
// that is revoked, expired or cannot create tasks, is a 400, and a user
// principal is saved as the account's stored email.
func (h *Handlers) UpsertBudget(w http.ResponseWriter, r *http.Request) {
	if !h.principalFromRequest(r).hasPermission(models.PermissionAdmin) {
		writeError(w, http.StatusForbidden, "Admin access required")
		return
	}
	var bc models.BudgetCreate
	if err := readJSON(r, &bc); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if err := bc.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A budget naming no account, or a key that cannot create tasks, can never
	// match a create, so it would list as "ok" while bounding nothing: refuse
	// it rather than save it. No key store wired fails closed (500).
	var keys budget.KeyLookup
	if h.apiKeys != nil {
		keys = h.apiKeys
	}
	if err := budget.ResolvePrincipal(r.Context(), &bc, h.storage, keys); err != nil {
		var invalid *budget.InvalidPrincipalError
		if errors.As(err, &invalid) {
			writeError(w, http.StatusBadRequest, invalid.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to verify budget principal")
		return
	}
	b, err := h.storage.UpsertBudget(r.Context(), bc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save budget")
		return
	}
	writeJSON(w, r, http.StatusOK, b)
}

// DeleteBudget handles DELETE /admin/budgets/{budget_id}.
func (h *Handlers) DeleteBudget(w http.ResponseWriter, r *http.Request) {
	if !h.principalFromRequest(r).hasPermission(models.PermissionAdmin) {
		writeError(w, http.StatusForbidden, "Admin access required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "budget_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid budget id")
		return
	}
	deleted, err := h.storage.DeleteBudget(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete budget")
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "Budget not found")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]string{"status": "deleted"})
}
