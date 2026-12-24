package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// UserMemoryPrefs is what one person lets fleet do with the memories it
// notices by itself (migration 0223). It says nothing about memories the
// person types, or asks the assistant to remember.
type UserMemoryPrefs struct {
	// AutoSuggest lets the post-turn extractor read what the person types.
	AutoSuggest bool `json:"auto_suggest"`
	// AutoSavePreferences lets it save a preference, constraint or identity
	// without a click (ADR-0128). On by default; the person can turn it off.
	AutoSavePreferences bool  `json:"auto_save_preferences"`
	UpdatedAt           int64 `json:"updated_at"`
}

// UserMemoryPrefsPatch changes the settings it names; nil leaves one as it is.
type UserMemoryPrefsPatch struct {
	AutoSuggest         *bool
	AutoSavePreferences *bool
}

// GetUserMemoryPrefs returns the person's settings, the defaults when they
// never saved any.
func (s *Store) GetUserMemoryPrefs(ctx context.Context, userEmail string) (UserMemoryPrefs, error) {
	prefs := UserMemoryPrefs{AutoSuggest: true, AutoSavePreferences: true}
	err := s.db.QueryRowContext(ctx,
		`SELECT auto_suggest, auto_save_preferences, updated_at FROM chat.user_memory_prefs WHERE user_email = $1`,
		normalizeEmail(userEmail),
	).Scan(&prefs.AutoSuggest, &prefs.AutoSavePreferences, &prefs.UpdatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return UserMemoryPrefs{}, fmt.Errorf("read user memory prefs: %w", err)
	}
	return prefs, nil
}

// SetUserMemoryPrefs applies patch in one statement, so two tabs changing
// different settings do not undo each other.
func (s *Store) SetUserMemoryPrefs(ctx context.Context, userEmail string, patch UserMemoryPrefsPatch) (UserMemoryPrefs, error) {
	var prefs UserMemoryPrefs
	err := s.withAccountRow(ctx, userEmail, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			INSERT INTO chat.user_memory_prefs AS p (user_email, auto_suggest, auto_save_preferences, updated_at)
			VALUES ($1, COALESCE($2::boolean, TRUE), COALESCE($3::boolean, TRUE), $4)
			ON CONFLICT (user_email) DO UPDATE SET
				auto_suggest = COALESCE($2::boolean, p.auto_suggest),
				auto_save_preferences = COALESCE($3::boolean, p.auto_save_preferences),
				updated_at = EXCLUDED.updated_at
			RETURNING auto_suggest, auto_save_preferences, updated_at`,
			normalizeEmail(userEmail), patch.AutoSuggest, patch.AutoSavePreferences, time.Now().Unix(),
		).Scan(&prefs.AutoSuggest, &prefs.AutoSavePreferences, &prefs.UpdatedAt)
	})
	if err != nil {
		return UserMemoryPrefs{}, fmt.Errorf("write user memory prefs: %w", err)
	}
	return prefs, nil
}
