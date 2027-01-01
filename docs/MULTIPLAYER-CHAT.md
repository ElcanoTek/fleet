# Multiplayer chat mode

Multiplayer chat mode lets multiple people on a team jump into the same live
conversation and send turns directly using their own signed-in identity,
personal memories, skills, and per-user MCP connector credentials — distinct
from read-only team sharing (`team_visible` + branch-to-continue) and public
share links (`/shared/{token}`).

## How it works

### Database & audience model (migration 093)

`093_conversation_multiplayer.sql` adds three columns to `conversations`:

- `multiplayer BOOLEAN NOT NULL DEFAULT FALSE`
- `multiplayer_participants TEXT NOT NULL DEFAULT '[]'` (JSON array of normalized emails explicitly added)
- `multiplayer_excluded TEXT NOT NULL DEFAULT '[]'` (JSON array of normalized emails explicitly removed)

When an owner enables Multiplayer mode on a conversation (`SetConversationMultiplayer`):

1. If the owner belongs to a team (`users.team_id != ''`), the conversation is
   stamped with `team_visible = TRUE`, `team_shared_with = <team>`, and
   `team_shared_with_id = <teams.id>` under the team advisory lock
   (`lockTeamNamesTx`). By default, every member of that team (verified by both
   name and `teams.id`) is permitted to participate unless listed in
   `multiplayer_excluded`.
2. If the owner has no team (`users.team_id == ''`), any authenticated user on
   the Fleet instance can participate unless listed in `multiplayer_excluded`.
3. Specific users listed in `multiplayer_participants` can participate even if
   they are outside the owner's team, and anyone listed in
   `multiplayer_excluded` is denied multiplayer access.
4. Turning Multiplayer mode off (`multiplayer = FALSE`) clears `team_visible`,
   `team_shared_with`, and `team_shared_with_id` unless the conversation is
   currently filed in a project that is itself shared with that same team.
5. Team/project revocation lifecycle paths (leaving or changing teams, deleting
   a user, unsharing or deleting a project, moving a conversation out of a
   shared project) clear `multiplayer = FALSE` alongside `team_visible = FALSE`
   so revoking a team stamp never widens access to the whole instance.
6. A Lockdown chat is never Multiplayer: turning it on is refused (409), and
   no participant can open, list, follow a team link into or write into one.
   Under `FLEET_LOCKDOWN_ONLY` every chat is a Lockdown chat, including one
   created (or branched from one created) before the switch, whose own
   `lockdown` column is still false. The store learns the switch at boot
   (`Store.SetLockdownOnly`) and its access rule reads the column OR the
   switch, so all of those paths, and the shared list (`?scope=shared`) and
   what is built on it, shut participants out of a chat shared before the
   switch, and the team listing (`?scope=team`) reports it as not
   Multiplayer. A participant's own approval cards in it can no longer be
   decided, stopped, decided as a group or read back: every card route
   takes the chat's access check before reading the card (404, the same as
   the Slack and Teams cards answer);
   a pending one is left for the expiry sweep's default deny. Its owner can
   still take people off it or turn Multiplayer off, which updates only the
   lists: the owner's current team is not stamped onto the chat, so a
   narrowing never shows it to a team it was not shown to. Adding anyone, or
   dropping an exclusion, is refused. Nothing rewrites the
   row, so turning the switch off restores the chat as it was shared
   (`TestLockdownOnlyShutsParticipantsOutOfPreSwitchChat`,
   `TestLockdownOnlyRefusesWideningMultiplayer`,
   `TestLockdownOnlyRemoveDoesNotShareWithTheTeam`,
   `TestLockdownOnlyTeamListingMasksMultiplayer`,
   `TestLockdownOnlyShutsParticipantsOutOfTheirCards`).

### Per-turn sender identity & isolation

When an allowed participant submits `POST /chat` on a multiplayer conversation:

