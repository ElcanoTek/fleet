-- Undoes 0218. The previous release neither reads nor writes the table; the
-- files it names stay where they are. Safe to run again.
DROP TABLE IF EXISTS chat.workspace_downloads;
