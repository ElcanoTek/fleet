# Attachment scoping, and where a turn's injected context lives

Two things a chat turn adds to what the user typed, and where each of them is
allowed to be readable from. The reasoning is [ADR-0058](adr/0058-per-conversation-attachment-scoping.md);
this page is the operator- and contributor-facing description of what actually
ships.

## The short version

```
POST /attachments (authenticated)
  → <DataDir>/attachments/uploads/<sha256(email)[:32]>/<token>/<name>   host-only
                                  └── the caller's own subtree, the ownership gate

POST /chat
  → validateAttachments(caller, …)     confines each claimed path to THAT caller's subtree
  → stageAttachmentsIntoWorkspace()    copies each non-image file to
        <WorkspaceRoot>/<conversation id>/attachments/<name>            what a sandbox reads
  → the "User attached files" block advertises the STAGED path
  → the block is stored in messages.injected_context, NOT in the message text
```

Nothing under `uploads/` is mounted into any sandbox, on either backend.

## Why attachments are staged instead of mounted

The uploads tree is one flat directory shared by every user and every
conversation. It used to be bind-mounted read-only into every sandbox at the
same absolute path, which made a *path* the only thing standing between one
chat's `run_python` and another user's file — and paths travel: into a copied
user message, an export, a branched transcript. That is exactly how the S1
behind ADR-0058 worked.

So attachments reach an agent the way shared files do
([SHARED-FILES.md](SHARED-FILES.md)): through a copy under the **workspace
root**, the one tree both sandbox backends make visible (the podman bind mount;
the kubernetes workspace claim). The copy lands in the *sending conversation's*
own directory, so an attachment is reachable from the conversation it was
attached to and the advertised path names that conversation.

The kubernetes backend already worked this way — a pod cannot see control-plane
host paths at all. This is that behavior generalized, which removes a backend
divergence as a side effect.

Costs, stated plainly:

- **One copy per non-image attachment**, bounded by `FLEET_UPLOAD_MAX_BYTES`
  (default 1 GiB). Podman used to read the bytes in place; now a large send
  costs a copy, and the bytes exist twice until the uploads TTL sweep reclaims
  the original.
- **Staged copies live as long as the conversation**, reclaimed with its
  workspace directory (`SweepOrphanWorkspaces`) rather than by the uploads TTL.
  The prompt block tells the agent exactly that.
- **A staging failure fails closed.** The entry keeps its uploads path, which
  resolves nowhere inside a sandbox, so the agent reports a missing file instead
  of reading through a tree no conversation owns.

Images are exempt from staging: their bytes reach the model host-side as vision
input (`agent.loadImageAttachments`) and never through a sandbox read. The
prompt block tells the agent not to `view_file` them.

## How long an upload lives

An image is read from `uploads/` again on every later turn of its
conversation: the user message records its path (`content.images[].path`) and
replay re-reads the file (`agent.loadHistoryImageParts`), dropping it silently
if it is gone. So an image is in use for as long as a message naming it exists.

The hourly maintenance pass walks all of `EMAIL_ATTACHMENT_DIR` and removes
files older than the conversation window; the admin **Clean up now** action
walks only `uploads/` and uses the operator's cutoff instead. Both spare what
`store.AttachmentKeeper` says is still in use:

| Where | Kept while |
| --- | --- |
| `uploads/<user>/<token>/<name>` | a message of a conversation that still exists refers to it (`chat.message_uploads`, migration 0211) |
| `multiplayer-private/<conversation>/…` | always: the stash goes with its conversation (`SweepOrphanWorkspaces`) |
| anything else (`outbound/` copies a crash left, files a connector wrote) | never: age alone decides, as before |

`chat.message_uploads` holds one row per (message, upload), written in the
same transaction as the message by every insert path (a turn's user message,
a plain append, a branch copy, the legacy importer). Its rows go with their
message (`ON DELETE CASCADE`), so the cleanup never evaluates the retention
rules itself; it follows whatever they decided:

- a chat the retention sweep keeps — pinned, archived, in a project, shared,
  Multiplayer, with a patrol or timer, or a temporary chat still inside its
  window — keeps its images however old the files are;
- a chat that expires, is evicted by the per-user cap, is deleted, or is purged
  from the soft-delete window releases them, and they go on the next pass (on
  the same pass for an expiry, which runs first). A soft-deleted chat
  (`FLEET_CONVERSATION_SOFT_DELETE`) keeps them until the 30-day purge, like
  its workspace, so its rows and its files stay together;
- rewinding a chat (`TruncateAfter`) releases the images of the messages it
  removed;
- an upload never sent in any message is removed once it is older than the
  window, as before;
