package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Approval cards answered from a chat app (docs/SLACK-APPROVALS.md, ADR-0137):
// who is linked to which chat-app identity, the single-use codes that link
// them, and the messages sent about cards. Nothing here knows Slack: `channel`
// names the app, and the app's own ids are opaque strings.

var (
	// ErrMessengerCodeInvalid: the code is wrong, used, or too old.
	ErrMessengerCodeInvalid = errors.New("messenger link: the code is not valid")
	// ErrMessengerAccountLinked: the fleet account already has an identity in
	// this app; it must be unlinked first.
	ErrMessengerAccountLinked = errors.New("messenger link: the account is already linked")
	// ErrMessengerMemberLinked: the chat-app identity already answers for
	// another fleet account.
	ErrMessengerMemberLinked = errors.New("messenger link: the chat user is linked to another account")
)

// MessengerLink ties one chat-app identity to one fleet account.
type MessengerLink struct {
	Channel     string
	WorkspaceID string
	MemberID    string
	UserEmail   string
	// AccountID is core.users.id when the link was made. A later account
	// under the same address has another id and is never acted for.
	AccountID     string
	MemberName    string
	WorkspaceName string
	// Address is what the app needs to reach the member beside the two ids;
	// opaque, and empty for an app that needs nothing more (Slack).
	Address   string
	Language  string
	Muted     bool
	CreatedAt int64
}

const messengerLinkCols = `l.channel, l.workspace_id, l.member_id, l.user_email, l.account_id, l.member_name,
	l.workspace_name, l.address, l.language, l.muted, l.created_at`

func scanMessengerLink(row rowScanner) (*MessengerLink, error) {
	var l MessengerLink
	err := row.Scan(&l.Channel, &l.WorkspaceID, &l.MemberID, &l.UserEmail, &l.AccountID, &l.MemberName,
		&l.WorkspaceName, &l.Address, &l.Language, &l.Muted, &l.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// messengerLinkLive joins a link to the account it was made for: the same
// account (by id, not only by address), still enabled. Every read that lets a
// link do something goes through it.
const messengerLinkLive = ` FROM chat.messenger_links l
	JOIN core.users u ON u.email = l.user_email AND u.id::text = l.account_id AND u.enabled`

// MessengerLinkForAccount returns the account's live link in channel, or nil.
func (s *Store) MessengerLinkForAccount(ctx context.Context, channel, userEmail string) (*MessengerLink, error) {
	return scanMessengerLink(s.db.QueryRowContext(ctx,
		`SELECT `+messengerLinkCols+messengerLinkLive+` WHERE l.channel = $1 AND l.user_email = $2`,
		channel, normalizeEmail(userEmail)))
}

// MessengerLinkForMember returns the live link of a chat-app identity, or nil.
func (s *Store) MessengerLinkForMember(ctx context.Context, channel, workspaceID, memberID string) (*MessengerLink, error) {
	return scanMessengerLink(s.db.QueryRowContext(ctx,
		`SELECT `+messengerLinkCols+messengerLinkLive+` WHERE l.channel = $1 AND l.workspace_id = $2 AND l.member_id = $3`,
		channel, workspaceID, memberID))
}

// CreateMessengerLinkCode stores the hash of a new linking code for the
// account, replacing any earlier one. workspaceID is the workspace fleet is
// connected to now: a link there is refused (unlink first), one left from
// another workspace is not in the way.
func (s *Store) CreateMessengerLinkCode(ctx context.Context, channel, workspaceID, userEmail, codeHash, language string, expiresAt int64) error {
	email := normalizeEmail(userEmail)
	return s.withAccountRow(ctx, email, func(tx *sql.Tx) error {
		var linked bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM chat.messenger_links WHERE channel = $1 AND user_email = $2 AND workspace_id = $3)`,
			channel, email, workspaceID).Scan(&linked); err != nil {
			return err
		}
		if linked {
			return ErrMessengerAccountLinked
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO chat.messenger_link_codes (channel, user_email, code_hash, language, expires_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (channel, user_email) DO UPDATE
			SET code_hash = EXCLUDED.code_hash, language = EXCLUDED.language, expires_at = EXCLUDED.expires_at`,
			channel, email, codeHash, language, expiresAt)
		return err
	})
}

