package httpapi

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// Chat-wide decisions ("approve/deny for this chat", SessionApprovalRegistry)
// are revoked in one place, revokeChatWideDecisions, and every change to who
// may act in a chat calls it:
//
//   - the Multiplayer roster and switch, exclusions, sharing a chat with the
//     team or taking it back, and archiving (enforceMultiplayerRevocation,
//     which every one of those paths runs, and reconcileAllMultiplayerAccess
//     for the indirect ones: project, team and account changes);
//   - a chat binned, deleted, purged or swept by retention (Gone);
//   - an account's Fleet access revoked, its role made viewer, or the account
//     disabled or deleted, in this process (Accounts and Lost) or by the CLI
//     in another (the maintenance pass, sweepRetention, reconciles every chat
//     holding a decision, and a decision is checked again when it is used:
//     mayUseChatWideApproval).
//
// It reconciles against the stored state, not against what the caller
// thinks changed: each person holding a decision in a chat, recorded or in
// flight (a pending SessionDecisionClaim), keeps it only if mayDecideInChat
// says they may decide there now. A caller that knows who lost access also
// names them (Lost, Gone), because the stored state can already read as
// restored by the time this runs (a chat restored from the bin, a person
// re-added), and a decision made before a revocation must not survive it.

// chatAccessChange says what changed, for revokeChatWideDecisions.
type chatAccessChange struct {
	// Chats may have changed audience: every holder of a decision in each is
	// checked against the stored state (mayDecideInChat).
	Chats []string
	// Gone are chats nobody may decide in any more (binned, deleted, purged,
	// swept): every decision in them goes.
	Gone []string
	// Lost names, per chat, the people the change took access from; the chat
	// "" means every chat. Their decisions go whatever the state reads by now.
	Lost map[string][]string
	// Accounts had their Fleet access or role changed: every chat where one of
	// them holds a decision is checked.
	Accounts []string
}

// chatWideReconcileTimeout bounds the store reads one reconcile makes. It is
// detached from the caller's request: a change has already committed, and a
// cancelled read would only forget more (a failed check forgets).
const chatWideReconcileTimeout = 5 * time.Second

// revokeChatWideDecisions is the one place chat-wide decisions are revoked
// (see the comment at the top of this file). A decision it drops while still
// in flight is revoked, so the approved call records nothing when it ends.
// Forgetting too much only costs the person a card the next time; keeping too
// much auto-approves for someone who lost access, so a failed check forgets.
func (s *Server) revokeChatWideDecisions(ctx context.Context, ch chatAccessChange) {
	reg := s.sessionApprovals
	if reg == nil {
		return
	}
	gone := map[string]bool{}
	for _, id := range ch.Gone {
		if id = strings.TrimSpace(id); id != "" {
			reg.Forget(id)
			gone[id] = true
		}
	}
	for convID, users := range ch.Lost {
		for _, u := range users {
			if convID == "" {
				reg.ForgetUser(u)
			} else {
				reg.ForgetUserIn(convID, u)
			}
		}
	}
	chats := slices.Clone(ch.Chats)
	if len(ch.Accounts) > 0 {
		chats = append(chats, reg.ConvIDs(ch.Accounts...)...)
	}
	if len(chats) == 0 {
		return
	}
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatWideReconcileTimeout)
	defer cancel()
	seen := map[string]bool{}
	for _, convID := range chats {
		convID = strings.TrimSpace(convID)
		if convID == "" || seen[convID] || gone[convID] {
			continue
		}
		seen[convID] = true
		for _, user := range reg.Holders(convID) {
			ok, err := s.mayDecideInChat(qctx, user, convID)
			if err != nil {
				logging.From(ctx).Warn("chat-wide decisions: access check failed; the decisions are forgotten", "conv_id", safe.LogSafe(convID), "user", safe.LogSafe(user), "err", safe.LogSafe(err.Error()))
			}
			if err != nil || !ok {
				reg.ForgetUserIn(convID, user)
			}
		}
	}
}

// reconcileEveryChatWideDecision checks every chat holding a decision: what
// the maintenance pass runs for the changes this process never sees (the
// CLI's role and account changes, retention's sweep).
func (s *Server) reconcileEveryChatWideDecision(ctx context.Context) {
	s.revokeChatWideDecisions(ctx, chatAccessChange{Chats: s.sessionApprovals.ConvIDs()})
}

// mayDecideInChat reports whether user may make, keep or use a chat-wide
// decision in convID now: the chat's owner, or one of its active Multiplayer
// participants (getOwnedOrMultiplayerConversation: the chat not deleted, and
// for a participant not archived, not locked down, and their account enabled
// and not a viewer), whose account may decide (accountMayDecide, which the
// owner lookup does not check).
func (s *Server) mayDecideInChat(ctx context.Context, user, convID string) (bool, error) {
	conv, err := s.chatUserMayDecideIn(ctx, user, convID)
	return conv != nil, err
}

// chatUserMayDecideIn is mayDecideInChat returning the chat, nil when user may
// not decide in it.
func (s *Server) chatUserMayDecideIn(ctx context.Context, user, convID string) (*store.Conversation, error) {
	if s.store == nil || strings.TrimSpace(user) == "" {
		return nil, nil
	}
	conv, err := s.getOwnedOrMultiplayerConversation(ctx, user, convID)
	if err != nil || conv == nil {
		return nil, err
	}
	if ok, err := s.accountMayDecide(ctx, user); err != nil || !ok {
		return nil, err
	}
	return conv, nil
}

// mayUseChatWideApproval reports whether user's "approve for this chat"
// decision in convID may approve a call now (mayDecideInChat). One that may
// not is forgotten, so it cannot approve again once access comes back; a
// failed check only withholds it (the call stages a card).
func (s *Server) mayUseChatWideApproval(ctx context.Context, user, convID string) bool {
	ok, err := s.mayDecideInChat(ctx, user, convID)
	if err != nil {
		logging.From(ctx).Warn("chat-wide decisions: access check failed; the call stages a card", "conv_id", safe.LogSafe(convID), "user", safe.LogSafe(user), "err", safe.LogSafe(err.Error()))
		return false
	}
	if !ok {
		s.revokeChatWideDecisions(ctx, chatAccessChange{Lost: map[string][]string{convID: {user}}})
	}
	return ok
}

// lostAccess lists the candidates not in allowed: the people a revocation
// found without access, for chatAccessChange.Lost.
func lostAccess(candidates, allowed map[string]bool) []string {
	var out []string
	for e := range candidates {
		if e != "" && !allowed[e] {
			out = append(out, e)
		}
	}
	slices.Sort(out)
	return out
}
