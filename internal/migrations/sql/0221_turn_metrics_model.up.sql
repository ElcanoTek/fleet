-- 0221_turn_metrics_model: a chat turn's spend keeps the model it ran on.
--
-- chat.turn_metrics is the chat-side spend record, one row per turn. Until
-- now it had no model of its own: the usage report (GET /admin/usage
-- group_by=model and split=model, which /analytics reads for its billed
-- spend and the soft spend limit) named a turn's model by joining its
-- conversation's current model. Switching a chat's model therefore moved
-- every earlier turn's spend to the new model, so paid turns of a chat later
-- switched to a zero-rated model were counted as included.
--
-- model is the conversation's model when the turn ran, written with the row
-- (store.RecordTurn): '' when the chat ran on the deployment default, as
-- conversations.model has it. NULL means the row predates this migration;
-- the readers then fall back to the conversation's model, as before.
ALTER TABLE chat.turn_metrics ADD COLUMN IF NOT EXISTS model TEXT;

-- Existing rows take their conversation's model as it is now, which is the
-- model the report has been showing for them. A later switch of that chat no
-- longer moves them. A row whose conversation is gone keeps NULL (the
-- report's empty key, as before).
UPDATE chat.turn_metrics AS m
   SET model = c.model
  FROM chat.conversations AS c
 WHERE c.id = m.conversation_id
   AND m.model IS NULL;
