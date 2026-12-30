-- 0231_email_grants: "Don't ask again in this chat for" an email address or
-- domain (docs/EMAIL-GRANTS.md).
--
-- chat.email_grants: one address or domain the chat's owner chose on an email
-- card. It covers one tool on one connector account, in one chat, for the
-- person who gave it; the store re-checks that this person still owns the
-- chat each time it is used. private is the card's Private box: an email is
-- covered only when it is as private as the one the person approved.
CREATE TABLE IF NOT EXISTS chat.email_grants (
    id              TEXT    PRIMARY KEY,
    conversation_id TEXT    NOT NULL REFERENCES chat.conversations(id) ON DELETE CASCADE,
    user_email      TEXT    NOT NULL REFERENCES core.users(email) ON DELETE CASCADE ON UPDATE CASCADE,
    tool_name       TEXT    NOT NULL,
    mcp_server      TEXT    NOT NULL,
    mcp_account     TEXT    NOT NULL DEFAULT '',
    kind            TEXT    NOT NULL CHECK (kind IN ('address', 'domain')),
    value           TEXT    NOT NULL,
    private         BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      BIGINT  NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS email_grants_unique_idx
    ON chat.email_grants (conversation_id, user_email, tool_name, mcp_server, mcp_account, kind, value);

CREATE INDEX IF NOT EXISTS email_grants_user_idx ON chat.email_grants (user_email);

-- email_grant_json: the grants that let this email go without a card (its
-- receipt). email_grant_held: why grants that covered an email did not ('limit').
-- grants_apply: the turn that staged this card could use the chat's grants, so
-- the turn its settlement starts may too.
ALTER TABLE chat.approvals ADD COLUMN IF NOT EXISTS email_grant_json TEXT;
ALTER TABLE chat.approvals ADD COLUMN IF NOT EXISTS email_grant_held TEXT NOT NULL DEFAULT '';
ALTER TABLE chat.approvals ADD COLUMN IF NOT EXISTS grants_apply BOOLEAN NOT NULL DEFAULT FALSE;

-- The daily count reads one chat's receipts.
CREATE INDEX IF NOT EXISTS approvals_email_grant_idx
    ON chat.approvals (conversation_id, created_at) WHERE email_grant_json IS NOT NULL;

-- A 'resume' row whose cards were all staged by such turns.
ALTER TABLE chat.chat_input_queue ADD COLUMN IF NOT EXISTS grants_apply BOOLEAN NOT NULL DEFAULT FALSE;
