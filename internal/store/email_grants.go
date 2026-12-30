package store

// "Don't ask again" for an email's recipients (docs/EMAIL-GRANTS.md). A grant
// belongs to one chat and the owner who gave it. This file keeps the rules
// that need the database: who holds a grant, whether it still counts, and the
// daily limit, all decided in the transaction that records the send.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/emailgrant"
)

const (
	// EmailGrantDailyLimit is how many emails a chat's grants may let go in
	// any 24 hours. After that the card comes back.
	EmailGrantDailyLimit = 20
	emailGrantWindow     = 24 * time.Hour
	// EmailGrantHeldLimit is Approval.EmailGrantHeld of a card shown because
	// that limit was reached.
	EmailGrantHeldLimit = "limit"
)

// ErrEmailGrantNotAllowed: only the chat's owner, with an enabled account, may
// allow emails in it.
var ErrEmailGrantNotAllowed = errors.New("only the chat's owner can choose not to be asked again")

// EmailGrant is one address or domain a person allowed in one chat.
type EmailGrant struct {
	ID             string
	ConversationID string
	// ConversationTitle and ToolName are filled by ListEmailGrants only.
	ConversationTitle string
	ToolName          string
	emailgrant.Entry
	Seat      ApprovalSeat
	CreatedAt int64
}

// UsedEmailGrant is one grant on an email's receipt (Approval.EmailGrantJSON).
type UsedEmailGrant struct {
	ID string `json:"id"`
	emailgrant.Entry
}

