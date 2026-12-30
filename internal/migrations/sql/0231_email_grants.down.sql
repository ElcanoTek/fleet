ALTER TABLE chat.chat_input_queue DROP COLUMN IF EXISTS grants_apply;
DROP INDEX IF EXISTS chat.approvals_email_grant_idx;
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS grants_apply;
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS email_grant_held;
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS email_grant_json;
DROP TABLE IF EXISTS chat.email_grants;