- deleting an account removes its whole `uploads/<user>` tree at once,
  references or not (and the maintenance pass removes the tree of an address
  with no account, `accountdelete`): its own chats go with it, and an image
  it sent in someone else's Multiplayer chat goes too — that chat keeps the
  message, and replay drops the missing file ([IDENTITY.md](IDENTITY.md),
  "Deleting an account").

A lookup that fails keeps the file and the pass reports the failure (with the
count of what it did remove). The non-image original under `uploads/` is not
named by any message (the message names the staged copy), so it is still
removed after the window; the staged copy lives with the conversation's
workspace.

**Cost.** A pass loads every referenced path once, on its first aged upload,
and looks a file up on its own only when it is about to remove it — so the
work does not grow with the number of images kept chats hold, only with what
is actually removed.

**After the upgrade.** Migration 0211 only creates the table. The messages
written before it are recorded by the server once it is running
(`store.BackfillMessageUploads`, started at boot in the background): one
transaction per range of message ids, its position saved after each, so a
restart resumes instead of starting over. A new, empty database is marked
complete by its first server.

**Every start scans again.** Each server start raises the upper bound to the
newest message and scans from where the previous start stopped, before this
process removes any upload. Messages this release wrote are already recorded
and are skipped; the scan exists for messages written by something that does
not record references, such as a server of the previous release still
running after a command of this release had migrated the database. The cost
is one pass over the messages added since the last start.

**One server per database.** A server of an earlier release must not run
alongside this one on the same database; that is not a supported shape
anyway (the Helm chart runs one replica with a Recreate rollout, and the
systemd unit stops the old process before starting the new one). If it does,
messages it writes while this server runs are recorded only at this server's
next start, and until then an image only they name can be removed once the
file is older than the window.

It parses each message with the same code the insert paths use. A message
whose text holds a `\u0000` escape (which the database's JSON type would
reject) is read like any other. An image path that holds U+0000 or another
control character, or is longer than 2048 bytes, cannot name an upload and is
not recorded — by the backfill or by a live write, so such a path never fails
a turn, an append or an import. A range Postgres still refuses as data (an
SQLSTATE of class 22, or 54000) is recorded one message at a time, and a
message it refuses even then is logged and skipped, so one bad row cannot keep
the record incomplete. Any other failure — a cancel or a timeout, a full disk,
a lost connection — rolls the range back without saving its position, and the
attempt is retried; it never skips a message.

Until it has completed once (`chat.message_uploads_backfill.completed_at`) and
this process's own start scan has finished, the cleanup keeps **every**
upload. The admin Storage panel says so, with the
position (`upload_references` in `GET /admin/storage`). A failed attempt is
retried every minute and logged as a warning, and from the fifth failure in a
row as an error.

## Why uploads are scoped per user

Reachability was only half the hole. `validateAttachments` confined a
client-supplied path to the uploads root and checked nothing else, so any
authenticated caller who learned a path could name it in their **own** `/chat`
request and have fleet stage it — or, for an image, read its bytes straight
into their model context.

Uploads now land under a per-user segment (`sha256` of the normalized email,
truncated), derived from the authenticated identity and never from the request,
and validation confines a claimed path to the caller's own subtree. Containment
*is* the ownership check, which is why there is no second lookup to forget.

The segment is a hash rather than the email because the tree shows up in
operator `du` output and in backups, and there is no reason for it to enumerate
who uses the box. It is a namespace separator, not a secret; nothing treats it
as one.

Because the segment is derived from the email, an account later created under
the same address would own the same subtree. Deleting an account therefore
removes its subtree at once (`accountdelete.Delete`, from every deletion path —
see [IDENTITY.md](IDENTITY.md), "Deleting an account"), along with its private
workspace files in multiplayer chats, which use the same segment; the
maintenance pass also removes any such tree whose segment is no account's.

**Upgrade note.** Uploads written before this change sit at
`uploads/<token>/<name>` and carry no owner, so they validate for nobody. They
are ephemera whose lifetime is the gap between `POST /attachments` and the next
`/chat` call: the blast radius is a composer message in flight across the
restart, which drops the attachment (as it does any unvalidatable entry) and
works when re-attached. The TTL sweep reclaims the leftovers.

## Where a turn's injected context lives

Every chat turn appends server-derived blocks to the user's message before the
model sees it:

| block | source |
| --- | --- |
| `**User attached images**` / `**User attached files:**` | `httpapi.appendAttachmentsBlock` |
| `**Workspace files persisted from earlier turns**` | `httpapi.appendWorkspaceInventoryBlock` |
| `**Shared file library**` | `sharedfiles.PromptBlock` |
| `**Contents of @file:"…"**`, `**Fetched @url:…**`, `**Context handle notices:**` | `httpapi.appendContextHandleBlocks` |
| `[Skill invoked: …]` | `httpapi.matchSkillInvocation` |
| `**Possibly-relevant connectors (NOT currently connected):**` | `httpapi.appendConnectorRecommendationBlock` |

