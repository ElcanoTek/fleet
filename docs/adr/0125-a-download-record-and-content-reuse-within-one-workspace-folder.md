# ADR-0125: A download record; content reuse and expiry stay inside one workspace folder

- **Status:** Accepted
- **Date:** 2026-12-09
- **Deciders:** fleet maintainers
- **Amends:** [ADR-0069](0069-per-job-scheduled-workspaces.md) (a job folder
  "accumulates as the root used to": with the retention setting on, recorded
  downloads that can be fetched again no longer do).
- **Relates to:** [ADR-0058](0058-per-conversation-attachment-scoping.md)
  (why nothing is shared between folders),
  [ADR-0036](0036-sandboxed-file-tools-and-host-io-exceptions.md) (the
  host-side fetch, the sandboxed write),
  [ADR-0097](0097-scheduled-sandbox-mounts-only-its-job-directory.md).
- **Design note:** [`DOWNLOAD_URL.md`](../DOWNLOAD_URL.md),
  [`MAINTENANCE.md`](../MAINTENANCE.md)

## Context

A workspace root on a busy box grew by several GB a day, and more than half
of the large files on it were repeat copies of the same content. Three facts
in the code produced that:

- **A folder that never ends.** A recurring job works in one
  `tasks/<lineage>/` for every run (ADR-0069), and `SweepTaskWorkspaces`
  keeps that folder while the job has a live task, which for a recurring job
  is always. Pinned, project, shared and patrol chats are never temporary
  either. Whatever is downloaded into such a folder stays.
- **A file name made from the URL string.** `download_url` saves
  `<stem>__<8 hex of sha256(url)><ext>` and reused an earlier file only under
  that name. A signed link is a different string on every request, and a
  Fast.io link reaches the model as a fresh random `fleet-download://` handle
  on every call, so the same report was saved again under a new name on every
  run.
- **No record.** Nothing said where a workspace file came from. The URL,
  path, size and SHA-256 of a download survived only in the transcript, so
  nothing could tell a file that can be fetched again from one an agent
  wrote.

Sharing one copy between folders would remove the most bytes, and was
rejected before: ADR-0058 refused to publish a shared inode under a
read-write mount. A sandbox mounts its folder read-write and nothing stops
`bash` from writing a file in place, so a hard link shared by two chats lets
one chat change the other's file.

## Decision

1. **Fleet records what `download_url` saves**, in the database
   (`chat.workspace_downloads`, migration 0219): the folder (`scope`: a
   conversation id, or `tasks/<lineage>`), the path inside it, size, SHA-256,
   the source class and host, when it was first saved and when it was last
   used. Only the host process writes rows. Nothing a sandbox writes is ever
   read as a record.

2. **A record is a claim to verify, never authority.** A sandbox owns its
   folder, so the file a row names can be edited, replaced, removed or turned
   into a symbolic link at any time. Every use re-checks the file:
   `download_url` hashes it again before reusing it, and the retention sweep
   hashes it again before removing it. A row whose file no longer matches is
   dropped and the file left alone.

3. **Reuse by content, in one directory.** After a download, when a file
   recorded in the **same directory** of the **same folder** has the body's
   SHA-256 and size, and hashing it again in the sandbox confirms that, the
   existing file is kept, the new copy discarded and the existing path
   returned (`deduplicated: true`, plus a `note`). The record is the index,
   so no other file in the directory is hashed. The same-URL reuse that
   existed stays, and runs first.

4. **Nothing crosses a folder.** No hard link, no symbolic link, no shared
   store, no lookup in another chat's or job's rows. Two folders holding the
   same report hold two copies.

5. **Recorded downloads that can be fetched again may expire.** The hourly
   maintenance pass removes a file only when all of these hold: a row
   records it; no turn of the chat and no run of the job is at work in the
   folder; the folder holds no `.fleet-keep-downloads` entry; the row was
   last used more than
   `FLEET_DOWNLOAD_RETENTION_DAYS` ago; its source can serve it again; it is
   in a chat folder or a `tasks/<lineage>` folder, reached through real
   directories with no symbolic link at any level; the folder and the file's
   directory were not modified within the last hour (`reclaim.Grace`); and
   the file still has the recorded size and SHA-256. A file with no row is
   never looked at. The file and its row go in one transaction that first
   locks the row on the condition that its last use is still before the
   cutoff, and `download_url` marks a row used before it looks at the file
   it is about to reuse: a file is never removed between a download
   verifying it and that download's result.

6. **"Can be fetched again" is the source class, and configuration.** A
   Fast.io handle download is (Fleet knows it resolved a handle; no host name
   is consulted). A plain URL is only when its host matches
   `FLEET_DOWNLOAD_REFETCHABLE_HOSTS`, which is empty by default. Any other
   source, and any class this code does not know, is kept forever. There is
   no "every host" pattern. This is a statement about the source, not a
   proof: a Fast.io file can be overwritten or deleted where it lives, so an
   old snapshot in a job's folder may exist nowhere else, and the sweep
   cannot know. A folder opts out of expiry with an entry named
   `.fleet-keep-downloads` at its top. The marker is in the sandbox-writable
   folder deliberately: the only thing it can do is make the sweep keep
   more.

