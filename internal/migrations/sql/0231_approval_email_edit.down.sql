-- Undoes 0231. The previous release neither reads nor writes the column.
-- Safe to run again.
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS email_edit_json;
