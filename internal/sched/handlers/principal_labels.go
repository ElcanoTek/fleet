// Copyright (c) 2025 ElcanoTek
// SPDX-License-Identifier: MIT

package handlers

// Names for the principals the usage report, the adoption report and the
// budgets table list (#2105 QA). Their ids alone do not say who a row is: an
// API key's bucket key is its opaque key_id (the name lives in the key store,
// and deleting a key removes it from there outright), a deleted account's
// task spend falls back to the account's id (the usage SQL finds no email for
// it), and its chat spend stays under the email with nothing to say the
// account is gone. The ids stay as they are — budgets, the CSVs and API
// clients join on them — and a label beside each says who or what it is.
//
// The marks for a principal that no longer exists are English here, for the
// CSV and API readers; PrincipalDeleted tells the web UI to show its own
// translation of the mark instead of the label.

import (
	"context"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

const (
	deletedKeyLabel     = "(deleted key)"
	deletedAccountLabel = "(deleted account)"
)

// keyNames snapshots key_id → name from the key store. nil when no key store
// is wired: the labels are then left empty rather than calling every key
// deleted.
func (h *Handlers) keyNames() map[string]string {
	if h.apiKeys == nil {
		return nil
	}
	return h.apiKeys.KeyNames()
}

// accountEmails lists every account's email (normalized), enabled or not —
// the roster a user principal is checked against. nil when the lookup fails:
// it only feeds labels, so the failure is logged and the report still served.
func (h *Handlers) accountEmails(ctx context.Context) map[string]bool {
	users, err := h.storage.Identity().List(ctx)
	if err != nil {
		logging.From(ctx).Warn("listing accounts to name deleted ones failed", "err", safe.LogSafe(err.Error()))
		return nil
	}
	out := make(map[string]bool, len(users))
	for _, u := range users {
		out[identity.NormalizeEmail(u.Email)] = true
	}
	return out
}

// userPrincipalDeleted reports whether a user bucket key names no account.
// With the account roster that is any key not among the accounts' emails:
// the account id a deleted account's task spend falls back to, or the email
// its chat spend stays under. Without the roster (accounts == nil) only the id
// fallback is certain — a live account's bucket key is its email, never a
// UUID. The empty key is spend with no account at all, not a deleted one.
func userPrincipalDeleted(key string, accounts map[string]bool) bool {
	if key == "" {
		return false
	}
	if accounts != nil {
		return !accounts[identity.NormalizeEmail(key)]
	}
	_, err := uuid.Parse(key)
	return err == nil
}

// labelUsageBuckets names the buckets of a group_by=key or group_by=user
// report: a key bucket gets its key's name, or the deleted-key mark when the
// key store no longer has that key_id; a user bucket whose account is gone
// gets the deleted-account mark. A live account's bucket is its email and
// needs no label. Other groupings are left alone (project labels come from
// the chat store's SQL).
func (h *Handlers) labelUsageBuckets(ctx context.Context, groupBy string, buckets []models.UsageBucket) {
	switch groupBy {
	case "key":
		names := h.keyNames()
		if names == nil {
			return
		}
		for i := range buckets {
			b := &buckets[i]
			if b.Key == "" {
				continue
			}
			if name, ok := names[b.Key]; ok {
				b.Label = name
			} else {
				b.Label, b.PrincipalDeleted = deletedKeyLabel, true
			}
		}
	case "user":
		accounts := h.accountEmails(ctx)
		for i := range buckets {
			b := &buckets[i]
			if userPrincipalDeleted(b.Key, accounts) {
				b.Label, b.PrincipalDeleted = deletedAccountLabel, true
			}
		}
	}
}

// labelBudgetPrincipals names the budgets table's principals the same way: a
// key budget's key name or the deleted-key mark, and the deleted-account mark
// on a user budget whose account is gone (its principal is an email, so a
// live one needs no label). A lookup that cannot run leaves the labels empty
// rather than failing the list. A budget saved before principals were checked
// on save (#2105) may name a key_id or email that never existed; it gets the
// same mark, since no key has that key_id, or no account that email, now.
func (h *Handlers) labelBudgetPrincipals(ctx context.Context, statuses []models.BudgetStatus) {
	var (
		names               map[string]string
		accounts            map[string]bool
		haveKeys, haveUsers bool
	)
	for i := range statuses {
		s := &statuses[i]
		switch s.Scope {
		case models.BudgetScopeKey:
			if !haveKeys {
				names, haveKeys = h.keyNames(), true
			}
			if names == nil {
				continue
			}
			if name, ok := names[s.PrincipalID]; ok {
				s.PrincipalLabel = name
			} else {
				s.PrincipalLabel, s.PrincipalDeleted = deletedKeyLabel, true
			}
		case models.BudgetScopeUser:
			if !haveUsers {
				accounts, haveUsers = h.accountEmails(ctx), true
			}
			if accounts != nil && !accounts[identity.NormalizeEmail(s.PrincipalID)] {
				s.PrincipalLabel, s.PrincipalDeleted = deletedAccountLabel, true
			}
		}
	}
}