- **Turn identity (`user`):** The turn runs under the **submitting user's**
  email (`userFromCtx`), not the conversation owner's:
  - `${FLEET_USER_EMAIL}` (`MCPUserIdentity`), remote MCP overlay connections,
    and bundled connector credential seats resolve against the sender's own
    account and preferences (`effectiveOptionalMCPServersForCaller` intersects
    the conversation's enabled optional connectors with the sender's
    `optionalServerWhitelist`).
  - User skills (`materializeUserSkills`) and user persona layers resolve for
    the sender without exposing the owner's private persona instructions.
  - Personal memories are the sender's too, but only those this chat's audience
    allows (`memoriesForTurn`, [ADR-0129](adr/0129-personal-memories-in-shared-chats-follow-the-audience.md)):
    all of them while the owner alone has written in the chat, then only those
    the sender allowed in team chats, and none when people outside the sender's
    team can open it. A participant's first turn marks the chat for good
    (`outside_input`), before it runs. See
    [`MEMORY.md`](MEMORY.md#in-a-shared-chat).
  - Private workspace subtrees (`attachments/` and `user-skills/`) are isolated
    per sender via `activateTurnPrivateWorkspace` and
    `restoreTurnPrivateWorkspace`: before a non-owner participant's turn stages
    attachments or materializes user skills, the owner's `attachments/` and
    `user-skills/` are moved out of the conversation workspace into a host-only
    control-plane stash directory (outside `FLEET_WORKSPACE_ROOT`) and replaced
    with the participant's own staged `attachments/` for the duration of the
    turn; when the turn finishes (before the turn lock is released), the
    participant's `user-skills/` directory is removed, their `attachments/` are
    moved back to their per-participant stash, and the owner's `attachments/`
    and `user-skills/` are restored.
  - Each of those moves is a rename. When the stash and the workspace are on
    different filesystems (the Helm chart keeps them on separate claims), the
    rename fails with `EXDEV`, and only then is the tree copied and the
    original removed; any other failure of the rename is an error. The copy
    keeps what the rename keeps, as far as a copy can (`copyDirBetween`):
    - every symbolic link stays a link with the same target, whether it is
      relative, absolute, to a directory or dangling; it is read and
      recreated, never followed;
    - files and directories keep their permission bits;
    - names in the tree that are hard links to one file stay one file;
    - the holes of a sparse file stay holes, so the copy takes no more disk
      than the original.

    It does not keep everything:
    - setuid, setgid and sticky bits are dropped;
    - a file also linked from outside the tree arrives as a file of its own,
      because a hard link cannot span two filesystems;
    - modification times are not kept;
    - a FIFO, socket or device node holds no data and is left out. One
      warning in the server log per copy counts them and names the first
      few.

    A directory the sandbox made read-only does not stop a move. It gets
    owner write for the rename that changes its parent, and its own mode
    back afterwards. A source file or directory its owner cannot read gets
    owner read (and search) while it is copied, then its own bits back. A
    process stopped between those two steps leaves the added owner bits on
    the source. A tree is made writable before it is removed.

    The copy is written under a name of its own beside the destination, and
    the original is removed only once the copy is complete under its final
    name: it is first renamed aside, to another such name. Those names are
    `.fleet-move-` followed by 16 random hex digits, and no rename of a move
    replaces an entry already there. So a move that is cut short (an error,
    a crash) leaves the whole original, the whole copy or both, never a
    partly removed tree under its real name. Each swap, and the recovery of
    an interrupted one, removes those leftovers from every directory it
    moves through, once, before its first move there, and touches no other
    name.

    The end of a participant's turn, and a recovery, always bring the
    owner's stashed directories back, over whatever the conversation
    directory holds at their names. When a move
    across filesystems stopped with both copies whole, that is the same
    files. Otherwise it is the sandbox's own: a sandbox process can outlive
    a participant's turn (the persistent REPL keeps one across turns, and a
    pod can still run briefly after it is deleted) and make an
    `attachments/` there after the participant's has left. Kept instead,
    it would stand in for the owner's, and the next participant turn would
    move it over the owner's stashed one. The owner cannot have changed the
    conversation directory's copy in between: while a swap is under way or
    unfinished, every owner turn and every request for the workspace's files
    runs the recovery first. The stash is empty afterwards, so files the
    owner deletes later do not come back.

    A leftover can hold anyone's private files, and the ones in the
    conversation directory sit where the sandbox and the workspace routes
    look. So every path with a component that begins with `.fleet-move-` is
    private (`isPrivateWorkspacePath`): it is never an output or listed, and
    the workspace file route serves it to no one, by its own name or
    through a link. Names that begin with `.fleet-move-` are reserved:
    an entry named exactly `.fleet-move-` and 16 lowercase hex digits in a
    directory a swap moves through (the top of the conversation directory,
    the owner's and the participant's stash) is removed as a leftover. The
    chat guide tells users both (`fleet-guide/chat.md`, **Files the
    assistant makes**).

    Before December 2026 (follow-up to the #2102 QA round) the move behaved
    differently, and the first four differences lost files:
    - it left out every symbolic link inside `attachments/` and
      `user-skills/`, so on such an install each participant swap lost the
      links;
    - a read-only directory made the removal of the original fail partway,
      after the copy was in place, on one filesystem as well, since the
      rename of a read-only directory then fell back to the copy. The next
      recovery or turn then replaced the whole copy with what was left of
      the original, and every later turn of the conversation failed until
      the directory was made writable again;
    - its copy in progress was written to `attachments.tmp` or
      `user-skills.tmp`, so a move whose rename failed removed a file of the
      chat with that name;
    - the recovery left the owner's directory in the stash whenever the
      conversation directory held anything at its name, and the next
      participant turn moved that entry over it: after the sandbox had made
      an `attachments/` there, the owner's attachments were lost. A chat an
      earlier version left that way gets the owner's stashed directory back
      at its next turn or the server's next maintenance pass, whichever
      comes first, over what the conversation directory holds then;
    - it reset modes to 0644 for files and 0755 for directories;
    - it wrote each hard link out as a separate file, and the holes of a
      sparse file as zeros.
  - Approved actions read the workspace under the same isolation, for the
    person who approved it: an approved bash command and the reads of an
    approved call's workspace-file references (`takeApprovalSandbox`), and the
    copies of an approved email's attachments (`isolateApprovalWorkspace`,
    which puts the approver's own user skills back too). A participant's
    approved email therefore attaches their own uploads and skills and never
    the owner's. The copy and the file-reference read share a turn of the
    approver's that is running (`joinHeldPrivateWorkspace`), so a card
    approved mid-turn still sends at once, and wait for a turn running with
    someone else's view until the approval is stopped or its approver loses
    access. An approved bash command waits for any running turn (the
    approver's own included: sharing would hold the swap lock for the whole
    command); it and the file-reference read also stop waiting when their
    timeout ends or the account is being deleted; a card's Stop
    (critical_tool_stop) ends the wait of its own attachment copies,
    file-reference reads and seat opening too.
    Nothing is swapped in once a wait has ended, and access is read again
    under the workspace lock before anything is swapped
    (`activateApproverWorkspace`), or under the swap lock before a shared
    view is read, so an approver who lost access during the wait is refused
    even when the revocation's cancel never reached the approval. A shared
    view holds the swap lock (which every swap and a turn's end wait for)
    only while it is read: a file-reference read takes its sandbox before it
    joins and closes it after, and an approval waiting to join stops waiting
    the same way as the other waits. The connector itself
    still receives the conversation directory as `${FLEET_WORKSPACE}` without
    that isolation, so a connector that reads files there by path during a
    participant's approved call sees the owner's.
  - A card's email preview, built again whenever the chat is loaded, inlines
    images from `attachments/` and `user-skills/` only while those directories
    hold the files of the person the card is for
    (`workspaceShowsOwnPrivateFiles`, the rule the workspace file download
    uses); otherwise that image is left as a `cid:` reference. Images the agent
    wrote elsewhere in the workspace are inlined for everyone.
  - Approval cards (`newTurnStager`), memory proposals, and input-queue rows are
    scoped to the sender.
- **Steer isolation:** Mid-turn `mode: "steer"` submissions are injected into a
  running turn's `steerMailbox` only when the submitting user matches the active
  turn's sender (`pgtext.SameEmail(entry.steer.user, user)`). Steers submitted
  by another participant remain queued and drain as their own turn under that
  participant's identity.
- **Stop isolation:** A participant's Stop (`POST /conversations/{id}/cancel`
  by a non-owner) stops only their own work: their running turn and, for the
  default `scope=all`, every input of theirs accepted before the Stop that has
  not finished. One that has not started is cancelled: queued, claimed by a
  drain, or a direct send whose turn is still being prepared, with or without
  an `input_id` (the browser sends none into an idle chat). One the cancelled
  turn was running whose input had not committed (its drained input, an
  injected steer) is marked stopped, so the turn's settlement, or boot
  recovery after a restart, cancels it rather than return it to the queue.
  It records a Stop boundary for that participant alone
  (`beginParticipantStopSweep`), so the gate that keeps the owner's Stop from
  being outrun (the drain interlock, then the acceptance-sequence and
  generation checks at claim, at registration and when a row commits)
  refuses their pre-Stop inputs and no one else's. A message whose row commits
  just after the Stop's sweep is acknowledged as cancelled, not as queued.
  With nothing of theirs to stop it answers 403: the rest of the chat is the
  owner's to stop. The Stop starts the queue again only if it held a drain
  off, so another participant's inputs keep their order.
- **Transcript & SSE attribution:** Both initial and steered user entries carry
  `sender_email` (`TextContent.SenderEmail` and `user.message` SSE frames), and
  the model's injected turn context notes `[Multiplayer chat: message sent by <email>]`
  so the assistant knows which teammate is speaking.
- **No re-send of a teammate's turn:** Edit, Retry, Regenerate, Retry with and
  Switch & retry delete the last user turn (`/truncate?mode=edit_last`) and post
  its text to `/api/chat` as the presser's own turn, so a teammate's turn re-sent
  by the owner would run as the owner (the owner's persona layer, connector
  accounts, session pre-approvals and approval mode) under the owner's name.
  The web offers them only when the last user turn's `sender_email` is empty or
  the viewer's own, compared case-insensitively (`isResendablePrompt`): a
  Multiplayer chat stamps the owner's turns too, so an empty sender is not the
  test. The server cannot tell a re-send from a message the owner typed, which
  is why the gate is in the client. The web offers Edit, Retry, Regenerate and
  Retry with to the owner only, and `/truncate` is the owner's alone: anyone
  else, a participant included, gets a 404 and nothing in the chat changes,
  its auto-submit countdowns included.
- **Participant redaction:** Non-owner participants never receive the owner's
  `optional_mcp_servers_enabled`, `mcp_accounts`, `labels`, `share_token`,
  `parent_conversation_id`, or `auto_approve` on `store.Conversation` JSON
  responses, and another sender's `injected_context` (attachment paths,
  workspace inventory, shared library listing) is stripped from `GET /conversations/{id}`,
  `GET /conversations/{id}/export`, `GET /conversations/{id}/stream`, and
  `GET /conversations/{id}/events`. Live and replayed `queue.updated` SSE frames
  are filtered per viewer so one participant's queued drafts never overwrite
  another participant's visible queue.