All of it used to be concatenated into `messages.content.text`. It now lives in
`messages.injected_context` (migration 056), beside the user's own words:

- **The model still sees both**, joined by `agent.ComposeUserMessage` in the
  governed prompt assembly (`assembleTurnMessages`) and recomposed the same way
  on replay (`replayHistory`). The join reproduces the old byte layout exactly,
  and a test pins that byte-parity. Nothing in the cacheable prefix moved — that
  is the system prompt plus the tool definitions
  ([PROMPT-CACHE-CONTRACT.md](PROMPT-CACHE-CONTRACT.md)), neither of which this
  touches — and the message tail the rolling recency breakpoints cache replays
  byte-for-byte as before, so the split costs no cache hits either.
- **The branch copy carries the user's text and none of the suffix.** The copy
  query does not select the column, on the owner's own fork as well as a
  teammate's: injected context is per-turn derived state naming another
  conversation's files, and the branch recomputes its own on its first turn.
- **Legacy rows are stripped by marker at branch time**
  (`agent.StripLegacyInjectedContext`), because rows written before 056 still
  embed the blocks in their text. The strip cuts at the earliest marker in the
  list above, and the blocks are always appended contiguously at the end, so it
  removes later blocks too — including ones added after that list was written.
  It matches the full separator + bold header, so a user who merely types
  `**User attached files:**` in a sentence is not truncated.
- **Nothing else publishes it by accident.** `agent.HistoryEntry.InjectedContext`
  is `json:"-"`: the same struct is projected straight into the public share
  snapshot and the team-shared read view, which expose the transcript only.

### API shape (for the transcript renderer)

`GET /conversations/{id}` returns each history entry as:

```json
{
  "id": 1234,
  "role": "user",
  "type": "text",
  "content": { "text": "what is the CPM by channel?" },
  "injected_context": "\n\n---\n**User attached files:**\n- `spend.csv` (…)\n"
}
```

- `content.text` — what the user typed, nothing appended.
- `injected_context` — `string`, **omitted when empty**, present only on user
  text entries. Render it *outside* the user's bubble (a collapsed system note)
  or not at all.

The live turn stream matches: the `user.message` SSE frame carries
`{"text": …, "injected_context": …}`, with the same omit-when-empty rule, so a
reload and a live turn agree.

Rows written before migration 056 have `injected_context` **NULL** and the
blocks still inside `content.text`. A client must tolerate both and must not
assume an old conversation's user bubble is free of injected markup.

`NULL` there is not the same as `''`, and the difference is the point. The
column is nullable with no default precisely so that a pre-split row (`NULL`)
can be told apart from a post-split turn that simply injected nothing (`''`).
Only the former may be run through the marker-based legacy strip on the branch
path — the strip cannot tell an injected block from a user who typed one, and a
"---" rule followed by `**Shared file library**` is what someone documenting
fleet writes. See ADR-0058; do not add `NOT NULL DEFAULT ''` to this column.

## Outgoing email attachments

An email tool's `content_file`, `attachments` and `inline_attachments` name
files by path. The email tools are `send_email`, `preview_email` and every
outbound send, `send_template_email` included (`agentcore.HasEmailFileArguments`,
the one predicate staging and every dispatch use). Every file-bearing key
(`content_file`, `attachments`, `inline_attachments`, and nested attachment
`path` or `file`) must use its exact lowercase name without surrounding
whitespace or duplicate keys; `content_file` and attachment paths must be
strings (`attachments` and `inline_attachments` must be JSON arrays, an entry
cannot specify both `path` and `file`, and whitespace-only values are refused)
so a case-insensitive or non-stripping connector cannot read an unchecked file.
Those paths are confined to the sending run in two steps
(`internal/tools/email_materialize.go`):

- **When a card is staged**, `content_file` is read (up to 10 MiB, regular file
  only, inlined into `content` with `content_file` deleted) and every
  attachment path must lie in the conversation's own workspace directory or the
  staged shared-file library (`shared/<name>`). A file that already exists is
  resolved through its links and must still land there and be a regular file.
  An attachment that does not exist yet is accepted here and checked at send
  time.
- **Right before the connector is called**, any remaining `content_file` is
  inlined under the same workspace/shared-library containment and
  `SnapshotEmailAttachments` resolves each attachment path again, opens it
  through `os.Root`, requires a regular file on the opened descriptor, and
  copies it (30 MiB in total per email) into a private directory under
  `<EMAIL_ATTACHMENT_DIR>/outbound/`, which no sandbox mounts. The connector is
  given the copies, which are removed once the call has finished.

The second step runs for every email dispatch in a chat turn, whether or not
a card was shown: an approved card (httpapi `runStagedTool`), and a call that
runs without one, through session pre-approval, conversation auto-approve or a
self-addressed patrol email (`agentcore.Deps.PrepareEmailAttachments`, which
the chat driver binds to the conversation). A path outside the conversation's workspace and
the shared library refuses the send.

