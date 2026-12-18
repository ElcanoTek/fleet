package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Per-user approval alert preferences (migration 0220): lets any individual
// mute all direct-MCP approval alerts or mute specific workspace rules for
// themselves without affecting other people. Absence of a row means nothing
// is muted.

const maxUserMutedAlertRules = 100

// UserApprovalAlertPrefs holds one user's opt-out state for approval alerts.
type UserApprovalAlertPrefs struct {
	Muted      bool     `json:"muted"`
	MutedRules []string `json:"muted_rules"`
	UpdatedAt  int64    `json:"updated_at,omitempty"`
}

// IsRuleMuted reports whether the user has muted all approval alerts or the
// named rule specifically.
func (p UserApprovalAlertPrefs) IsRuleMuted(ruleName string) bool {
	if p.Muted {
		return true
	}
	return slices.Contains(p.MutedRules, strings.TrimSpace(ruleName))
}

// GetUserApprovalAlertPrefs returns the user's approval alert preferences, or
// an unmuted zero value when the user has not saved any preference yet.
func (s *Store) GetUserApprovalAlertPrefs(ctx context.Context, userEmail string) (UserApprovalAlertPrefs, error) {
	email := normalizeEmail(userEmail)
	if s == nil || s.db == nil || email == "" {
		return UserApprovalAlertPrefs{MutedRules: []string{}}, nil
	}
	var muted bool
	var rawRules []byte
	var updatedAt int64
	err := s.db.QueryRowContext(ctx,
		`SELECT muted, muted_rules, updated_at FROM chat.user_approval_alert_prefs WHERE user_email = $1`,
		email,
	).Scan(&muted, &rawRules, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UserApprovalAlertPrefs{MutedRules: []string{}}, nil
	}
	if err != nil {
		return UserApprovalAlertPrefs{}, fmt.Errorf("read user approval alert prefs: %w", err)
	}
	var rules []string
	if len(rawRules) > 0 {
		if uerr := json.Unmarshal(rawRules, &rules); uerr != nil {
			rules = nil
		}
	}
	if rules == nil {
		rules = []string{}
	}
	return UserApprovalAlertPrefs{
		Muted:      muted,
		MutedRules: rules,
		UpdatedAt:  updatedAt,
	}, nil
}

// SetUserApprovalAlertPrefs persists the user's approval alert mute settings.
func (s *Store) SetUserApprovalAlertPrefs(ctx context.Context, userEmail string, muted bool, mutedRules []string) (UserApprovalAlertPrefs, error) {
	email := normalizeEmail(userEmail)
	if email == "" {
		return UserApprovalAlertPrefs{}, errors.New("approval alert prefs: user_email is required")
	}
	clean := make([]string, 0, len(mutedRules))
	seen := make(map[string]bool, len(mutedRules))
	for _, r := range mutedRules {
		name := strings.TrimSpace(r)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		clean = append(clean, name)
		if len(clean) >= maxUserMutedAlertRules {
			break
		}
	}
	rawRules, err := json.Marshal(clean)
	if err != nil {
		return UserApprovalAlertPrefs{}, fmt.Errorf("marshal muted_rules: %w", err)
	}
	now := time.Now().Unix()
	err = s.withAccountRow(ctx, email, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO chat.user_approval_alert_prefs (user_email, muted, muted_rules, updated_at)
			VALUES ($1, $2, $3::jsonb, $4)
			ON CONFLICT (user_email) DO UPDATE
			SET muted = EXCLUDED.muted, muted_rules = EXCLUDED.muted_rules, updated_at = EXCLUDED.updated_at`,
			email, muted, string(rawRules), now,
		)
		return err
	})
	if err != nil {
		return UserApprovalAlertPrefs{}, fmt.Errorf("write user approval alert prefs: %w", err)
	}
	return UserApprovalAlertPrefs{
		Muted:      muted,
		MutedRules: clean,
		UpdatedAt:  now,
	}, nil
}
