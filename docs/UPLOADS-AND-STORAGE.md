# Uploads & storage management

Design note for the upload-limit + storage-cleanup feature (2026-07). What
shipped, how the pieces fit, and what was deliberately deferred.

(Per-conversation attachments only. Files meant to be readable from *every*
chat are the shared file library — [SHARED-FILES.md](SHARED-FILES.md) — which
shares `FLEET_UPLOAD_MAX_BYTES` as its per-file cap but has its own storage
trees, TTL-less retention, and library-total cap.)

Skipping a re-sent upload and retrying a dropped one (the per-user content
index, `POST /attachments/reuse`) are in
[UPLOAD-REUSE-AND-RETRY.md](UPLOAD-REUSE-AND-RETRY.md).

Backend note: on podman the sandbox reads a non-image attachment through the
read-only same-path bind mount of the uploads root, zero copies. On the
kubernetes backend that mount does not exist (pods mount only the workspace
claim), so the chat server copies each validated non-image attachment into
`<workspace>/<convID>/attachments/` at send time and advertises the staged
path; those copies live and die with the conversation workspace
([DEPLOYMENT-KUBERNETES.md](DEPLOYMENT-KUBERNETES.md)).

## Why

A user uploading a >250 MB file in the chat composer got a silent failure:
no client-side size check existed, so the file sat queued until Send, spent
a full upload round-trip, and came back as a raw 413 body rendered in tiny
inline text (or an opaque `400 parse multipart: unexpected EOF` when the
batch tripped the Next.js proxy buffer first). Meanwhile three magic
numbers (256 MiB chat plane, 250 MB orchestrator plane and web validation,
`"256mb"` in `next.config.ts`) enforced parity by hope alone, the
orchestrator's `temp_uploads` cleanup was dead code, and upload/workspace
disk usage was invisible to admins.

## The limit

- **One knob**: `FLEET_UPLOAD_MAX_BYTES` (default **1 GiB**, validated
  positive). Plumbed to both upload surfaces:
  - chat plane `POST /attachments` (`internal/httpapi/attachments.go`)
  - orchestrator `POST /upload` (`internal/sched/handlers/upload.go`, via
    `handlers.Config.UploadMaxBytes`)
- **Advertised to the browser** as `upload_max_bytes` in `GET
  /server-config`. The chat composer screens picked files against it
  (`web/src/app/lib/uploadLimits.ts`) and the orchestrator task modal's
  `FileUpload` / `validateFile` default to the same constant
  (`DEFAULT_UPLOAD_MAX_BYTES`).
- **Whole-request cap** is 2× the per-file limit on `/attachments`, matched
  by `experimental.proxyClientMaxBodySize: "2gb"` in `web/next.config.ts`.
  Raising `FLEET_UPLOAD_MAX_BYTES` past ~1 GiB requires raising the proxy
  cap too — the config comment says so at both ends.

## Failure honesty

- Oversize files are refused **at pick time** in the chat composer with a
  `role="alert"` banner naming the file and both sizes; in-cap files from
  the same multi-select still attach.
- Server-side, every size rejection is a **413 with readable copy** —
  per-file (`"big.zip" is 1.5 GB — over this server's 1.0 GB per-file
  upload limit`), combined-request (`attach fewer files at once`), and the
  orchestrator single-file path (previously a bare `400 File too large`).
- Batch atomicity: all sizes are validated **before** any file is written,
  so a rejected batch no longer strands earlier files on disk until the
  TTL sweep.