Scheduled task runs take the same `content_file` and attachment steps, anchored
to the run's working directory instead of a conversation
(`MaterializeContentFileMapInDir` and `SnapshotEmailAttachmentsInDir`, bound in
`internal/scheduledrun`): the job's own directory (`tasks/<lineage>/`, the only
part of the workspace root its sandbox mounts, ADR-0097) or the shared-file
library, which that sandbox also mounts and reaches through the job
directory's `shared` link. Two
settings widen the working directory, and the attachment rule with it,
exactly as they widen the sandbox: a worktree run anchors to its worktree,
and under `FLEET_SCHEDULED_SHARED_WORKSPACE=1` (or when the job directory
could not be created) the run works in the workspace root itself.

The content is copied when the email is sent, so a file changed between
staging a card and approving it is sent as it is at approval time. The card
does not record a hash of the bytes.

An attachment item is either an object with a `path` (or the inline `file`
alias, `{"path": "logo.png", "cid": "logo"}`) or a bare path string
(`"report.xlsx"`). Both shapes are checked, copied and rewritten the same way,
and each keeps its shape.

**The copies are named by absolute path, and the connector must be allowed to
read them.** The connector is an MCP subprocess with its own working directory
(a scheduled run's `mcp-runs/task-<id>/`), so fleet resolves
`EMAIL_ATTACHMENT_DIR` to an absolute path when it loads its configuration
(the default `./data/attachments` is relative to the service's working
directory, `/var/lib/fleet` under `deploy/fleet.service`). A connector that
allowlists the directories it reads from does not list
`<EMAIL_ATTACHMENT_DIR>/outbound/`, which is deliberately outside the
workspace root, so fleet adds it: at spawn time, an env key whose name ends in
`ALLOWED_DIRS` and whose path list already contains `${FLEET_WORKSPACE_ROOT}`
gets the absolute outbound directory appended
([MCP-BUNDLE-ENV.md §1a](MCP-BUNDLE-ENV.md)). Only that directory is added,
not the attachment directory around it (uploads, downloads), and a connector
whose bundle entry does not admit the workspace root gains nothing. Until both
fixes shipped, a scheduled email with an attachment failed with "Inline
attachment file not found". What it does not do: the copies sit in
randomly named directories that exist only for the duration of one send, so a
connector that admits the outbound directory could still, while another send is
in flight, read that send's copy through a non-send tool argument that fleet
does not rewrite.

## What this does not fix

**Cross-conversation visibility of the workspace root.** The workspace root is
a single read-write mount shared by every sandbox, with one directory per
conversation inside it. `bash`/`run_python` in conversation B can therefore
still read `<WorkspaceRoot>/<conversation A>/…` — including A's staged
attachments — and can enumerate the conversation directories with `ls`.

Four things to keep straight about that:

- It is **pre-existing and general**: it applies to every file an agent
  generates, not to attachments. `EnsureWorkspaceDir` has always said the
  isolation is at the DB row layer, not the filesystem.
- The **file tools** are already confined to the turn's own root (ADR-0036's
  fileop anchor); it is the two shells that see the whole mount.
- What ADR-0058 changes is that those paths are no longer *handed* to another
  conversation. They are not in copied messages, exports, or shared
  transcripts, and they name a directory the other party was never told about.
- The same mount lets a sandbox rename a conversation directory and leave a
  symbolic link in its place. Host-side code opens the conversation directory
  without following a link for every read, write, listing or staging step,
  with three exceptions that ADR-0036's 2026-11-18 amendment names: the file
  tools' input validation, which resolves the model's path on the host and
  reads nothing, and two other processes that are handed the path —
  host-side connectors and `git`. A conversation whose directory is a link is
  refused — its files answer 404, its turns fail to prepare their workspace —
  until an operator removes the link.

Closing it properly means per-conversation mounts, which means per-conversation
containers — the warm pool builds one container config at boot and hands warm
containers to whichever conversation claims one next, so this is a real
performance decision, not a patch. It is a **separate change**, deliberately
not attempted here.

Scheduled runs have since taken that change for themselves (#1897,
[ADR-0097](adr/0097-scheduled-sandbox-mounts-only-its-job-directory.md)): a
non-worktree scheduled run cold-starts a sandbox that mounts only its own job
directory, so a scheduled job can no longer read a conversation's directory
or another job's. Chat sandboxes still mount the whole root, so a chat can
still read another chat's directory and a scheduled job's — though `tasks/`
is now read-only to them, so they can no longer change a job's files, and
`mcp-shared/` and the root repository's `.git` and `.fleet-worktrees/` are
read-only to them too
([ADR-0118](adr/0118-host-git-and-workspace-git-dirs.md)).
