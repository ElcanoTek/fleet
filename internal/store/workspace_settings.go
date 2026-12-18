package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Workspace feature settings (migration 035): admin overrides for the curated
// runtime settings registry (internal/settings). The table stores OVERRIDES
// only — an absent key means "use the env-derived default" — so the store layer
// is a plain string k/v; all typing, validation, and the registry of legal keys
// live in internal/settings, and the values carry no secret material.

// WorkspaceSetting is one admin override row.
type WorkspaceSetting struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	UpdatedAt int64  `json:"updated_at"`
	UpdatedBy string `json:"updated_by"`
}

// WorkspaceSettings returns every override row, keyed by setting key.
func (s *Store) WorkspaceSettings(ctx context.Context) (map[string]WorkspaceSetting, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT key, value, updated_at, updated_by FROM workspace_settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]WorkspaceSetting{}
	for rows.Next() {
		var ws WorkspaceSetting
		if err := rows.Scan(&ws.Key, &ws.Value, &ws.UpdatedAt, &ws.UpdatedBy); err != nil {
			return nil, err
		}
		out[ws.Key] = ws
	}
	return out, rows.Err()
}

// SetWorkspaceSetting upserts one override and returns the persisted row, so
// the caller can report exactly what was written without a second read. The
// caller (internal/settings) has already validated key and value against the
// registry.
func (s *Store) SetWorkspaceSetting(ctx context.Context, key, value, updatedBy string) (WorkspaceSetting, error) {
	var ws WorkspaceSetting
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO workspace_settings (key, value, updated_at, updated_by)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (key) DO UPDATE
		SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by
		RETURNING key, value, updated_at, updated_by`,
		key, value, time.Now().Unix(), updatedBy).
		Scan(&ws.Key, &ws.Value, &ws.UpdatedAt, &ws.UpdatedBy)
	return ws, err
}

// DeleteWorkspaceSetting removes one override, reverting the setting to its
// env-derived default. Deleting an absent key is a no-op, not an error — the
// end state ("no override") is what the caller asked for.
func (s *Store) DeleteWorkspaceSetting(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM workspace_settings WHERE key = $1`, key)
	return err
}

const (
	ms365MCPClientIDSettingKey = "ms365_mcp_client_id"
	ms365MCPTenantIDSettingKey = "ms365_mcp_tenant_id"
)

// MS365MCPConfig returns the workspace-level Microsoft 365 Entra application
// client ID and tenant ID stored in workspace_settings, if configured.
func (s *Store) MS365MCPConfig(ctx context.Context) (clientID, tenantID string, ok bool, err error) {
	if s == nil || s.db == nil {
		return "", "", false, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT key, value FROM workspace_settings WHERE key IN ($1, $2)`,
		ms365MCPClientIDSettingKey, ms365MCPTenantIDSettingKey,
	)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return "", "", false, err
		}
		switch k {
		case ms365MCPClientIDSettingKey:
			clientID = strings.TrimSpace(v)
		case ms365MCPTenantIDSettingKey:
			tenantID = strings.TrimSpace(v)
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", false, err
	}
	if clientID == "" {
		return "", "", false, nil
	}
	if tenantID == "" {
		tenantID = "common"
	}
	return clientID, tenantID, true, nil
}

// SetMS365MCPConfig persists the workspace-level Microsoft 365 Entra client ID
// and tenant ID atomically in workspace_settings.
func (s *Store) SetMS365MCPConfig(ctx context.Context, clientID, tenantID, updatedBy string) error {
	clientID = strings.TrimSpace(clientID)
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		tenantID = "common"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().Unix()
	for _, kv := range [][2]string{
		{ms365MCPClientIDSettingKey, clientID},
		{ms365MCPTenantIDSettingKey, tenantID},
	} {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO workspace_settings (key, value, updated_at, updated_by)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (key) DO UPDATE
			SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
			kv[0], kv[1], now, updatedBy,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteMS365MCPConfig clears any workspace-level Microsoft 365 Entra config
// stored in workspace_settings.
func (s *Store) DeleteMS365MCPConfig(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM workspace_settings WHERE key IN ($1, $2)`,
		ms365MCPClientIDSettingKey, ms365MCPTenantIDSettingKey,
	)
	return err
}

const approvalAlertsRulesSettingKey = "approval_alerts_rules"

// ApprovalAlertsConfigRecord holds the admin-managed workspace override for
// approval_alerts rules stored in workspace_settings.
type ApprovalAlertsConfigRecord struct {
	RulesJSON []byte
	UpdatedAt int64
	UpdatedBy string
}

// ApprovalAlertsConfig returns the workspace-level approval_alerts rules JSON
// override if configured (ok == true). When no override row exists, ok is false
// and callers fall back to the bundle manifest's approval_alerts.
func (s *Store) ApprovalAlertsConfig(ctx context.Context) (ApprovalAlertsConfigRecord, bool, error) {
	if s == nil || s.db == nil {
		return ApprovalAlertsConfigRecord{}, false, nil
	}
	var raw string
	var rec ApprovalAlertsConfigRecord
	err := s.db.QueryRowContext(ctx,
		`SELECT value, updated_at, updated_by FROM workspace_settings WHERE key = $1`,
		approvalAlertsRulesSettingKey,
	).Scan(&raw, &rec.UpdatedAt, &rec.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return ApprovalAlertsConfigRecord{}, false, nil
	}
	if err != nil {
		return ApprovalAlertsConfigRecord{}, false, err
	}
	rec.RulesJSON = []byte(raw)
	return rec, true, nil
}

// SetApprovalAlertsConfig persists the workspace-level approval_alerts rules
// JSON override in workspace_settings and returns the persisted record.
func (s *Store) SetApprovalAlertsConfig(ctx context.Context, rulesJSON []byte, updatedBy string) (ApprovalAlertsConfigRecord, error) {
	var raw string
	var rec ApprovalAlertsConfigRecord
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO workspace_settings (key, value, updated_at, updated_by)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (key) DO UPDATE
		SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by
		RETURNING value, updated_at, updated_by`,
		approvalAlertsRulesSettingKey, string(rulesJSON), time.Now().Unix(), updatedBy,
	).Scan(&raw, &rec.UpdatedAt, &rec.UpdatedBy)
	if err != nil {
		return ApprovalAlertsConfigRecord{}, err
	}
	rec.RulesJSON = []byte(raw)
	return rec, nil
}

// DeleteApprovalAlertsConfig clears any workspace-level approval_alerts
// override, reverting Fleet to the bundle manifest's approval_alerts.
func (s *Store) DeleteApprovalAlertsConfig(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM workspace_settings WHERE key = $1`,
		approvalAlertsRulesSettingKey,
	)
	return err
}
