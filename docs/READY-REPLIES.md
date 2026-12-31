# Ready replies: which chats have an answer you have not seen

With several chats running, a person could not tell which had finished without
opening each one. A chat whose reply finished while they were elsewhere now
says so in the sidebar: a check and **Ready** at the row's right edge, and the
title in bold. Opening the chat clears it.

## What shipped

- **What marks a chat.** A reply that ran to completion, for the person it was
  for: the one who sent the message (in a Multiplayer chat, the sender, not the
  owner), or whose approval the assistant carried on from. The mark is written
  after the reply is stored and before `turn.completed` is sent
  (`agent.TurnInput.OnReplyStored`), so a client that hears "done" finds it.
- **What never does.** A stopped or failed reply, a patrol or timer run (those
  have results and alerts of their own, [PATROL-ALERTS.md](PATROL-ALERTS.md)),
  and a chat a webhook started.
- **What clears it.** Having the reply on screen in a visible tab: when the
  chat is opened, when a reply finishes in it, and on coming back to the tab.
  The page compares the mark's last message row with how far its transcript
  goes, so the older copy Chat draws first on a return clears nothing. A project's
  page or a teammate's read-only chat covering it does not count, nor, on a
  phone, the board of dashboard view. The client
  sends the finish time it saw, so a reply that ended later keeps its mark.
- **Where it shows.** On the chat's row wherever that is (Chats, Pinned, a
  project, search results, the top of the sidebar), on every page with the
  sidebar. A **folded project** shows it for the chats it hides, and now also
  shows when one of them waits for an approval, which it did not before.
- **Order** (`RowStatus.tsx`): a reply being written, then a waiting approval,
  then Ready, then everything else a row can say. **Status on rows** in
  Customize turns the mark off, bold title included; the sentence still reaches
  a screen reader.
- **Told once, with a way back.** The first time a mark shows, a line over the
  lists says what it is, with **Undo** and **Got it** (`ChangeNotice`, until
  2027-03-01). Undo, or **Ready on finished replies** in Customize
  (`ready_off`), turns off this mark alone.

## How it works

- `chat.ready_replies` (migration 0234): one row per person and chat, present
  exactly while the mark is. Times are unix milliseconds. It goes with the
  account and with the chat. Nothing is backfilled.
- `GET /ready-replies` → `{"ready": {"<chat id>": {finished_at, last_message_id}}}` and
  `POST /ready-replies/seen` `{conversation_id, through}`: the caller's own
  marks only. A Viewer may call both: having looked changes nothing.
- `web/src/app/shared/lib/readyReplies.ts`: one store per page. It reads when a
  reply ends in Chat, and every 15 seconds while the tab is visible, which is
  how a reply that finishes while the person is on another page is caught.

The marks live on the server, not in the browser, so they survive a reload and
clear on every device at once.

## Honest scope / deferred

- Another page learns of a finished reply at its next read, up to 15 seconds
  later.
- The mark says a reply finished, not that it was read to the end.
- A failed reply is not marked; the chat shows the failure when it is opened.
- A folded **Chats** or **Pinned** section does not carry a mark of its own.
- A reply that ran for more than two minutes and is still Ready 20 seconds
  later also sends a browser notification, to people who turned those on
  ([PUSH-NOTIFICATIONS.md](PUSH-NOTIFICATIONS.md)).

## Tests

`internal/store/ready_replies_test.go`, `internal/httpapi/ready_replies_test.go`
(which turns mark, on the real engine), `internal/agent/manager_reply_stored_test.go`
(the order), `web/src/app/shared/lib/readyReplies.test.tsx`,
`web/src/app/chat/ui/ConversationSidebar.ready.test.tsx`, and
`web/e2e/live/ready-replies.spec.ts` on the real server.
