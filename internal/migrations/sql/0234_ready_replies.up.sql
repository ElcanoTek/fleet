-- 0234_ready_replies: replies that finished and that their person has not
-- looked at yet (docs/READY-REPLIES.md).
--
-- A row exists exactly while the sidebar marks the chat "Ready" for that
-- person: written when a reply to them is stored, deleted when they see the
-- chat. finished_at is unix MILLISECONDS, so "seen up to here" can never cover
-- a reply that finished after it. last_message_id is the reply's last stored
-- row: a page clears the mark once the transcript it shows reaches it. Nothing is backfilled: a chat from before
-- this is not unread.
CREATE TABLE IF NOT EXISTS chat.ready_replies (
    user_email      TEXT   NOT NULL REFERENCES core.users(email) ON DELETE CASCADE ON UPDATE CASCADE,
    conversation_id TEXT   NOT NULL REFERENCES chat.conversations(id) ON DELETE CASCADE,
    finished_at     BIGINT NOT NULL,
    last_message_id BIGINT NOT NULL,
    PRIMARY KEY (user_email, conversation_id)
);

-- Deleting a chat looks its rows up by the chat.
CREATE INDEX IF NOT EXISTS ready_replies_conversation_idx ON chat.ready_replies (conversation_id);
