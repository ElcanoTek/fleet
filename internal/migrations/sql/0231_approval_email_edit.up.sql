-- 0231_approval_email_edit: the email as the person edited it on its card.
--
-- chat.approvals.email_edit_json: what the approver changed on an outbound
-- email card before sending it (docs/APPROVAL-EMAIL-EDIT.md): canonical JSON
-- {"staged_sha256", "args"}. args_json stays the staged call. Written in the
-- same UPDATE that claims the card, so the row is never approved without it.
-- NULL = the email was approved as staged (every row before this one).
ALTER TABLE chat.approvals ADD COLUMN IF NOT EXISTS email_edit_json TEXT;

-- chat.approvals.email_editable_json: what the card offers to edit, frozen when
-- it is staged: canonical JSON {argument: true when the call takes a list}.
-- The card, its reloads, the decision and the run all read it, so what was
-- offered never depends on which catalog a later step has at hand. NULL =
-- nothing may be edited (every row before this one, and every other card).
ALTER TABLE chat.approvals ADD COLUMN IF NOT EXISTS email_editable_json TEXT;