- **On screen, working trace is the sender's and shown cards are everyone's:** another
  sender's tool calls, tool results and reasoning are dropped from a
  participant's history read and live stream (`isPrivateTurnTraceEntry`,
  `sanitizeTurnEventForViewer`), so a participant's screen is not filled with
  the workings of turns they did not send. The one exception is a card the assistant
  showed: a `show_ui` call paired with its `UI_DISPLAYED` result
  (`sharedCardEntries`). A shown card is rendered output, like the reply text,
  and [dashboard view](DASHBOARD-VIEW.md) builds its panels from it; without
  it a participant's board is empty on a chat whose panels another person's
  turns built. A card the server refused (`UI_INVALID`) or never answered was
  not shown, so its raw input stays private. Live, the other participants never
  receive the `tool.call` frame (the card may yet be refused); they receive the
  `UI_DISPLAYED` `tool.result` frame with the call's `input` copied onto it,
  and the web draws the card from that one frame. If the call frame is no
  longer in the replay window the card is not delivered live and arrives with
  the next history read.
- **The assistant works from one history.** The model replay
  (`redactHistoryForSender`) is the same for every participant, working trace
  included: a teammate's or a patrol's tool calls, tool results and cards are
  replayed as the sender's own are. People who share a chat share what was done
  in it, and the assistant has to see the chart, file or query a teammate's
  turn produced to continue from it. So the screen rule above is about clutter,
  not secrecy: what a teammate's connector returned is not drawn on another
  participant's screen, but the assistant has it and can say it. Turn
  Multiplayer mode on for a chat only with people who may see what its turns
  fetch. One replay for everyone is also what the replay machinery assumes
  (tool results paired with calls by id, compaction records as positions in
  the message sequence, the prompt cache as a prefix of it). What stays with
  its sender in the replay is what only works for them: the injected context
  of their messages (attachment paths, workspace inventory) and the images
  they attached; and what their turns cost. An in-chat patrol runs as the
  participant who created it and gets the same replay.

