-- Undoes 0229. The previous release neither reads nor writes the columns.
-- Safe to run again.
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS email_editable_json;
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS email_edit_json;
