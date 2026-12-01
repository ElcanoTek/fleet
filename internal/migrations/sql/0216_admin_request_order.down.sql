-- Undoes 0216. The previous release orders pending admin requests by
-- created_at and id and never reads seq. Safe to run again.
DROP INDEX IF EXISTS chat.admin_requests_pending_seq_idx;
ALTER TABLE chat.admin_requests DROP COLUMN IF EXISTS seq;
