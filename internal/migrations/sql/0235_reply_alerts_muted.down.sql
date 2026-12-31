-- Undoes 0235: the choice goes, and with it the notification.
ALTER TABLE chat.user_approval_alert_prefs DROP COLUMN IF EXISTS reply_alerts_muted;
