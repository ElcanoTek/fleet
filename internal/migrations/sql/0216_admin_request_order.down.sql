-- Undoes 0216. The previous release orders pending admin requests by
-- created_at and id, does not hold a request back behind an earlier one for
-- its chat, and never reads seq. Safe to run again.
DROP INDEX IF EXISTS chat.admin_requests_open_chat_idx;
DROP INDEX IF EXISTS chat.admin_requests_pending_seq_idx;
ALTER TABLE chat.admin_requests DROP COLUMN IF EXISTS seq;
