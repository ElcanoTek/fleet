# Needs-approval conversation filter

Users can narrow the chat sidebar to conversations that have an actionable
approval card waiting for their decision, and see waiting chats at a glance via
a quiet amber status indicator on each row.

## What shipped

- **Backend count (`internal/store/store.go`, `internal/store/multiplayer.go`):**
  - `store.Conversation.PendingApprovalCount` (`pending_approval_count`,
    `omitempty`) is populated on `ListFiltered` and for active Multiplayer
    conversations in `ListSharedAndMultiplayerConversations` via a single
    batched `GROUP BY` query (`conversationsWithPendingApprovals`).
  - Counts only rows with `status = 'pending'`, `user_email = <signed-in user>`,
    non-deleted conversations, and `(expires_at IS NULL OR expires_at = 0 OR
    expires_at > now)`.
  - Read-only team-shared chats never expose another user's pending approvals.
- **Sidebar filter & indicator (`web/src/app/chat/`, `web/src/app/shared/sidebar/RowStatus.tsx`):**
  - `ConversationFilter.needsApproval` and `filterConversations` filter to
    conversations with `(pending_approval_count ?? 0) > 0`.
  - **Chat list options** (`ChatsMenu`) includes a **Needs approval** checkbox
    with the current waiting-chat count and lights the filter dot when active.
  - A one-click **Needs approval** chip appears above the chat list whenever at
    least one conversation (own or active Multiplayer) is waiting on approval
    or the filter is active; **Clear** resets it alongside label/search filters.
  - `RowStatus` renders an amber dot (plus count when > 1) and screen-reader
    description (`Waiting for your approval`) right below active streaming
    priority.
  - The open conversation's count stays live as cards arrive over SSE or are
    resolved, excluding cards that are already approved and `executing: true`.
  - Unified sidebar search respects the active **Needs approval** filter across
    own, Multiplayer, and archived conversation results.

## Honest scope / deferred

- **Per-user only:** reflects approval cards awaiting the signed-in user's own
  decision (matching `GetPendingApprovals` and card claim authorization). It is
  not an admin-wide queue; admins use `fleet chats list --attention` or
  **Settings → Admin → Chats**.
- **Client-side filter state:** the **Needs approval** toggle is session-local
  UI state and is not persisted across reloads or added as a server query param.
- **Background chats:** while a user is viewing another conversation, newly
  staged cards in background chats appear on the next conversation-list refresh.