7. **The sweep ships off.** `FLEET_DOWNLOAD_RETENTION_DAYS` defaults to `0`.
   ADR-0069 told job authors that a job "still reuses its own previous
   downloads across occurrences", and a job may read an old download with
   `bash` or Python without calling `download_url` again, which the record
   cannot see. Removing such files on every box at the next release would
   change what those runs compute. An operator turns it on per box (14 days
   is the suggested value) once they know their jobs fetch what they need.

## Enforcement

- `internal/tools/download_ledger.go` (`reuseByContent`, `downloadLedgerAt`)
  and `download_ledger_test.go`: reuse under another URL or name; an edited
  or deleted file is not reused and its record is dropped; another directory
  and another folder are never matched; a download outside the folder is not
  recorded; a failing ledger never fails a download; the result of a download
  that reused nothing has exactly the keys it had before.
- `internal/store/workspace_downloads.go` (`SweepWorkspaceDownloads`,
  `validDownloadScope`, `validDownloadRelPath`) and its tests: what expires
  and what does not (recent, unknown host, edited with timestamps restored,
  appended, unrecorded, missing); the off switch; the grace; symbolic links
  at the leaf, on the way and at the folder; rows holding `..`, absolute
  paths or a scope that is not a chat's or job's folder remove nothing; a
  file swapped in after the hash is not removed; a file a download reused
  while the sweep was on it is kept; one pass clears a whole directory; a
  folder with running work, a future modification time or the keep marker
  is left alone; the hash stops at the recorded size; a file swapped in
  after the row was taken is not removed; rows of missing files are pruned
  with the sweep off, and an empty root prunes nothing.
- `internal/tools/download_ledger_test.go`: a ledger that hangs costs a
  download its 5-second ledger deadline and nothing else.
- `internal/httpapi/maintenance_downloads_test.go`: the hourly pass sweeps
  only when configured, the post-turn pass never, the admin cleanup reports
  it.
- `internal/config/download_retention_test.go`: the default is off; a
  malformed host pattern refuses to boot.

## Consequences

- A recurring job or a long-lived chat that fetches the same file through
  changing links keeps one copy per directory instead of one per run.
- Each content reuse costs one extra hash of one file of the body's size, in
  the sandbox. A download that matches nothing costs one indexed query.
- The download still happens: reuse saves disk, not transfer. Fleet learns
  the content only after it has the bytes.
- With retention on, a job that reads a download older than the window
  without asking for it again finds it gone and must fetch it again.
  "Last used" is the last time `download_url` wrote or matched the file,
  not the last time anything read it.
- Between hashing a file and removing it there is a window in which a sandbox
  could put another file under the same name. The sweep checks the name still
  leads to the same file (inode, size, modification time) immediately before
  removing it; what remains is a race the folder's own sandbox would have to
  win against itself, and it can only cost that sandbox its own file.
- Duplicate copies in **different** folders stay. On the box that prompted
  this, that was the larger share of the duplicate bytes.
- A file reused by content keeps the modification time of its first
  download.
- A run with no ledger (`fleet task run`, or a download that lands in a
  folder that is not the run's own) can reuse a recorded file through the
  same-URL path without marking it used.
- Files a connector writes straight into a workspace, files an agent writes,
  and downloads made before this release have no row: they are neither
  reused by content nor expired.
- The table is one row per saved file. Rows of a folder that is gone are
  dropped by the hourly pass.

## Alternatives considered

- **Expiring only content proven re-fetchable** (the same bytes downloaded
  again at a later time). It answers the "source changed" risk without any
  opt-out, and it would keep exactly the files that cause the growth: a
  daily report is a different file every day, is fetched once, and would
  never qualify. A per-job setting in the task model would be the tidier
  opt-out and is a schema, API and form change; the marker file needs none
  and fails safe.

- **A content-addressed store shared across folders (hard links or
  symlinks).** The largest saving, refused for the reason in ADR-0058: a
  shared inode under read-write mounts lets one chat modify another's file.
  Read-only shared mounts would mean changing sandbox mounts, and agents
  routinely edit or delete what they download.
- **A sidecar file in the folder** (`.fleet-downloads.json`). No migration,
  and it would go with the folder. But the folder is mounted read-write in
  the sandbox, so a run could write entries naming any file in it, and the
  sweep would then remove files `download_url` never wrote. A sidecar kept
  host-side, outside the mount, avoids that and is then a private database
  with no transactions and no index; the table is that, with both.
- **Trusting size and modification time instead of hashing.** Cheaper, and a
  sandbox can set a file's modification time. A file edited in place and
  touched back would be reused as the original, or removed as "unmodified".
- **Hashing every file in the directory to find a copy** (no record). Finds
  copies made before this release too, at the cost of reading every large
  file in the directory on every download.
- **Expiring by age alone, or everything `download_url` saved.** A one-time
  export link or an emailed report cannot be fetched again; removing it is
  data loss. Hence the source class, and keep-by-default.
- **Shipping the sweep on (14 days).** See Decision 7.
