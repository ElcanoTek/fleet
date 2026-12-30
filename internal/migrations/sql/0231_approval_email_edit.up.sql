-- 0231_approval_email_edit: the email as the person edited it on its card.
--
-- chat.approvals.email_edit_json: what the approver changed on an outbound
-- email card before sending it (docs/APPROVAL-EMAIL-EDIT.md): canonical JSON
-- {"staged_sha256", "args"}. args_json stays the staged call. Written in the
-- same UPDATE that claims the card, so the row is never approved without it.
-- NULL = the email was approved as staged (every row before this one).
ALTER TABLE chat.approvals ADD COLUMN IF NOT EXISTS email_edit_json TEXT;
