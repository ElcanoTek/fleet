-- Settings → General → Long replies: turns off, for one person, the browser
-- notification that a long reply of theirs finished (docs/PUSH-NOTIFICATIONS.md).
ALTER TABLE chat.user_approval_alert_prefs
    ADD COLUMN IF NOT EXISTS reply_alerts_muted BOOLEAN NOT NULL DEFAULT FALSE;
