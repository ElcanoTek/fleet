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
// A principal nothing has now is marked one of two ways, and "deleted" is
// said only where the data shows one existed:
//
//   - deleted ("(deleted key)", "(deleted account)", PrincipalDeleted): a key
//     or account existed and is gone. A meter's key_id was a key (it
//     authenticated the task) and a meter's account id an account (the
//     task's creator); an email is known deleted when the key store recorded
//     an account deletion under it (deleted_emails), and a budget's key_id
//     when the key store recorded the deletion (deleted_keys) or a task or
//     task iteration names it as its creating key (MeteredKeyIDs).
//   - missing ("(no such key)", "(no account)", PrincipalMissing): nothing has
//     it now (for a budget: the key store has no such key_id, or no account
//     has the email as saved), and no deletion of it is known: no recorded deletion and, for a key, no task created
//     with it. It may never have existed — chat spend under a webhook
//     trigger's notify_user that is no account's address, a budget saved
//     before principals were checked on save — or have been deleted before
//     the key store kept the record. A user budget saved under a live
//     account's email in another form is missing too: the budget gate
//     matches it as saved, so it binds to no account (budgetUserState).
//
// The marks are English here, for the CSV and API readers; PrincipalDeleted
// and PrincipalMissing tell the web UI to show its own translation of the
// mark instead of the label.

import (
	"context"
	"sync"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/identity"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/sched/models"
)

const (
	deletedKeyLabel     = "(deleted key)"
	missingKeyLabel     = "(no such key)"
	deletedAccountLabel = "(deleted account)"
	noAccountLabel      = "(no account)"
)

// principalState is what is known of a principal a row names.
type principalState int

const (
	// principalUnmarked: it exists, it is the empty key (spend with no
	// principal at all), or it could not be checked. No mark.
	principalUnmarked principalState = iota
	// principalDeleted: it existed and was deleted.
	principalDeleted
	// principalMissing: nothing has it now (a user budget's email: as saved),
	// and no deletion of it is known.
	principalMissing
)

// accountMark is the label and flags of a user principal in state s.
func accountMark(s principalState) (label string, deleted, missing bool) {
	switch s {
	case principalDeleted:
		return deletedAccountLabel, true, false
	case principalMissing:
		return noAccountLabel, false, true
	case principalUnmarked:
	}
	return "", false, false
}

// keyNames snapshots key_id → name from the key store. nil when no key store
// is wired: the labels are then left empty rather than calling every key
// deleted.
func (h *Handlers) keyNames() map[string]string {
	if h.apiKeys == nil {
		return nil
	}
	return h.apiKeys.KeyNames()
}

// accountRoster is what a user principal is checked against.
type accountRoster struct {
	// emails is every account's email (normalized), enabled or not. nil when
	// the accounts could not be listed: nothing is then marked but the
	// account-id fallback.
	emails map[string]bool
	// deleted is every address the key store recorded an account deletion
	// under (apikeys.Manager.DeletedAccountEmails). Read only for an address
	// no account has: the marker is written before the deletion commits.
	deleted map[string]bool
}

// readAccountRoster reads the roster. A failed account lookup only costs the
// labels, so it is logged and the report still served.
func (h *Handlers) readAccountRoster(ctx context.Context) accountRoster {
	var r accountRoster
	if users, err := h.storage.Identity().List(ctx); err != nil {
		logging.From(ctx).Warn("listing accounts to name deleted ones failed", "err", safe.LogSafe(err.Error()))
	} else {
		r.emails = make(map[string]bool, len(users))
		for _, u := range users {
			r.emails[identity.NormalizeEmail(u.Email)] = true
		}
	}
	if h.apiKeys != nil {
		r.deleted = h.apiKeys.DeletedAccountEmails()
	}
	return r
}

// emailState says what is known of the account under an email: unmarked
// while an account has it (or the accounts could not be listed), deleted
// when the key store recorded an account deleted under it, missing
// otherwise.
func (r accountRoster) emailState(email string) principalState {
	key := identity.NormalizeEmail(email)
	switch {
	case key == "" || r.emails == nil || r.emails[key]:
		return principalUnmarked
	case r.deleted[key]:
		return principalDeleted
	}
	return principalMissing
}

// budgetUserState is emailState for a user budget's principal, which binds
// only to the account whose stored email it is exactly: the budget gate keys
// a create's user as accounts are keyed and matches the principal as saved
// (budget.Enforcer). A principal in another form of a live account's email —
// saved before #2125 checked principals, or a duplicate the identity merge
// left under its old form — binds to no account, bounds nothing and counts
// no spend, so it is missing, not that account's.
func (r accountRoster) budgetUserState(principal string) principalState {
	s := r.emailState(principal)
	if s == principalUnmarked && r.emails != nil && principal != "" && identity.NormalizeEmail(principal) != principal {
		return principalMissing
	}
	return s
}

// meterUserState says what is known of a user bucket key of the usage meters:
// an account's email, the id a deleted account's task spend falls back to
// (the usage SQL's COALESCE(u.email, created_by): a live account's bucket is
// its email, never a UUID, and created_by only ever names an account), the
// email a deleted account's chat spend stays under, an address that never
// had an account (a webhook trigger's notify_user), or "" (spend with no
// account). An account id is known deleted even without the account list.
func (r accountRoster) meterUserState(key string) principalState {
	if key == "" || (r.emails != nil && r.emails[identity.NormalizeEmail(key)]) {
		return principalUnmarked
	}
	if _, err := uuid.Parse(key); err == nil {
		return principalDeleted
	}
	return r.emailState(key)
}