// MessengerRedemption is one attempt to use a linking code from the chat app.
// The caller has already verified that the app vouches for the identity.
type MessengerRedemption struct {
	Channel       string
	CodeHash      string
	WorkspaceID   string
	WorkspaceName string
	MemberID      string
	MemberName    string
	Address       string
}

// RedeemMessengerLinkCode uses a code once and links the identity to the
// account that asked for it. The code is deleted in the same transaction that
// writes the link, so two redemptions of one code cannot both succeed. A
// refusal (ErrMessengerMemberLinked) leaves the code usable.
func (s *Store) RedeemMessengerLinkCode(ctx context.Context, r MessengerRedemption) (*MessengerLink, error) {
	var email string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_email FROM chat.messenger_link_codes WHERE channel = $1 AND code_hash = $2`,
		r.Channel, r.CodeHash).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMessengerCodeInvalid
	}
	if err != nil {
		return nil, err
	}
	var link *MessengerLink
	err = s.withAccountRow(ctx, email, func(tx *sql.Tx) error {
		// FOR SHARE: disabling the account updates this row and then ends its
		// links, so either it sees this link or this sees the account disabled.
		var accountID string
		var enabled bool
		if err := tx.QueryRowContext(ctx, `SELECT id::text, enabled FROM core.users WHERE email = $1 FOR SHARE`, email).Scan(&accountID, &enabled); err != nil {
			return err
		}
		if !enabled {
			return ErrMessengerCodeInvalid
		}
		var language string
		err := tx.QueryRowContext(ctx, `
			DELETE FROM chat.messenger_link_codes
			 WHERE channel = $1 AND code_hash = $2 AND user_email = $3 AND expires_at > $4
			 RETURNING language`, r.Channel, r.CodeHash, email, time.Now().Unix()).Scan(&language)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMessengerCodeInvalid
		}
		if err != nil {
			return err
		}
		// A link to a workspace fleet is no longer connected to is replaced.
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM chat.messenger_links WHERE channel = $1 AND user_email = $2 AND workspace_id <> $3`,
			r.Channel, email, r.WorkspaceID); err != nil {
			return err
		}
		link = &MessengerLink{
			Channel: r.Channel, WorkspaceID: r.WorkspaceID, MemberID: r.MemberID, UserEmail: email, AccountID: accountID,
			MemberName: r.MemberName, WorkspaceName: r.WorkspaceName, Address: r.Address, Language: language,
			CreatedAt: time.Now().Unix(),
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO chat.messenger_links (channel, workspace_id, member_id, user_email, account_id, member_name, workspace_name, address, language, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT DO NOTHING`,
			link.Channel, link.WorkspaceID, link.MemberID, link.UserEmail, link.AccountID, link.MemberName,
			link.WorkspaceName, link.Address, link.Language, link.CreatedAt)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			return err
		}
		var memberTaken bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM chat.messenger_links WHERE channel = $1 AND workspace_id = $2 AND member_id = $3)`,
			link.Channel, link.WorkspaceID, link.MemberID).Scan(&memberTaken); err != nil {
			return err
		}
		if memberTaken {
			return ErrMessengerMemberLinked
		}
		return ErrMessengerAccountLinked
	})
	if errors.Is(err, ErrUserNotFound) {
		return nil, ErrMessengerCodeInvalid
	}
	if err != nil {
		return nil, err
	}
	return link, nil
}

// UpdateMessengerLink changes the account's mute switch and message language
// (nil leaves either as it is) and reports whether the account had a link.
func (s *Store) UpdateMessengerLink(ctx context.Context, channel, userEmail string, muted *bool, language *string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE chat.messenger_links SET muted = COALESCE($3::boolean, muted), language = COALESCE($4::text, language)
		 WHERE channel = $1 AND user_email = $2`, channel, normalizeEmail(userEmail), muted, language)
	return oneRowUpdated(res, err)
}

// DeleteMessengerLink ends the account's link and drops an unused code.
func (s *Store) DeleteMessengerLink(ctx context.Context, channel, userEmail string) (bool, error) {
	email := normalizeEmail(userEmail)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM chat.messenger_link_codes WHERE channel = $1 AND user_email = $2`, channel, email); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM chat.messenger_links WHERE channel = $1 AND user_email = $2`, channel, email)
	return oneRowUpdated(res, err)
}

// DeleteMessengerLinkForMember ends the link of a chat-app identity, whatever
// state its account is in: the identity's owner may always let go of it.
func (s *Store) DeleteMessengerLinkForMember(ctx context.Context, channel, workspaceID, memberID string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM chat.messenger_links WHERE channel = $1 AND workspace_id = $2 AND member_id = $3`,
		channel, workspaceID, memberID)
	return oneRowUpdated(res, err)
}