- The composer's disabled Send button now explains itself (tooltip +
  placeholder) when attachments are queued but the message box is empty,
  and a `role="status"` banner warns when >200 MB is queued ("sending may
  take a while").
- The orchestrator upload's `ParseMultipartForm` in-memory threshold
  dropped from the full cap to 32 MiB — a 1 GiB upload streams to temp
  files instead of buffering in RAM.

## Cleanup

- **Hourly disk sweep** (`cmd/fleet/main.go`, ctx-bound `safe.Recover`
  goroutine): `store.SweepAttachments` (attachment uploads past the
  conversation TTL that no message of a still-existing conversation names,
  [ATTACHMENT-SCOPING.md](ATTACHMENT-SCOPING.md#how-long-an-upload-lives)) +
  `handlers.CleanupTempFiles` (orchestrator `temp_uploads` no kept job names,
  which previously had **no caller**; on its own clock,
  `FLEET_SCRATCH_RETENTION_DAYS`, since [CHAT-RETENTION.md](CHAT-RETENTION.md)). The existing
  post-turn sweeps remain; the timer covers idle servers.
- **Download partials**: the same pass removes `download_url` partial files
  (`.fleet-download-*.partial`) left untouched for an hour by a cancelled
  download (`store.SweepStaleDownloadPartials`); `download_url` itself keeps a
  free-space reserve and reuses identical re-downloads
  ([DOWNLOAD_URL.md](DOWNLOAD_URL.md)).
- **Recorded downloads** (hourly only): `download_url` records every file it
  saves into a chat's or a scheduled job's folder, and keeps one copy of
  identical content per directory whatever link it came through. With
  `FLEET_DOWNLOAD_RETENTION_DAYS` set (it is `0`, off, by default) the pass
  removes recorded downloads that can be fetched again, were not used for
  that long, and still hold the downloaded bytes
  (`store.SweepWorkspaceDownloads`,
  [DOWNLOAD_URL.md](DOWNLOAD_URL.md#download-retention-off-by-default)).
  Files with no record (agent-written files, uploads, connector files) are
  never touched.
- **Admin storage panel** (Settings → Admin → Server): byte totals for
  attachment uploads / task uploads / workspaces, host-disk headroom, the
  ten largest conversation workspaces with title/owner/pinned context, and
  a warning banner when chat data exceeds half the disk.
- **"Clean up now"** (`POST /admin/storage/cleanup`): deletes unpinned
  conversations idle past an operator-chosen cutoff (minimum 1 day;
  **pinned, archived, shared, project-bound and Multiplayer chats, and chats
  with an armed or paused patrol or timer, are never touched** — the TTL
  sweep's own definition of a temporary chat, `temporaryConversationClause`,
  enforced in `store.DeleteUnpinnedOlderThan`; a hand-copied list there used
  to miss the patrol/timer rule), reaps their now-orphaned workspace
  dirs, and sweeps aged upload/temp files with the same keep rules as the
  hourly sweep: an upload a remaining chat refers to stays whatever the
  cutoff, and a task file a kept job names stays (a job that finished within
  the cutoff is kept). Finished task and mcp-run workspace dirs go by the
  task-workspace sweep's rules, so a dir changed in the last hour stays even
  here ([MAINTENANCE.md](MAINTENANCE.md#what-a-sweep-checks-before-it-removes-a-directory)).
  With `sweep_files` it also runs the download retention sweep, on its own
  window (`FLEET_DOWNLOAD_RETENTION_DAYS`), not the operator's cutoff: while
  that setting is off, a cleanup removes no downloaded file from a kept chat
  or job.
  Returns counts (`removed_download_files` among them) + bytes freed.
  The panel previews how many conversations a given cutoff would remove
  before the operator commits.

## Endpoints

| Endpoint | Method | Gate | Purpose |
|---|---|---|---|
| `/admin/storage` | GET | admin | tree byte accounting + largest workspaces + reclaimable counts |
| `/admin/storage/cleanup` | POST | admin | `{older_than_days (1 to 36500), delete_conversations, sweep_files}` → counts + bytes freed |

Web proxies live under `web/src/app/api/admin/storage{,/cleanup}` with the
usual session + CSRF checks; the upstream admin middleware remains the
authorization boundary.

## Deliberately deferred

- **No limit on a workspace folder's total size.** A long-lived chat or a
  recurring job can still grow without bound through files that have no
  download record or cannot be fetched again.
- **The Storage panel does not show the download sweep's count**: the
  cleanup response carries `removed_download_files`, and the bytes are in
  the freed total, but the panel's "N files" line does not add it.
- **No per-user quotas** and no byte ledger — the GET walks the trees on
  request, which is fine at single-box scale.
- **No S3/object-store offload** — explicitly out of scope; this is
  local-disk management for the single-big-box posture.
- **The admin cleanup always hard-deletes** eligible conversations (the
  operator asked for space back); it does not honor
  `FLEET_CONVERSATION_SOFT_DELETE` tombstoning.
- **Upload limit is boot-time env, not an Admin Features setting** — it was
  first kept out of the live settings because the Next.js proxy's body cap was
  baked at build/boot and a live-applied override could disagree with it; the
  web tier is Go now and streams uploads untouched (ADR-0091), but the limit
  stays boot-time so every enforcement point reads one value; the settings registry's
  live-apply rule excludes it (see `docs/ADMIN-SETTINGS.md`).
