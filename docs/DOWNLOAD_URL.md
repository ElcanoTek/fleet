# download_url: streamed downloads and HTML interstitials

`download_url` is the native URL → workspace fetch. The HTTP request runs
host-side under the SSRF guard (ADR-0036's brokered-fetch class); every byte
lands in the conversation workspace through the sandbox FileOp seam.

## What shipped

- **Streamed writes.** The body moves into the sandbox in 16 MB chunks through
  the `stream` FileOp: each chunk is appended, at a checked offset, to a hidden
  `.fleet-download-<random>.partial` file beside the destination; the last
  chunk renames it into place with link + unlink, never replacing an existing
  file (on a filesystem without hard links, `renameat2(RENAME_NOREPLACE)`;
  with neither, the download fails rather than risk a replacing rename).
  Every chunk checks the partial file holds exactly the bytes written so far,
  in the executor and again in Fleet, and each step (append or commit) passes
  the ctime the step before reported: if anything else wrote to, truncated or
  touched the partial file in between, even overwriting the same length, the
  executor refuses to go on. That costs a `fstat`, not a re-hash of the file,
  so a 512 MB commit stays well inside the file-op time limit. A process in
  the sandbox can still change the file after the commit, as it can any
  workspace file; `sha256` describes the body Fleet received and wrote.
  Host memory stays at about one chunk whatever the file size.
- **512 MB cap** (was 100 MB, when the whole body was buffered). A body that
  declares more is refused before anything is written; one that streams past
  the cap is aborted and its partial file removed. The cap covers the largest
  files an email archive's link cache keeps (450 MB in Elcano's deployment).
- **Failure leaves nothing behind.** Any error aborts the partial file. If the
  abort itself cannot run (a cancelled turn retires the sandbox first), the
  first chunk of the next streamed write into that directory removes partial
  files untouched for an hour, and the hourly maintenance pass
  (`store.SweepStaleDownloadPartials`) removes them from every conversation
  workspace even if no later download comes.
- **Downloads cannot fill the disk.** Before each chunk the free space of the
  filesystem holding the destination is measured (`diskguard.Usage`); a
  download that would leave less than 5% of it (the default
  `FLEET_DISK_MIN_FREE_PERCENT` floor) or 2 GiB, whichever is larger, is
  refused or aborted with its partial file removed. A body that declares its
  length is checked whole before anything is written. A chunk that passes the
  check stays reserved until it is on disk, so concurrent downloads cannot all
  pass against the same free space. The check fails open:
  a disk that cannot be measured does not block downloads.
- **Re-downloads do not pile up.** Files are named `<stem>__<url hash><ext>`; a
  re-download of the same URL whose bytes match an earlier copy reuses that
  file (`deduplicated: true`) instead of writing another; the search for one
  runs past deleted copies (it ends after 8 missing names in a row) and hashes
  only files no larger than the body, under a time limit scaled to its size.
  Only changed content gets a new name: the first free one of `_1`, `_2`, …. Completed downloads otherwise live and go with
  their conversation's workspace (conversation TTL, deletion, the admin
  cleanup), unless the download retention setting below is on. `.fleet-download-<24 hex>.partial` is a name
  Fleet reserves for this; nothing else should create files with it.
