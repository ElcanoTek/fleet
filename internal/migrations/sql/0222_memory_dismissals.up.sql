-- 0222_memory_dismissals: the memory proposals a person answered "Don't save"
-- to (docs/MEMORY.md).
--
-- Dismissing a proposal deletes its chat.memories row, so nothing used to
-- remember the answer and the post-turn extractor could propose the same fact
-- again on the next turn. A row here is what stops that. It is a table of its
-- own, not another chat.memories.source value, so no path that injects or
-- lists memories can ever pick a refused fact up.
--
-- Both ends cascade: a dismissal goes with the account that made it and with
-- the chat the proposal was made in, whichever is deleted first. user_email is
-- the account's stored (lower-case) email.
CREATE TABLE IF NOT EXISTS chat.memory_dismissals (
    id              TEXT   PRIMARY KEY,
    user_email      TEXT   NOT NULL REFERENCES core.users(email) ON DELETE CASCADE ON UPDATE CASCADE,
    conversation_id TEXT   NOT NULL REFERENCES chat.conversations(id) ON DELETE CASCADE,
    content         TEXT   NOT NULL,
    created_at      BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS memory_dismissals_user_conversation_idx
    ON chat.memory_dismissals (user_email, conversation_id, created_at DESC);

-- Deleting a chat cascades by conversation_id alone and needs an index of its
-- own to stay a lookup.
CREATE INDEX IF NOT EXISTS memory_dismissals_conversation_idx
    ON chat.memory_dismissals (conversation_id);
