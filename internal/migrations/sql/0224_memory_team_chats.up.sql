-- 0224_memory_team_chats: which personal memories a shared chat may use
-- (docs/MEMORY.md "In a shared chat", ADR-0129).
--
-- chat.memories.team_chats_team_id is the team (chat.teams.id, as text) whose
-- shared chats the owner lets the memory into; '' is none. It names a team
-- rather than being a flag, so it stops counting when the owner changes team.
ALTER TABLE chat.memories
    ADD COLUMN IF NOT EXISTS team_chats_team_id TEXT NOT NULL DEFAULT '';

-- chat.conversations.outside_input: someone or something other than the
-- chat's owner has put text into it. Set once, never cleared.
ALTER TABLE chat.conversations
    ADD COLUMN IF NOT EXISTS outside_input BOOLEAN NOT NULL DEFAULT FALSE;

-- Existing conversations that already hold any message, came from a branch, or
-- were created by a webhook delivery cannot prove every prior turn was authored
-- by the current owner (multiplayer turns stamp the owner's email on
-- administrator and webhook turns too, and old webhook_deliveries rows expire
-- by TTL). Mark them conservatively as outside_input = TRUE; this has no effect
-- while a chat stays private, and new or empty conversations start FALSE.
UPDATE chat.conversations AS c
   SET outside_input = TRUE
 WHERE EXISTS (SELECT 1 FROM chat.conversation_branch_origins o
                WHERE o.conversation_id = c.id)
    OR EXISTS (SELECT 1 FROM chat.webhook_deliveries wd
                WHERE wd.conversation_id = c.id)
    OR EXISTS (SELECT 1 FROM chat.messages m
                WHERE m.conversation_id = c.id);