// endMessengerLinksTx removes an account's links and codes in the caller's
// transaction, for an account being disabled.
func endMessengerLinksTx(ctx context.Context, tx *sql.Tx, email string) error {
	for _, table := range []string{"chat.messenger_links", "chat.messenger_link_codes"} {
		//nolint:gosec // G202: table is one of the two literals above.
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_email = $1`, normalizeEmail(email)); err != nil {
			return fmt.Errorf("end chat app links: %w", err)
		}
	}
	return nil
}

// Approval message states.
const (
	ApprovalMessageQueued  = "queued"  // to be sent
	ApprovalMessageOpen    = "open"    // sent; the card waits
	ApprovalMessageRunning = "running" // shows "approved, running"
	ApprovalMessageClosed  = "closed"  // shows how the card ended
	ApprovalMessageFailed  = "failed"  // the app refused it for good
)

// ApprovalMessage is one chat-app message about one approval card.
type ApprovalMessage struct {
	ID          string
	Channel     string
	ApprovalID  string
	WorkspaceID string
	MemberID    string
	Language    string
	State       string
	// Place and MessageRef locate the sent message in the app.
	Place      string
	MessageRef string
	// AppID is the app that sent it, as the app named itself; a click must
	// come from the same one. Empty when the app did not say.
	AppID       string
	CanApprove  bool
	CanReject   bool
	ShownSHA256 string
	// ShowsContent: the message as last sent carries something of the request.
	ShowsContent bool
	LinkOnly     bool
	Note         string
	Dirty        bool
	IsCopy       bool
	Attempts     int
	NextAttempt  int64
	CreatedAt    int64

	// UserEmail is the linked account, filled by DueApprovalMessages only
	// while the link is live and the card is that account's own.
	UserEmail string
	// Address and Muted come from that link.
	Address string
	Muted   bool
}

const approvalMessageCols = `m.id, m.channel, m.approval_id, m.workspace_id, m.member_id, m.language, m.state, m.place,
	m.message_ref, m.app_id, m.can_approve, m.can_reject, m.shown_sha256, m.shows_content, m.link_only, m.note, m.dirty, m.is_copy,
	m.attempts, m.next_attempt_at, m.created_at`

func (m *ApprovalMessage) scanDest() []any {
	return []any{&m.ID, &m.Channel, &m.ApprovalID, &m.WorkspaceID, &m.MemberID, &m.Language, &m.State, &m.Place,
		&m.MessageRef, &m.AppID, &m.CanApprove, &m.CanReject, &m.ShownSHA256, &m.ShowsContent, &m.LinkOnly, &m.Note, &m.Dirty, &m.IsCopy,
		&m.Attempts, &m.NextAttempt, &m.CreatedAt}
}

// EnqueueApprovalMessages queues a message for every waiting card that should
// have one and does not: a pending card, staged after its person linked, whose
// link is live, not muted and in workspaceID. approvalID names one card
// (staging just finished writing it); "" picks up any card older than minAge,
// which is how a card a restart left unannounced still gets its message.
//
// preview_email and suggest_advanced_model wait for nobody
// (hasOutstandingApprovalsTx leaves them out for the same reason), so they get
// no message.
func (s *Store) EnqueueApprovalMessages(ctx context.Context, channel, workspaceID, approvalID string, minAge time.Duration) (int64, error) {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO chat.approval_messages (id, channel, approval_id, workspace_id, member_id, language, created_at, updated_at)
		SELECT gen_random_uuid()::text, l.channel, a.id, l.workspace_id, l.member_id, l.language, $3, $3`+
		messengerLinkLive+`
		  JOIN chat.approvals a ON LOWER(a.user_email) = l.user_email
		 WHERE l.channel = $1 AND l.workspace_id = $2 AND NOT l.muted
		   AND a.status = 'pending' AND a.created_at >= l.created_at
		   AND (a.expires_at IS NULL OR a.expires_at = 0 OR a.expires_at > $3)
		   AND a.tool_name NOT IN ('preview_email', 'suggest_advanced_model')
		   AND (a.id = $4 OR ($4 = '' AND a.created_at <= $5 AND a.created_at > $6))
		   AND NOT EXISTS (SELECT 1 FROM chat.approval_messages m WHERE m.channel = l.channel AND m.approval_id = a.id AND NOT m.is_copy)
		ON CONFLICT DO NOTHING`,
		channel, workspaceID, now, approvalID, now-int64(minAge/time.Second), now-approvalMessageCatchUp)
	return rowsUpdated(res, err)
}

