-- 0216_admin_request_order: the order admin requests were made in.
--
-- The running server carries out pending admin requests (chat.admin_requests,
-- migration 0207) oldest first, and the order matters: two messages sent to
-- one chat must reach it in the order they were sent, and an archive followed
-- by an unarchive must leave the chat restored. created_at holds whole seconds
-- and the id is a random UUID, so requests made in the same second (a script
-- running `fleet chats send` twice) had no order between them and were
-- carried out in the order of their random ids.
--
-- seq is assigned by the database as each row is inserted, so it orders the
-- requests of every writer (the CLI on the host, the server, a server on
-- another host) without trusting any one machine's clock.
-- store.ListPendingAdminRequests reads pending requests by it, and a request
-- is claimed or queued only when no earlier request (lower seq) for its chat
-- is still pending or running, so a second server process, or the browser
-- path racing the scheduler sweep, cannot overtake one that is under way.
--
-- Adding an identity column rewrites the table, which holds one row per
-- operator request and is small. Existing rows are numbered in no particular
-- order: only pending ones are read by seq, and those expire within
-- AdminRequestPendingTTL (15 minutes).
ALTER TABLE chat.admin_requests ADD COLUMN IF NOT EXISTS seq BIGINT GENERATED ALWAYS AS IDENTITY;
CREATE INDEX IF NOT EXISTS admin_requests_pending_seq_idx ON chat.admin_requests (seq) WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS admin_requests_open_chat_idx ON chat.admin_requests (conversation_id, seq) WHERE state IN ('pending', 'running');
