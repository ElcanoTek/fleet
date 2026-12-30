package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// The notification that a long reply finished (docs/PUSH-NOTIFICATIONS.md).

// ReplyAlertDue reports whether userEmail should be told now that the reply
// that finished in convID at finishedAtMs is there: they have not looked at it
// since (its Ready mark stands), no approval card of theirs waits in the chat
// (that sent a notification of its own), and they left these alerts on.
func (s *Store) ReplyAlertDue(ctx context.Context, userEmail, convID string, finishedAtMs int64) (bool, error) {
	var due bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM chat.ready_replies
		                 WHERE user_email = $1 AND conversation_id = $2 AND finished_at = $3)
		    AND NOT EXISTS (SELECT 1 FROM approvals
		                     WHERE conversation_id = $2 AND LOWER(user_email) = LOWER($1) AND status = 'pending'
		                       AND tool_name NOT IN ('preview_email', 'suggest_advanced_model'))
		    AND NOT EXISTS (SELECT 1 FROM chat.user_approval_alert_prefs
		                     WHERE user_email = $4 AND reply_alerts_muted)`,
		userEmail, convID, finishedAtMs, normalizeEmail(userEmail)).Scan(&due)
	return due, err
}

// ReplyAlertsMuted reports whether userEmail turned the alert off (Settings →
// General → Long replies).
func (s *Store) ReplyAlertsMuted(ctx context.Context, userEmail string) (bool, error) {
	var muted bool
	err := s.db.QueryRowContext(ctx,
		`SELECT reply_alerts_muted FROM chat.user_approval_alert_prefs WHERE user_email = $1`,
		normalizeEmail(userEmail)).Scan(&muted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return muted, err
}

// SetReplyAlertsMuted saves that choice, beside the other alert choices and
// without touching them.
func (s *Store) SetReplyAlertsMuted(ctx context.Context, userEmail string, muted bool) error {
	email := normalizeEmail(userEmail)
	if email == "" {
		return errors.New("reply alert prefs: user_email is required")
	}
	return s.withAccountRow(ctx, email, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO chat.user_approval_alert_prefs (user_email, muted, muted_rules, updated_at, reply_alerts_muted)
			 VALUES ($1, FALSE, '[]'::jsonb, $2, $3)
			 ON CONFLICT (user_email) DO UPDATE
			    SET reply_alerts_muted = EXCLUDED.reply_alerts_muted, updated_at = EXCLUDED.updated_at`,
			email, time.Now().Unix(), muted)
		return err
	})
}