// approvalMessageCatchUp bounds how old a card EnqueueApprovalMessages still
// announces on its own: unmuting must not bring a backlog of old cards.
const approvalMessageCatchUp = int64(3600)

// DueApprovalMessages returns the messages whose next step is due: one to
// send, or one that no longer shows what became of its card. Whether the card
// was settled in fleet, by its timeout, by a newer card or by deleting the
// chat makes no difference here, which is the point: no settlement path has to
// remember to tell the app.
func (s *Store) DueApprovalMessages(ctx context.Context, channel string, limit int) ([]ApprovalMessage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+approvalMessageCols+`, COALESCE(l.user_email, ''), COALESCE(l.address, ''), COALESCE(l.muted, FALSE)
		  FROM chat.approval_messages m
		  LEFT JOIN chat.approvals a ON a.id = m.approval_id
		  LEFT JOIN (SELECT `+messengerLinkCols+messengerLinkLive+`) l
		         ON l.channel = m.channel AND l.workspace_id = m.workspace_id AND l.member_id = m.member_id
		        AND l.user_email = LOWER(a.user_email)
		 WHERE m.channel = $1 AND m.next_attempt_at <= $2
		   AND (m.dirty
		     OR m.state = 'queued'
		     OR (m.state IN ('open', 'running') AND (a.id IS NULL OR l.user_email IS NULL))
		     OR (m.state = 'open' AND a.status <> 'pending')
		     OR (m.state = 'running' AND NOT (a.status = 'approved' AND a.is_err IS NULL AND a.result_text = $3)))
		 ORDER BY m.next_attempt_at, m.created_at, m.id
		 LIMIT $4`, channel, time.Now().Unix(), ApprovalExecutingSentinel, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ApprovalMessage
	for rows.Next() {
		var m ApprovalMessage
		if err := rows.Scan(append(m.scanDest(), &m.UserEmail, &m.Address, &m.Muted)...); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ApprovalMessageAccess names a message with content, whose content it is and
// who it was sent to.
type ApprovalMessageAccess struct {
	ID             string
	UserEmail      string
	ConversationID string
}

// ApprovalMessagesToRecheck returns the messages that still carry content
// although the chat may have been locked down, or closed to the person, since:
// all of them when every chat is locked down (lockdownOnly), otherwise those
// about a chat that is not simply the person's own, open one. Whether the
// person may still open it is the caller's to ask.
func (s *Store) ApprovalMessagesToRecheck(ctx context.Context, channel string, lockdownOnly bool) ([]ApprovalMessageAccess, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, a.user_email, a.conversation_id
		  FROM chat.approval_messages m
		  JOIN chat.approvals a ON a.id = m.approval_id
		  LEFT JOIN chat.conversations c ON c.id = a.conversation_id
		 WHERE m.channel = $1 AND m.state IN ('open', 'running') AND m.shows_content AND NOT m.dirty
		   AND ($2 OR c.id IS NULL OR c.lockdown OR c.deleted_at IS NOT NULL OR c.user_email <> a.user_email)`,
		channel, lockdownOnly)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ApprovalMessageAccess
	for rows.Next() {
		var m ApprovalMessageAccess
		if err := rows.Scan(&m.ID, &m.UserEmail, &m.ConversationID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RunningApprovalMessages returns the messages that say their call is still
// running, which is not a last word. Usually the row says when the call ended
// (DueApprovalMessages); a server that failed to write the outcome is the only
// one that knows, so it looks at these itself.
func (s *Store) RunningApprovalMessages(ctx context.Context, channel string) ([]ApprovalMessage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+approvalMessageCols+`, a.user_email
		  FROM chat.approval_messages m
		  JOIN chat.approvals a ON a.id = m.approval_id
		 WHERE m.channel = $1 AND m.state = 'running' AND NOT m.dirty`, channel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ApprovalMessage
	for rows.Next() {
		var m ApprovalMessage
		if err := rows.Scan(append(m.scanDest(), &m.UserEmail)...); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RedrawApprovalMessage asks for a message to be shown again. Unlike a click
// (MarkApprovalMessageDirty) it keeps the note and any wait the app asked for.
func (s *Store) RedrawApprovalMessage(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat.approval_messages SET dirty = TRUE WHERE id = $1`, id)
	return err
}

// GetApprovalMessage returns one message record, or nil.
func (s *Store) GetApprovalMessage(ctx context.Context, id string) (*ApprovalMessage, error) {
	var m ApprovalMessage
	err := s.db.QueryRowContext(ctx, `SELECT `+approvalMessageCols+` FROM chat.approval_messages m WHERE m.id = $1`, id).Scan(m.scanDest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ClearApprovalMessageDirty marks a message as being brought up to date. It
// runs before the card is read, so a click that lands meanwhile marks it again
// and is not lost.
func (s *Store) ClearApprovalMessageDirty(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat.approval_messages SET dirty = FALSE WHERE id = $1`, id)
	return err
}

// SaveApprovalMessage writes what the sender learned: the state, where the
// message is, what it shows and when to try again. It never clears dirty or
// touches note, which belong to clicks; it sets dirty when m.Dirty asks for
// another round.
func (s *Store) SaveApprovalMessage(ctx context.Context, m ApprovalMessage) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE chat.approval_messages
		   SET state = $2, place = $3, message_ref = $4, app_id = $5, can_approve = $6, can_reject = $7,
		       shown_sha256 = $8, link_only = $9, attempts = $10, next_attempt_at = $11, updated_at = $12,
		       dirty = dirty OR $13, shows_content = $14
		 WHERE id = $1`,
		m.ID, m.State, m.Place, m.MessageRef, m.AppID, m.CanApprove, m.CanReject,
		m.ShownSHA256, m.LinkOnly, m.Attempts, m.NextAttempt, time.Now().Unix(), m.Dirty, m.ShowsContent)
	return err
}

// MarkApprovalMessageDirty asks for the message to be shown again, with note
// (why the last click decided nothing; "" for none) while its card waits.
func (s *Store) MarkApprovalMessageDirty(ctx context.Context, id, note string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE chat.approval_messages SET dirty = TRUE, note = $2, next_attempt_at = 0, attempts = 0 WHERE id = $1 AND message_ref <> ''`,
		id, note)
	return err
}

// AddApprovalMessageCopy records a message fleet sent but has no record of at
// that place (a send whose answer was lost, or a record pruned since), learned
// from a click on it, so it is brought up to date like any other. of is the
// record the click named, nil when there is none; its card is then unknown and
// the copy only says so.
func (s *Store) AddApprovalMessageCopy(ctx context.Context, of *ApprovalMessage, channel, workspaceID, memberID, place, messageRef string) error {
	m := ApprovalMessage{Channel: channel, WorkspaceID: workspaceID, MemberID: memberID, Language: "en"}
	if of != nil {
		m = *of
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat.approval_messages (id, channel, approval_id, workspace_id, member_id, language, state, place, message_ref, app_id,
		                                    can_approve, can_reject, shown_sha256, link_only, dirty, is_copy, created_at, updated_at, shows_content)
		VALUES ($1, $2, $3, $4, $5, $6, 'open', $7, $8, $9, $10, $11, $12, $13, TRUE, TRUE, $14, $14, $15)
		ON CONFLICT (channel, place, message_ref) WHERE is_copy DO UPDATE SET dirty = TRUE, next_attempt_at = 0, attempts = 0`,
		uuid.NewString(), m.Channel, m.ApprovalID, m.WorkspaceID, m.MemberID, m.Language, place, messageRef, m.AppID,
		m.CanApprove, m.CanReject, m.ShownSHA256, m.LinkOnly, now, m.ShowsContent)
	return err
}

// PruneApprovalMessages deletes the records of messages that have been closed
// since before cutoff, and codes past their time.
func (s *Store) PruneApprovalMessages(ctx context.Context, cutoff time.Time) (int64, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM chat.messenger_link_codes WHERE expires_at < $1`, time.Now().Unix()); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM chat.approval_messages WHERE state IN ('closed', 'failed') AND NOT dirty AND updated_at < $1`, cutoff.Unix())
	return rowsUpdated(res, err)
}
