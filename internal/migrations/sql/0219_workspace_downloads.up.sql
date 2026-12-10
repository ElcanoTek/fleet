-- 0219_workspace_downloads: what download_url saved into a chat's or a job's
-- workspace folder (ADR-0125, docs/DOWNLOAD_URL.md).
--
-- Until now nothing recorded where a workspace file came from: the url, path,
-- size and sha256 of a download survived only in the transcript. Two things
-- need that record:
--
--   - download_url keeps one copy of identical content per folder. Signed
--     links and Fast.io handles change on every call, so the same file used
--     to be saved again under a new name on every run. The record is the
--     index (scope, dir, sha256) that finds the earlier copy without hashing
--     every large file in the folder; the copy itself is hashed again before
--     it is trusted.
--   - the hourly maintenance pass may remove a recorded download that can be
--     fetched again (FLEET_DOWNLOAD_RETENTION_DAYS, off by default). It
--     removes only what a row here names, and only while the file still
--     holds the recorded bytes.
--
-- The table lives in the database, not beside the files: a sandbox mounts its
-- folder read-write, so a record inside it could be forged to name any file.
--
-- scope is the folder the row belongs to, relative to the workspace root:
-- '<conversation id>' or 'tasks/<lineage id>'. It is not a foreign key: a
-- job's folder is named by its lineage, not by one task row, and the
-- scheduler's rows live in another schema. The maintenance pass drops the
-- rows of a folder that no longer exists (store.SweepWorkspaceDownloads).
-- rel_path is the file's path inside that folder and dir its directory
-- ('.' for the folder itself), both with forward slashes. Times are Unix
-- seconds, as elsewhere in the chat schema.
CREATE TABLE IF NOT EXISTS chat.workspace_downloads (
    scope        TEXT   NOT NULL,
    rel_path     TEXT   NOT NULL,
    dir          TEXT   NOT NULL,
    size_bytes   BIGINT NOT NULL,
    sha256       TEXT   NOT NULL,
    source_class TEXT   NOT NULL,
    source_host  TEXT   NOT NULL DEFAULT '',
    saved_at     BIGINT NOT NULL,
    last_used_at BIGINT NOT NULL,
    PRIMARY KEY (scope, rel_path)
);

-- download_url looks for an earlier copy of a body in one directory.
CREATE INDEX IF NOT EXISTS workspace_downloads_content_idx
    ON chat.workspace_downloads (scope, dir, sha256);

-- The maintenance pass reads the rows not used since a cutoff.
CREATE INDEX IF NOT EXISTS workspace_downloads_last_used_idx
    ON chat.workspace_downloads (last_used_at);