### Per-instance default (`team_chats_shared_by_default`)

Operators can enable **Multiplayer team chats by default** via
`FLEET_TEAM_CHATS_SHARED_BY_DEFAULT=true` or live in **Settings → Admin → Features**
(`team_chats_shared_by_default`). When enabled:

- Every new unfiled or team-project conversation (outside Lockdown mode) created
  by a user with a non-empty `team_id` automatically starts with
  `multiplayer = TRUE` and `team_visible = TRUE`.
- Conversations created by teamless users or inside a private personal project
  remain private by default until the owner explicitly turns Multiplayer mode on
  in the Share dialog.
- A **branch** is not a new chat for this setting: it always starts private
  ("Only you"), whatever the source's sharing was — the owner's branch of an
  "Only you" chat or of their own Multiplayer chat, and a teammate's branch
  filed into a team project, alike. A branch is a copy the brancher owns,
  private until they share it
  ([ADR-0057](adr/0057-team-shared-chats-live-in-team-shared-projects.md) §5);
  `POST /conversations/{id}/branch` never applies the default.
- Memories a team member saves are allowed in team chats unless they say
  otherwise, so a chat others join keeps using them
  ([ADR-0129](adr/0129-personal-memories-in-shared-chats-follow-the-audience.md)).
  Memories saved before stay as they are.
