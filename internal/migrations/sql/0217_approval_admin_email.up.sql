-- 0217_approval_admin_email: remember, on the card itself, the administrator
-- whose message the turn that staged it was carrying out (ADR-0115).
--
-- An administrator's message runs in Manual approvals whatever the chat's
-- mode. Settling a card it staged can start a resume turn
-- (docs/RESUME-AFTER-APPROVAL.md) that carries on the administrator's work,
-- and that turn must stay in Manual too. The claim that starts it can come
-- days after the message's turn ended, and a card that was not armed when it
-- was staged can still be armed later (an approved call that failed), so the
-- fact is recorded when the card is created. '' for a card the owner's, or a
-- participant's, own turn staged.
ALTER TABLE chat.approvals
    ADD COLUMN IF NOT EXISTS admin_email TEXT NOT NULL DEFAULT '';
