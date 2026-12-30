-- 0233_approval_messengers: approval cards answered from a chat app
-- (docs/SLACK-APPROVALS.md, ADR-0137). Slack is the first; every table names
-- the app in `channel`, so another one needs no new table.

-- One person's chat-app identity, tied to one fleet account. Both directions
-- are unique: an identity acts for one account, and an account has one
-- identity per app. account_id is core.users.id at the time of linking, so a
-- link can never act for a later account created under the same address.
CREATE TABLE IF NOT EXISTS chat.messenger_links (
    channel        TEXT    NOT NULL,
    workspace_id   TEXT    NOT NULL,
    member_id      TEXT    NOT NULL,
    user_email     TEXT    NOT NULL,
    account_id     TEXT    NOT NULL,
    member_name    TEXT    NOT NULL DEFAULT '',
    workspace_name TEXT    NOT NULL DEFAULT '',
    address        TEXT    NOT NULL DEFAULT '',
    language       TEXT    NOT NULL DEFAULT 'en',
    muted          BOOLEAN NOT NULL DEFAULT FALSE,
    created_at     BIGINT  NOT NULL,
    PRIMARY KEY (channel, workspace_id, member_id),
    UNIQUE (channel, user_email)
);

-- The one unused code an account may have per app. Only its hash is stored;
-- using it deletes it.
CREATE TABLE IF NOT EXISTS chat.messenger_link_codes (
    channel    TEXT   NOT NULL,
    user_email TEXT   NOT NULL,
    code_hash  TEXT   NOT NULL UNIQUE,
    language   TEXT   NOT NULL DEFAULT 'en',
    expires_at BIGINT NOT NULL,
    PRIMARY KEY (channel, user_email)
);

-- One message sent (or to be sent) about one approval card, and what it last
-- showed. It has no foreign key to the card on purpose: when a chat or an
-- account is deleted the message still has buttons to take away.
CREATE TABLE IF NOT EXISTS chat.approval_messages (
    id              TEXT    PRIMARY KEY,
    channel         TEXT    NOT NULL,
    approval_id     TEXT    NOT NULL,
    workspace_id    TEXT    NOT NULL,
    member_id       TEXT    NOT NULL,
    language        TEXT    NOT NULL DEFAULT 'en',
    -- queued | open | running | closed | failed
    state           TEXT    NOT NULL DEFAULT 'queued',
    place           TEXT    NOT NULL DEFAULT '',
    message_ref     TEXT    NOT NULL DEFAULT '',
    app_id          TEXT    NOT NULL DEFAULT '',
    can_approve     BOOLEAN NOT NULL DEFAULT FALSE,
    can_reject      BOOLEAN NOT NULL DEFAULT FALSE,
    -- sha256 of the request the message shows; an Approve is for that only.
    shown_sha256    TEXT    NOT NULL DEFAULT '',
    -- the message carries something of the request or its chat, which has to go
    -- when the chat is locked down or closed to the person.
    shows_content   BOOLEAN NOT NULL DEFAULT FALSE,
    -- the app refused the full content: send only the link.
    link_only       BOOLEAN NOT NULL DEFAULT FALSE,
    -- why the last click decided nothing, shown on the message.
    note            TEXT    NOT NULL DEFAULT '',
    dirty           BOOLEAN NOT NULL DEFAULT FALSE,
    -- another copy of a message already recorded, learned from a click on it.
    is_copy         BOOLEAN NOT NULL DEFAULT FALSE,
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at BIGINT  NOT NULL DEFAULT 0,
    created_at      BIGINT  NOT NULL,
    updated_at      BIGINT  NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_approval_messages_card
    ON chat.approval_messages (channel, approval_id) WHERE NOT is_copy;
CREATE UNIQUE INDEX IF NOT EXISTS idx_approval_messages_copy
    ON chat.approval_messages (channel, place, message_ref) WHERE is_copy;
CREATE INDEX IF NOT EXISTS idx_approval_messages_unsettled
    ON chat.approval_messages (next_attempt_at) WHERE state IN ('queued', 'open', 'running') OR dirty;

-- Where a person decided the card, when it was not in fleet itself: 'slack'.
-- Written in the same UPDATE that claims the row; '' for every other card.
ALTER TABLE chat.approvals ADD COLUMN IF NOT EXISTS decided_via TEXT NOT NULL DEFAULT '';
