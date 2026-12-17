import { t as tr } from "@/app/lib/i18n";

// What deleting a chat does to a reply that is still being written in it, for
// the delete confirmations (QA #2102). Since the owner's delete stops the
// chat's work before its rows go (internal/httpapi/conversation_removal.go:
// the running turn gets the owner's Stop, and what is queued behind it is
// cancelled), a person deleting a chat that is still replying is told that the
// reply stops. A chat that is not replying says nothing about it.
//
// "Replying" is what the server says when the confirmation opens
// (runningReplies.ts: GET /conversations/inflight), so a reply this page is
// not following, such as one started on another device or by a Multiplayer
// participant, is named too. When the server gives no answer, what this page
// knows stands in: the chats it is following a turn in (streamingConvs, the
// same set that draws a row's pulsing dot).

/** "This chat is still replying; …" — or "" for a chat that is not. */
export function deleteStopsReplyText(replying: boolean): string {
  return replying ? tr("This chat is still replying; deleting it stops the reply.") : "";
}

/**
 * The line for a delete of several chats: how many of them are still
 * replying. A delete of one reads as the single delete does.
 */
export function bulkDeleteStopsRepliesText(total: number, replying: number): string {
  if (replying <= 0) return "";
  if (total === 1) return deleteStopsReplyText(true);
  return replying === 1
    ? tr("One of these chats is still replying; deleting it stops that reply.")
    : tr("{0} of these chats are still replying; deleting them stops those replies.", [replying]);
}