- Owners can still turn Multiplayer mode off or remove specific participants on
  any individual chat. Either one, like archiving the chat, forgets the
  approve/deny-for-this-chat decisions of everyone who loses access. Every
  change to who may act in a chat goes through one function,
  `revokeChatWideDecisions` (`internal/httpapi/chat_wide_decisions.go`):
  the roster and the Multiplayer switch, sharing a chat with the team or
  taking it back, archiving, the owner's delete and bulk delete, an
  administrator's move to the recycle bin or purge, the retention sweep,
  project and team changes, and an account's Fleet access revoked (Central
  Auth), its role made viewer (an administrator, Central Auth or
  `fleet chat user role`), or the account disabled or deleted. It checks
  each person holding a decision in the chat against the stored state (the
  chat's owner, or an active participant, whose account is enabled and not a
  viewer) and forgets the rest; a caller that knows who lost access also
  names them, so a restore that lands first does not keep their decisions.
  Sharing a whole-fleet chat with the owner's team keeps Multiplayer on, so
  only participants from other teams lose access. A role change made by the
  CLI in another process is seen when a decision is next used (it is checked
  then, and forgotten if its holder may no longer decide) and by the
  maintenance pass, which checks every chat holding a decision.
  `FLEET_LOCKDOWN_ONLY` is read at start, and decisions are in memory only,
  so turning it on starts with none.
