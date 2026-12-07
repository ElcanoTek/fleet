-- Undoes 0217. The previous release never reads admin_email. Safe to run again.
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS admin_email;