- **The same content under another link is saved once per directory.** A
  signed link is a different string on every request, and a Fast.io link
  reaches the model as a fresh `fleet-download://` handle on every call, so
  the name above differs although the file is the same. In a chat's folder
  and in a scheduled job's `tasks/<lineage>/` folder, Fleet records every
  file `download_url` saves ([the download record](#the-download-record)).
  When a new body has the SHA-256 and size of a file recorded in the **same
  directory**, that file is hashed again in the sandbox, and if it still
  matches it is kept and the new copy discarded: the result names the
  existing file with `deduplicated: true` and a `note` saying an identical
  file was already there. A file that was edited or deleted since is not
  reused; its record is dropped and the download is saved normally. Reuse
  never crosses a directory, a chat or a job: no file is linked or shared
  between folders (ADR-0058, ADR-0125). The bytes are still downloaded
  first, since the content is only known once they arrive: this saves disk,
  not transfer. A reused file is not rewritten, so it keeps the modification
  time of its first download; a script that picks "the newest file" by time
  should use the path the tool returned instead.
- **HTML interstitials are followed to the file**, up to 3 hops: a meta refresh,
  or a page whose only link names a data or attachment file (`.csv`, `.xlsx`,
  `.zip`, `.pdf`, `.doc`, `.png`, …).
  The page is tokenized (`golang.org/x/net/html`), so markup inside a comment,
  a script or an attribute value is never followed. Hops use the same SSRF-guarded client and a
  per-call cookie jar (a gateway that sets a session cookie on the page gets
  it back on the file request), and are listed in `html_chase`. A page naming
  several files, or none, is saved as it is.
- **Result fields:** `sha256` of the saved file (hashed while streaming),
  `deduplicated` (and, for a reuse under another name, `note`) when an
  existing file was kept, and a
  `warning` when a link naming a data file (the requested URL, an interstitial
  target, or the final URL) returned HTML — usually a login page or an expired link.
- **No URL secrets in the result.** `url`, `final_url`, `redirect_chain`,
  `html_chase` and `error` show the scheme, host, path and parameter names of
  each URL, with the value of a credential-looking parameter (`token`, `sig`,
  `signature`, `key`, `auth`, `code`, `session`, `ticket`, `X-Amz-Signature`,
  …), any `user:password@` and the same in a fragment or in a URL nested in
  another parameter replaced by `REDACTED`. The rule goes by parameter name: a
  secret in a URL's **path**, or under a name that does not say so, is still
  shown. Only the report changes: the request is made with the real URL, and
  the file name still hashes it. A `fleet-download://` handle is returned as it
  is, and its URLs are not reported at all, as before.
- **Relative links.** A relative `url` (`report-download?id=…`) needs
  `base_url`, the full address of the page, email link or response it came
  from. It is resolved as a browser would, without the base's
  `user:password@`, and the result goes through the same egress policy and SSRF
  guard, on every hop, as any other URL. Without `base_url` the call is refused
  with what to pass; Fleet never guesses a host.
- **Refusals say what to do.** HTTP 401, 403, 407, 404 and 410 add that the
  link needs a sign-in, was used or has expired, and that a fresh link is
  needed. An HTML page whose title reads like a sign-in or expired-link page
  gets a `warning` saying so (recognised in English titles only), and so does
  any HTML page a relative link led to.
- **Timeout** covers the whole download: 300 s by default, 1800 s at most.

## The download record

`chat.workspace_downloads` (migration 0219, ADR-0125) holds one row per file
`download_url` saved into a chat's workspace folder or a job's
`tasks/<lineage>/` folder: the folder, the path inside it, size, SHA-256, when
it was first saved, when it was last used (written, or matched by a later
download), and where it came from:

| Source class | Recorded when | Can be fetched again |
| --- | --- | --- |
| `fastio` | the URL was a `fleet-download://` handle, which Fleet itself resolved from a Fast.io connector answer. The vaulted URL is not recorded. | yes |
| `url` | any other URL; the requested URL's host is recorded (never the URL: it may carry a token) | only when the host matches `FLEET_DOWNLOAD_REFETCHABLE_HOSTS` |

The record lives in the database, not in the folder: a sandbox mounts its
folder read-write, so a record kept there could be rewritten to name any
file. A row is still only a claim. Before a file is reused or removed it is
hashed again, and a row whose file is missing, edited, or behind a symbolic
link is dropped without touching anything.

Not recorded, so never reused by content and never expired: files an agent
wrote, uploads, files a connector wrote straight into the workspace,
downloads into a worktree run's checkout or the shared scheduled root, and
anything downloaded before this shipped (the one exception: an old file that
a new download of the same URL finds identical is recorded from then on).
`fleet task run` on the host records nothing, and has no database to
record in. If it is pointed at the server's workspace root and downloads a
URL whose file a server run already recorded there, the old same-URL reuse
hands it that file without marking the record used; the same holds for any
run whose download lands in a folder that is not its own. With retention on,
such a file can expire although it was just used. The next download fetches
it again.

Every call to the record carries a 5-second deadline. A database that stalls
costs a download those seconds and its record, never the download.

Rows of files that no longer exist are dropped by the hourly pass whatever
the retention setting, a couple of thousand rows per pass, so the table
follows what is on disk. A workspace root with nothing in it (a volume that
did not mount) drops nothing.

## Download retention (off by default)

Folders that never end (a recurring job's, a pinned or project chat's) keep
every download. With `FLEET_DOWNLOAD_RETENTION_DAYS` set, the hourly
maintenance pass (`store.SweepWorkspaceDownloads`) removes a file when **all**
of these hold:

1. a row records it, in a chat folder or a `tasks/<lineage>/` folder;
   no turn of that chat and no run of that job is at work (a job counts as
   at work while a task of it is claimed, running or paused; the question
   is asked again right before each removal, for a job under the lock its
   runs take while they set the folder up); and the folder does not hold a
   `.fleet-keep-downloads` entry (below);
2. it was last used more than that many days ago. "Used" means written or
   matched by `download_url`; a script that only reads the file does not
   count;
3. its source can serve it again (the table above);
4. its folder, and the directory holding it, were not modified in the last
   hour (the grace the workspace sweeps give a live run, `reclaim.Grace`).
   A modification time in the future also keeps the folder;
5. the path leads to a regular file through real directories, with no
   symbolic link at any level;
6. the file still has the recorded size and SHA-256, hashed at that moment.
   Timestamps are not trusted: a file edited in place and touched back is
   kept. The hash reads at most the recorded size plus one byte, so a file
   that keeps growing cannot hold the pass; it counts as changed.

A download that is about to reuse a file marks its record used before it
looks at the file, and the sweep removes a file only while holding that
record with its last use still before the cutoff, so a file is never removed
out from under a download that just returned it. The grace on a directory is
judged once per pass, so the sweep's own removals do not hold it back.

When a later run asks for an expired file, `download_url` simply downloads
it again. Each pass that removed or dropped something logs one line,
`maintenance: download retention sweep done removed=… freed_bytes=…
forgotten_records=…`, and "Clean up now" (`POST /admin/storage/cleanup` with
`sweep_files`) runs the same sweep on the same window and returns
`removed_download_files`.

| Setting | Default | Meaning |
| --- | --- | --- |
| `FLEET_DOWNLOAD_RETENTION_DAYS` | `0` (off) | Days since last use before a recorded, re-fetchable, unmodified download is removed. 14 is the suggested value. |
| `FLEET_DOWNLOAD_REFETCHABLE_HOSTS` | empty | Comma-separated hosts whose files can be fetched again: `archive.example.com`, or `*.example.com` for every host under a domain (not the bare domain). A malformed entry refuses to boot. There is no "every host" pattern. |

**"Can be fetched again" is not a guarantee.** It says the source is one
that serves files on request, not that these bytes still exist there. A
Fast.io file can be overwritten or deleted at the source, and a listed
archive host can replace what a URL returns. A job folder may then hold the
only copy of an old snapshot, and the sweep would remove it. Before turning
retention on, find the jobs and chats that keep history this way and opt
them out: create an entry named `.fleet-keep-downloads` at the top of the
chat's or the job's folder (the agent can do it: `touch
.fleet-keep-downloads`). While it exists the sweep removes nothing from that
folder; it is looked for again before every removal, so creating it stops a
pass that is already under way. The marker lives in the sandbox-writable folder on purpose: it can
only make the sweep keep more.

**Why it ships off.** A job may read a download from weeks ago with `bash`
or Python without asking `download_url` for it again (ADR-0069 promised a
job its previous downloads), and Fleet cannot see that read. Turn it on for
a box once its jobs are known to fetch what they need on each run.

## Deviations

- The stream op is restricted to `.fleet-download-*.partial` names, in both the
  Go request check and the in-sandbox executor, so it cannot extend or delete a
  file the agent made. ADR-0036 records it.
- Email-specific guidance (which connector hands out the URL) stays in client
  bundles; the tool description speaks of "an email connector".

## Deferred

- One copy shared between folders. Identical files in different chats or
  jobs stay separate copies (ADR-0125 says why).
- Recording files that connectors write into a workspace. Only
  `download_url` writes records.
- A size limit per folder, and expiring by anything other than age since
  last use.

- Resuming an interrupted download with HTTP Range requests.
- Following JavaScript-driven interstitials (only meta refresh and plain links
  are followed).