- A decision clicked on an action that is still running is recorded only
  when the action ends, and only if its approver can still decide in the
  chat then and no revocation has covered them since the click, so a
  revocation during the action is never undone by it, even when access is
  given back before the action ends. The click claims its decision before
  its access check, and every revocation revokes the claims it covers as
  well as the decisions already recorded (`SessionApprovalRegistry.Claim`,
  `registerSessionPolicyChecked`, `chat_wide_decisions_test.go` and
  `session_approval_revocation_test.go` in `internal/httpapi`). A
  `fleet chat user role` demotion and promotion back, both while one action
  runs and before a maintenance pass, is not seen: that process never tells
  this one.

### Web UI & API surface

- `GET /conversations?scope=shared`: lists conversations shared with the caller
  via Multiplayer mode or team visibility, powering the **Team chats** sidebar
  section (with a **Live** badge on multiplayer threads). It reads the
  caller's account once and decides every chat from it (`multiplayerAdmits`,
  the same rule `GetMultiplayerConversation` applies), so it sends the same
  few queries however many chats there are, one at a time. When the account
  cannot be read the listing fails instead of answering with fewer chats.
- **Every door opens it live.** A participant reaches the live chat — never the
  read-only team view and its Branch action — from a Team chats row, the
  project home, a search hit, a team link (`GET /conversations/{id}/team-link`
  answers `multiplayer`) and a branch's link back to its source
  (`branch_origin.source_multiplayer`). Each takes the answer from the server
  (`GetMultiplayerConversation`), and a live load the server refuses falls back
  to the read-only view when the chat is still team-shared. See
  [TEAM-SHARING.md](TEAM-SHARING.md#team-shared-chats).
- **An open chat follows the others' turns.** An idle, visible tab asks
  `GET /conversations/{id}/inflight` every 5 seconds: a teammate's running turn
  streams in, and one that has finished is read once from the chat, however
  long ago it ran (`catchUp`; see
  [CHAT-STREAM-RECOVERY.md](CHAT-STREAM-RECOVERY.md#coming-back-to-an-idle-chat)).
  A hidden tab asks nothing until it is shown again. Until QA #2101 only a chat with a patrol did this, so a
  teammate's message needed a reload.
- `GET /conversations/{id}/multiplayer` & `POST /conversations/{id}/multiplayer`:
  returns the multiplayer state + team roster (`roster`, `participants`,
  `excluded`), and lets the conversation owner toggle `multiplayer` or add/remove
  participant emails. Non-owners are rejected with `403 Forbidden` on all
  mutations.

## Shipped scope and deliberate deferrals

- **Shipped:** Migration `093_conversation_multiplayer.sql`, store and HTTP
  access control, owner-gated participant add/remove controls in the Share
  dialog, per-turn sender identity for MCP/memories/skills/approvals, sender
  badges on user bubbles, the **Team chats** sidebar section, and the
  per-instance `team_chats_shared_by_default` setting.
- **Deferred:** Real-time typing indicators or presence cursors for other
  viewers, per-participant role levels beyond owner vs. participant (e.g.
  co-owners allowed to mutate the roster or delete the conversation), and
  cross-user mid-turn steer injection into another user's active turn (deliberately
  queued as a separate turn so credentials and approvals never mix within a
  single turn).
