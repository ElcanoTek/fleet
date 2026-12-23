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

-- Existing chats count as the owner's alone only where the rows prove it:
-- every user message carries the owner's sender stamp. A chat with another
-- sender, a webhook's, administrator's or imported text, a branch of a
-- teammate's chat, and a chat handed over by someone else (transfers leave no
-- mark) all have a message without it. So has every private chat from before
-- this migration: harmless while it is private, when the flag is not read.
--
-- The stamp is matched as text, not by a cast to jsonb, which would fail on a
-- stored \u0000. A quote inside a JSON string is escaped, so typed text cannot
-- contain the stamp; an address JSON writes differently just does not match,
-- which errs on the safe side.
UPDATE chat.conversations AS c
   SET outside_input = TRUE
 WHERE EXISTS (SELECT 1 FROM chat.conversation_branch_origins o
                WHERE o.conversation_id = c.id)
    OR EXISTS (SELECT 1 FROM chat.messages m
                WHERE m.conversation_id = c.id
                  AND m.role = 'user'
                  AND strpos(m.content, '"sender_email":' || to_json(c.user_email)::text) = 0);