// labelUsageBuckets names the buckets of a group_by=key or group_by=user
// report: a key bucket gets its key's name, or the deleted-key mark when the
// key store no longer has that key_id (a meter's key_id authenticated a task,
// so it was a key); a user bucket whose account is gone or was never there
// gets its mark (meterUserState). A live account's bucket is its email and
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
		roster := h.readAccountRoster(ctx)
		for i := range buckets {
			b := &buckets[i]
			if label, deleted, missing := accountMark(roster.meterUserState(b.Key)); label != "" {
				b.Label, b.PrincipalDeleted, b.PrincipalMissing = label, deleted, missing
			}
		}
	}
}

// labelBudgetPrincipals names the budgets table's principals the same way: a
// key budget's key name, and a mark on a budget whose key_id the key store
// does not have, or whose email no account has as saved. A budget's principal was typed in, not metered, so it is known
// deleted only on evidence: the key store recorded the deletion
// (DeletedKeyIDs, emailState), or, for a key, a task or iteration names the
// key_id as its creating key (MeteredKeyIDs, the usage report's own evidence,
// so the two tables agree on a key deleted before the key store kept the
// record). A budget saved before principals were checked on save (#2125) may
// name a key_id or email that never existed, or a live account's email in
// other capitals (budgetUserState), and gets the missing mark. A live
// account's budget needs no label (its email is the principal). A
// lookup that cannot run leaves the labels empty rather than failing the list.
func (h *Handlers) labelBudgetPrincipals(ctx context.Context, statuses []models.BudgetStatus) {
	var (
		names               map[string]string
		deletedKeys         map[string]bool
		roster              accountRoster
		haveKeys, haveUsers bool
		// unrecorded are the key budgets whose key is gone with no recorded
		// deletion: the metering is asked about all of them in one query.
		unrecorded []int
	)
	for i := range statuses {
		s := &statuses[i]
		switch s.Scope {
		case models.BudgetScopeKey:
			if !haveKeys {
				names, haveKeys = h.keyNames(), true
				if h.apiKeys != nil {
					deletedKeys = h.apiKeys.DeletedKeyIDs()
				}
			}
			switch name, ok := names[s.PrincipalID]; {
			case names == nil:
			case ok:
				s.PrincipalLabel = name
			case deletedKeys[s.PrincipalID]:
				s.PrincipalLabel, s.PrincipalDeleted = deletedKeyLabel, true
			default:
				unrecorded = append(unrecorded, i)
			}
		case models.BudgetScopeUser:
			if !haveUsers {
				roster, haveUsers = h.readAccountRoster(ctx), true
			}
			if label, deleted, missing := accountMark(roster.budgetUserState(s.PrincipalID)); label != "" {
				s.PrincipalLabel, s.PrincipalDeleted, s.PrincipalMissing = label, deleted, missing
			}
		}
	}
	if len(unrecorded) == 0 || h.storage == nil {
		return
	}
	ids := make([]string, len(unrecorded))
	for n, i := range unrecorded {
		ids[n] = statuses[i].PrincipalID
	}
	metered, err := h.goneKeys.metered(ctx, h.storage.MeteredKeyIDs, ids)
	if err != nil {
		logging.From(ctx).Warn("checking budgets' keys against the metering failed", "err", safe.LogSafe(err.Error()))
		return
	}
	for _, i := range unrecorded {
		s := &statuses[i]
		if metered[s.PrincipalID] {
			s.PrincipalLabel, s.PrincipalDeleted = deletedKeyLabel, true
		} else {
			s.PrincipalLabel, s.PrincipalMissing = missingKeyLabel, true
		}
	}
}

// goneKeyEvidence remembers, per key_id the key store no longer has and has
// no deletion record of, whether a task or task iteration names it as its
// creating key (MeteredKeyIDs). created_by_key_id is not indexed, so the
// lookup reads both tables. A key found named stays known to have been a
// key (a task deleted later does not undo that), and one found unnamed can
// gain no task — a gone key authenticates nothing, and its later tasks (a
// recurrence's next occurrence, a trigger run) are copies of a task that
// already names it — so each such key_id is looked up once per process
// rather than on every budgets list. A nil *goneKeyEvidence caches nothing.
type goneKeyEvidence struct {
	mu   sync.Mutex
	seen map[string]bool
}

func newGoneKeyEvidence() *goneKeyEvidence {
	return &goneKeyEvidence{seen: map[string]bool{}}
}

// metered answers for ids from the cache, asking lookup only about the ids
// it has not seen.
func (c *goneKeyEvidence) metered(ctx context.Context, lookup func(context.Context, []string) (map[string]bool, error), ids []string) (map[string]bool, error) {
	if c == nil {
		return lookup(ctx, ids)
	}
	out := make(map[string]bool, len(ids))
	var ask []string
	c.mu.Lock()
	for _, id := range ids {
		if v, ok := c.seen[id]; ok {
			out[id] = v
		} else {
			ask = append(ask, id)
		}
	}
	c.mu.Unlock()
	if len(ask) == 0 {
		return out, nil
	}
	got, err := lookup(ctx, ask)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ask {
		c.seen[id], out[id] = got[id], got[id]
	}
	return out, nil
}
