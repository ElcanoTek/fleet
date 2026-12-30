-- Undoes 0231: links, codes and the record of sent messages go, and people
-- link again after a later upgrade. Messages already in the chat app keep
-- their buttons; a click on one is no longer answered. Safe to run again.
ALTER TABLE chat.approvals DROP COLUMN IF EXISTS decided_via;
DROP TABLE IF EXISTS chat.approval_messages;
DROP TABLE IF EXISTS chat.messenger_link_codes;
DROP TABLE IF EXISTS chat.messenger_links;
