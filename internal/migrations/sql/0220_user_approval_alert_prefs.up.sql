-- 0220_user_approval_alert_prefs: per-user opt-out and per-rule mute
-- preferences for direct-MCP approval alerts (docs/APPROVAL-ALERTS.md).
-- Absence of a row means the user receives all active workspace rules.

CREATE TABLE IF NOT EXISTS chat.user_approval_alert_prefs (
    user_email  TEXT    PRIMARY KEY,
    muted       BOOLEAN NOT NULL DEFAULT FALSE,
    muted_rules JSONB   NOT NULL DEFAULT '[]'::jsonb,
    updated_at  BIGINT  NOT NULL
);