// ParseUsedEmailGrants reads Approval.EmailGrantJSON; nil when there is none.
func ParseUsedEmailGrants(raw string) []UsedEmailGrant {
	var out []UsedEmailGrant
	if raw == "" || json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// lockEmailGrantOwnerTx takes the account and the chat, in the order every
// writer takes them, and reports whether user is an enabled account that owns
// the live chat. The account is held FOR SHARE: disabling it (which removes
// its grants) then happens before this transaction or after it.
func (s *Store) lockEmailGrantOwnerTx(ctx context.Context, tx *sql.Tx, user, convID string) (bool, error) {
	user = normalizeEmail(user)
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT enabled FROM core.users WHERE email = $1 FOR SHARE`, user).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var owner string
	err = tx.QueryRowContext(ctx,
		`SELECT user_email FROM chat.conversations WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, convID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && normalizeEmail(owner) == user, err
}

// EmailGrantChoice is what a person allowed with the approval of one email.
type EmailGrantChoice struct {
	Entries []emailgrant.Entry
	Private bool
}

// ClaimApprovalWithEmailGrant is the claim of an email card whose approver
// also chose not to be asked again: the claim ClaimApprovalEmailEdited or
// ClaimApprovalPrivate makes, with the grants in the same transaction, so
// neither can be there without the other. The card's own tool and connector
// account are what the grants cover. ErrEmailGrantNotAllowed leaves the card
// pending.
func (s *Store) ClaimApprovalWithEmailGrant(ctx context.Context, userEmail, approvalID, resultText, emailEditJSON string, private *bool, choice EmailGrantChoice) (bool, error) {
	if len(choice.Entries) == 0 {
		return false, errors.New("ClaimApprovalWithEmailGrant: nothing chosen")
	}
	var box sql.NullBool
	if private != nil {
		box = sql.NullBool{Bool: *private, Valid: true}
	}
	return s.claimApprovalTx(ctx, userEmail, approvalID, resultText, "", emailEditJSON, box, func(tx *sql.Tx, convID string) error {
		ok, err := s.lockEmailGrantOwnerTx(ctx, tx, userEmail, convID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrEmailGrantNotAllowed
		}
		for _, e := range choice.Entries {
			// Chosen again: the latest Private choice is the one that counts.
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO chat.email_grants (id, conversation_id, user_email, tool_name, mcp_server, mcp_account, kind, value, private, created_at)
				 SELECT $1, conversation_id, $3, tool_name, COALESCE(mcp_server, ''), COALESCE(mcp_account, ''), $4, $5, $6, $7
				   FROM chat.approvals WHERE id = $2
				 ON CONFLICT (conversation_id, user_email, tool_name, mcp_server, mcp_account, kind, value)
				 DO UPDATE SET private = EXCLUDED.private`,
				uuid.NewString(), approvalID, normalizeEmail(userEmail), e.Kind, e.Value, choice.Private, time.Now().Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

// EmailGrantSend is one email about to go out without a card.
type EmailGrantSend struct {
	ConversationID, UserEmail      string
	ToolName, ToolCallID, ArgsJSON string
	Seat                           ApprovalSeat
	Email                          emailgrant.Email
	// ResultText and CardJSON are the receipt's; the text opens with
	// NotifyRecordRunningPrefix, as every running record's does.
	ResultText, CardJSON string
	ExpiresAt            int64
}

const emailGrantQuery = `SELECT id, kind, value FROM chat.email_grants
	  WHERE conversation_id = $1 AND user_email = $2 AND tool_name = $3
	    AND mcp_server = $4 AND mcp_account = $5 AND private = $6
	  ORDER BY kind, value`

// emailGrantsFor reads the grants an email could rely on, and which of them
// cover it.
func emailGrantsFor(ctx context.Context, db interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, in EmailGrantSend) (used []UsedEmailGrant, covered bool, err error) {
	rows, err := db.QueryContext(ctx, emailGrantQuery,
		in.ConversationID, normalizeEmail(in.UserEmail), in.ToolName, in.Seat.Server, in.Seat.Account, in.Email.Private)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var grants []UsedEmailGrant
	var entries []emailgrant.Entry
	for rows.Next() {
		var g UsedEmailGrant
		if err := rows.Scan(&g.ID, &g.Kind, &g.Value); err != nil {
			return nil, false, err
		}
		grants, entries = append(grants, g), append(entries, g.Entry)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	indexes, covered := in.Email.CoveredBy(entries, in.UserEmail)
	for _, i := range indexes {
		used = append(used, grants[i])
	}
	return used, covered, nil
}

// EmailGrantsCover reports whether the chat's grants cover an email now. It
// decides nothing: ClaimEmailGrantSend does, under the lock. It spares the
// work before that for the many emails no grant is about.
func (s *Store) EmailGrantsCover(ctx context.Context, in EmailGrantSend) (bool, error) {
	_, covered, err := emailGrantsFor(ctx, s.db, in)
	return covered, err
}

// ClaimEmailGrantSend lets an email go without a card when the chat's grants
// cover it, and writes its receipt: an approval already resolved as a running
// record, naming the grants. Everything is read under the chat's row lock, in
// that transaction: that the person still owns the chat and is enabled, the
// grants as they are now (one removed a moment ago no longer counts), and the
// day's count, so two sends at once cannot both be the last allowed.
//
// A nil approval means the card is needed; held says why when the grants did
// cover the email (EmailGrantHeldLimit). An approval beside an error is a
// receipt that may or may not have been written: the call must not run, and
// the caller settles it.
func (s *Store) ClaimEmailGrantSend(ctx context.Context, in EmailGrantSend) (_ *Approval, held string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err := s.lockEmailGrantOwnerTx(ctx, tx, in.UserEmail, in.ConversationID)
	if err != nil || !ok || in.Seat.Server == "" {
		return nil, "", err
	}
	receipt, covered, err := emailGrantsFor(ctx, tx, in)
	if err != nil {
		return nil, "", err
	}
	if !covered {
		return nil, "", nil
	}
	now := time.Now()
	// An email that was refused before it ran is not one that went.
	var sent int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM chat.approvals
		  WHERE conversation_id = $1 AND email_grant_json IS NOT NULL AND created_at > $2
		    AND NOT starts_with(result_text, $3)`,
		in.ConversationID, now.Add(-emailGrantWindow).Unix(), NotifyRecordRefusedPrefix).Scan(&sent); err != nil {
		return nil, "", err
	}
	if sent >= EmailGrantDailyLimit {
		return nil, EmailGrantHeldLimit, nil
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return nil, "", err
	}
	a := &Approval{
		ID: uuid.NewString(), ConversationID: in.ConversationID, UserEmail: in.UserEmail,
		ToolName: in.ToolName, ToolCallID: in.ToolCallID, ArgsJSON: in.ArgsJSON,
		Status: approvalStatusApproved, ResultText: in.ResultText, CardJSON: in.CardJSON,
		CreatedAt: now.Unix(), ResolvedAt: now.Unix(), ExpiresAt: in.ExpiresAt,
		MCPServer: in.Seat.Server, MCPAccount: in.Seat.Account, EmailGrantJSON: string(raw),
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO chat.approvals (id, conversation_id, user_email, tool_name, tool_call_id, args_json, status, result_text,
		        created_at, resolved_at, expires_at, mcp_server, mcp_account, card_json, email_grant_json)
		 VALUES ($1, $2, $3, $4, $5, $6, 'approved', $7, $8, $8, NULLIF($9, 0), $10, $11, NULLIF($12, ''), $13)`,
		a.ID, a.ConversationID, a.UserEmail, a.ToolName, a.ToolCallID, a.ArgsJSON, a.ResultText,
		a.CreatedAt, a.ExpiresAt, a.MCPServer, a.MCPAccount, a.CardJSON, a.EmailGrantJSON); err != nil {
		return nil, "", err
	}
	return a, "", tx.Commit()
}

// SetApprovalEmailGrantHeld records on a pending card why the chat's grants
// did not let its email go.
func (s *Store) SetApprovalEmailGrantHeld(ctx context.Context, userEmail, approvalID, held string) (bool, error) {
	return s.setPendingApprovalColumn(ctx, "email_grant_held", userEmail, approvalID, held)
}

// ListEmailGrants is every grant the person holds that can still be used: in
// chats that are theirs and not deleted.
func (s *Store) ListEmailGrants(ctx context.Context, userEmail string) ([]EmailGrant, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT g.id, g.conversation_id, c.title, g.tool_name, g.kind, g.value, g.mcp_server, g.mcp_account, g.created_at
		   FROM chat.email_grants g JOIN chat.conversations c ON c.id = g.conversation_id
		  WHERE g.user_email = $1 AND c.user_email = $1 AND c.deleted_at IS NULL
		  ORDER BY c.updated_at DESC, g.conversation_id, g.kind, g.value, g.id`, normalizeEmail(userEmail))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EmailGrant{}
	for rows.Next() {
		var g EmailGrant
		if err := rows.Scan(&g.ID, &g.ConversationID, &g.ConversationTitle, &g.ToolName, &g.Kind, &g.Value,
			&g.Seat.Server, &g.Seat.Account, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// RemoveEmailGrant deletes one of the person's grants. It waits for a send
// that is using it, so once it returns no later email relies on the grant.
func (s *Store) RemoveEmailGrant(ctx context.Context, userEmail, id string) (*EmailGrant, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var g EmailGrant
	err = tx.QueryRowContext(ctx,
		`SELECT id, conversation_id FROM chat.email_grants WHERE id = $1 AND user_email = $2`,
		id, normalizeEmail(userEmail)).Scan(&g.ID, &g.ConversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM chat.conversations WHERE id = $1 FOR UPDATE`, g.ConversationID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat.email_grants WHERE id = $1`, g.ID); err != nil {
		return nil, err
	}
	return &g, tx.Commit()
}

// NoticeEmailGrantsEnded is the UI-only notice kind written into a chat whose
// grants ended without its owner asking for it.
const NoticeEmailGrantsEnded = "email_grants_ended"

// dropChatEmailGrantsTx removes every grant of a chat: it changed owner, came
// back from the recycle bin, or an administrator rewrote or renamed a patrol in
// it. The
// person allowed emails for the chat as it was. It reports whether there were
// any.
func dropChatEmailGrantsTx(ctx context.Context, tx *sql.Tx, convID string) (bool, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM chat.email_grants WHERE conversation_id = $1`, convID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// endEmailGrantsByAdminTx ends a chat's grants after an administrator rewrote
// or renamed a patrol in it, and tells the owner in the chat. The notice does not depend
// on whether the administrator announced the edit: the owner has to learn why
// their emails ask again.
func (s *Store) endEmailGrantsByAdminTx(ctx context.Context, tx *sql.Tx, convID string) error {
	ended, err := dropChatEmailGrantsTx(ctx, tx, convID)
	if err != nil || !ended {
		return err
	}
	return s.appendNoticeTx(ctx, tx, convID, NoticeEmailGrantsEnded,
		"Emails in this chat ask again before they are sent. An administrator changed the instructions of a patrol here, and that ended the choices you made not to be asked.")
}
