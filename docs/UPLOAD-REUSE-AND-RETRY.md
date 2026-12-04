# Upload reuse and retry

Design note for skipping re-sent uploads and retrying dropped ones (2026-12,
ElcanoTek/fleet#2316). What shipped, how it fits the upload design in
[UPLOADS-AND-STORAGE.md](UPLOADS-AND-STORAGE.md), and what was deliberately
deferred.

## Why

A client team on a slow link (about 3 Mbps) attached the same ~43 MB workbook
to chat after chat. Each upload took about two minutes and sometimes ended in
"Failed to fetch": the connection dropped before any response came back, which
the composer reported as a plain error with no retry, no progress and no trace
on the box. On that box, 22 of the 26 uploads over 20 MB in five days were
byte-identical to a file the same person had already uploaded. A throttled
47 MB upload to the same build succeeded after 292 s, so the server was not
cutting slow uploads off; the fix is on the sending side.

## What shipped

**Reuse (`POST /attachments/reuse`, browser `/api/attachments/reuse`).** Before
uploading, the composer hashes each file (SHA-256, files up to 512 MiB) and
sends `{files: [{sha256, name, size}]}`. The answer has one entry per file, in
order: the attachment metadata a successful upload would have returned, or
`null` (upload it). Any failure of this call means "upload everything".

- **Index.** `saveUpload` hashes the bytes it receives and records
  `<uploads>/<owner digest>/.by-content/<sha256>.json` =
  `{rel, size, mime, mode}`. The hash is the server's, never the client's
  claim. The directory name starts with a dot, which `sanitizeFilename`
  strips from upload names, and upload directories are random base32 tokens,
  so it cannot collide with an upload.
- **Ownership.** The index lives inside the caller's own uploads tree, so a
  hash can only ever find the caller's uploads (ADR-0058). A tampered entry
  pointing outside `<token>/<name>`, at a non-regular file, or at a missing file
  is a miss.
- **Processing mode.** `.xlsx` files are rewritten by `sanitizeXLSX`; everything
  else is stored as sent. The entry records which (`mode`), and a stored copy
  is reused only for a name processed the same way, so identical bytes sent as
  `.xlsx` and as `.zip` never stand in for each other (and reuse can never skip
  the `.xlsx` sanitizing).
- **A hit** makes a new random token directory holding a hard link to the
  stored file (a copy where linking fails), touched to now, and re-points the
  index at it. It has exactly the shape of a fresh upload, so scoping, staging
  and the sweep's reference check cannot tell them apart.
- **Lifecycle.** Index entries are ordinary files in the uploads tree: account
  deletion removes them with the tree, and the attachment sweep ages them out
  like any unreferenced upload. A swept entry is only a miss.

**Retry and progress.** The upload goes through `XMLHttpRequest` (fetch reports
no upload progress), and the file chip shows the percentage sent. A dropped
connection, or a 502/503/504 from a restarting server, is retried after 2 s,
5 s and 10 s; the server's own refusals (413, 400, …) are not. After the last
retry the composer says the upload was interrupted several times and keeps the
message and attachments for a manual resend.

**Logs.** One line per upload: owner digest, content length, elapsed time,
file count, and for a body that could not be read (usually a dropped
connection) the error. Reuse hits are logged too.

## Deliberately deferred

- **Resumable (chunked) uploads.** A drop still restarts the whole file. If
  interrupted uploads continue after reuse and retry, the next step is
  uploading in pieces that resume where they stopped.
- **Reuse across users.** Never: it would let a hash disclose another user's
  file.
- **Reuse of shared-file-library uploads.** The library is admin-uploaded and
  has its own trees and caps ([SHARED-FILES.md](SHARED-FILES.md)).
