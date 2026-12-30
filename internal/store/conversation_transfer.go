package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ElcanoTek/fleet/internal/pgtext"
)

// Handing a chat to another person (docs/CHAT-TRANSFER.md).

var (
	// ErrTransferTarget is returned when the person named cannot take a chat:
	// no account here, a disabled one, a read-only viewer, or the owner
	// themselves.
	ErrTransferTarget = errors.New("that person can't take this chat: they need an active Fleet account that can chat")
	// ErrTransferNotAllowed is returned for a chat that cannot change hands:
	// an archived one or a Lockdown one.
	ErrTransferNotAllowed = errors.New("an archived or Lockdown chat can't be transferred")
)

// ConversationTransfer reports what TransferConversation did.
type ConversationTransfer struct {
	Conversation *Conversation
	FromEmail    string
	ToEmail      string
	// PatrolsMoved is how many of the previous owner's patrols and timers in
	// the chat now belong to the new owner; PatrolsPaused is how many of the
	// new owner's patrols in the chat (moved, or theirs already) were running
	// and are now paused.
	PatrolsMoved  int
	PatrolsPaused int
}

// TransferConversation makes toEmail the owner of ownerEmail's conversation,
// in one transaction:
//
//   - The chat becomes private to its new owner. Team sharing, Multiplayer
//     mode with its participant lists, and the public link are the previous
//     owner's decisions about their audience, so none of them carries over;
//     the new owner shares it again as they see fit.
//
//   - What was the previous owner's own arrangement is reset: pin, labels,
//     project filing, connector account choices, and the approval mode (back
//     to Manual — Auto-approve and Autonomous are each owner's own call).
//
//   - The previous owner's patrols and timers in the chat move to the new
//     owner and are PAUSED, as are any the new owner already had in it. A patrol runs with its owner's connectors, so it
//     starts again only when the new owner resumes it. A fire in flight is
//     revoked, every input in the chat that has not started is cancelled
//     (queued, or claimed by a drain and not launched yet), and every
//     approval card armed to resume the task once settled is disarmed.
//
//   - The transcript is now someone else's text to its owner
//     (outside_input, ADR-0129).
//
// The transcript, the workspace files and the chat's persona and model are
// untouched. Other people's patrols in the chat are not moved; the caller
// reconciles them (and any running turn) with the chat's new, private
// audience. The target must be an enabled, non-viewer account.
func (s *Store) TransferConversation(ctx context.Context, ownerEmail, convID, toEmail string) (*ConversationTransfer, error) {
	from := normalizeEmail(ownerEmail)
	to, ok := pgtext.CheckedEmail(toEmail) // the target is an identity entering here
	if !ok || to == "" || to == from {
		return nil, ErrTransferTarget
	}
	now := time.Now().Unix()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		archivedAt sql.NullInt64
		lockdown   bool
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT archived_at, lockdown FROM conversations
		  WHERE id = $1 AND user_email = $2 AND deleted_at IS NULL
		    FOR UPDATE`, convID, from,
	).Scan(&archivedAt, &lockdown); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConversationNotFound
		}
		return nil, err
	}
	if archivedAt.Valid || lockdown {
		return nil, ErrTransferNotAllowed
	}
	// FOR SHARE: a concurrent disable or delete of the target waits, or has
	// already happened and is refused here.
	var one int
	if err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM core.users WHERE email = $1 AND enabled = TRUE AND role <> 'viewer' FOR SHARE`, to,
	).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTransferTarget
		}
		return nil, err
	}

	// The updated row is read back inside the transaction: once it commits,
	// the caller must be told so with the conversation in hand, whatever has
	// happened to its request since (see the handler's post-commit work).
	conv, err := scanConversation(tx.QueryRowContext(ctx, `
		UPDATE conversations SET
			user_email = $1,
			pinned = FALSE,
			labels = '{}',
			project_id = NULL,
			share_token = NULL, shared_at = NULL, share_expires_at = NULL,
			`+unshareConversationSet+`,
			multiplayer_participants = '[]', multiplayer_excluded = '[]',
			mcp_accounts = '{}',
			auto_approve = FALSE, approval_mode = 'manual',
			approval_timeout_seconds = NULL,
			outside_input = TRUE,
			updated_at = $2
		WHERE id = $3
		RETURNING `+conversationColumns, to, now, convID))
	if err != nil {
		return nil, err
	}

	// Other people's pins on the chat (migration 0204) go with the transfer:
	// it is shared with nobody now, and the new owner's own row would
	// otherwise sit unseen behind the chat's own pin, counted against their
	// cap and beyond the reach of Unpin.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM chat.shared_conversation_pins WHERE conversation_id = $1`, convID); err != nil {
		return nil, err
	}

	// "Don't ask again" was the previous owner's.
	if _, err := dropChatEmailGrantsTx(ctx, tx, convID); err != nil {
		return nil, err
	}

	out := &ConversationTransfer{Conversation: &conv, FromEmail: from, ToEmail: to}
	// Counted over both people: the new owner may already have patrols of
	// their own in the chat from taking part in it, and those are paused too.
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FILTER (WHERE user_email = $4), count(*) FILTER (WHERE status = $1)
		   FROM `+chatSchedulesTable+`
		  WHERE conversation_id = $3 AND user_email IN ($4, $5) AND status IN ($1, $2)`,
		ChatScheduleStatusActive, ChatScheduleStatusPaused, convID, from, to,
	).Scan(&out.PatrolsMoved, &out.PatrolsPaused); err != nil {
		return nil, err
	}
	// Pausing also revokes a fire in flight, as a pause from the Patrol bar
	// does (UpdateChatSchedule): it settles to nothing.
	if _, err := tx.ExecContext(ctx, `
		UPDATE `+chatSchedulesTable+` SET
			user_email = $1,
			status = $3,
			lease_owner = NULL, lease_expires_at = NULL, fire_id = NULL,
			fire_trigger = NULL, fire_run_number = NULL, fire_failures = 0,
			last_result = CASE WHEN last_result = 'problem' THEN '' ELSE last_result END,
			last_cause = CASE WHEN last_result = 'problem' THEN '' ELSE last_cause END,
			last_detail = '',
			`+clearPatrolStreakSQL+`,
			updated_at = $4
		WHERE conversation_id = $5 AND user_email IN ($6, $1) AND status IN ($2, $3)`,
		to, ChatScheduleStatusActive, ChatScheduleStatusPaused, now, convID, from,
	); err != nil {
		return nil, err
	}
	// How the runs ended for the previous owner is not news to the new one: the
	// streak, its alert and a problem with the previous owner's connectors went
	// with the update above, and the connectors' names go from the history.
	if _, err := tx.ExecContext(ctx, `
		UPDATE `+patrolResultsTable+` SET detail = ''
		 WHERE detail <> '' AND schedule_id IN
		       (SELECT id FROM `+chatSchedulesTable+`
		         WHERE conversation_id = $1 AND user_email = $2 AND status IN ($3, $4))`,
		convID, to, ChatScheduleStatusActive, ChatScheduleStatusPaused,
	); err != nil {
		return nil, err
	}
	// Nothing queued by the previous audience runs in the new owner's chat,
	// the new owner's own inputs from taking part in it included: a waiting
	// input, and one a drain has already claimed but not started. The chat
	// is idle (the caller refuses a transfer while a turn runs), but a drain
	// that claimed an input just before is not a turn yet; left 'running',
	// its launch would find the chat its sender's own once the transfer
	// ended and start it on their connectors.
	if err := cancelUnstartedInputsTx(ctx, tx, convID, now); err != nil {
		return nil, err
	}
	// Nor does a turn fleet would start on its own once an approval card is
	// settled (docs/RESUME-AFTER-APPROVAL.md): an armed card is an input not
	// queued yet. Every one in the chat is dropped, settled or still waiting,
	// the new owner's own from taking part in the chat included, as the
	// queue above is cancelled whoever queued it. A waiting card is still
	// there to decide; deciding it starts no turn.
	if _, err := tx.ExecContext(ctx,
		`UPDATE approvals SET resume_state = 'dropped'
		  WHERE conversation_id = $1 AND resume_state = 'armed'`, convID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}
