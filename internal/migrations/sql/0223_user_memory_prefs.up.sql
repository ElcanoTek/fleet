-- 0223_user_memory_prefs: what each person lets fleet do with memories it
-- notices by itself (docs/MEMORY.md, ADR-0128). No row means the defaults:
-- suggestions on, saving without a click off. user_email is the account's
-- stored (lower-case) email.
CREATE TABLE IF NOT EXISTS chat.user_memory_prefs (
    user_email            TEXT    PRIMARY KEY REFERENCES core.users(email) ON DELETE CASCADE ON UPDATE CASCADE,
    auto_suggest          BOOLEAN NOT NULL DEFAULT TRUE,
    auto_save_preferences BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at            BIGINT  NOT NULL
);
