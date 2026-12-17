import { t as tr } from "@/app/lib/i18n";
import { useEffect, useState } from "react";

// Which of the owner's chats are still replying, for the confirmations of
// the actions that stop a reply (QA #2102).
//
// A delete stops whatever reply is running in the chat (the owner's Stop,
// conversation_removal.go). Archiving, stopping sharing and moving a chat out
// of its team's project end a Multiplayer participant's access, and that
// stops a reply the participant started (enforceMultiplayerRevocation); the
// owner's own reply keeps running. (A transfer is refused while a reply is
// running, so it stops none.) Every one of those is the owner's action on
// the owner's own chats, so each confirmation asks GET /conversations/inflight
// when it opens: one read that lists every chat of the caller's with a turn
// running, and whose turn it is (handleRunningTurns). It covers a selection
// of any size, and a reply this page is not following: one started on
// another device, or by a teammate. It lists only the caller's own chats, so
// no confirmation learns anything about a chat that is not theirs.
//
// The server's answer wins: a chat it does not list is not named even while
// this page still shows a reply in it, and one it lists is named even if this
// page has never seen it. A read that fails, or does not answer in time,
// falls back to what this page follows (the chats whose row shows the pulsing
// dot). The confirmation never waits on it past RUNNING_REPLIES_DEADLINE_MS,
// and what the action stops is decided by the server when it runs, whatever
// the dialog said.

// The caller's chats with a reply running: id → whose turn it is ("" when the
// server did not say, as for a webhook's turn).
export type RunningReplies = ReadonlyMap<string, string>;

// How long a confirmation holds its action for the answer. Past it, the read
// is dropped and the dialog says what this page knows.
export const RUNNING_REPLIES_DEADLINE_MS = 4000;

const RUNNING_REPLIES_URL = "/api/conversations/inflight";

/** Reads which of the caller's chats are still replying; null when the server could not say. */
export async function fetchRunningReplies(signal?: AbortSignal): Promise<RunningReplies | null> {
  if (signal?.aborted) return null;
  try {
    const res = await fetch(RUNNING_REPLIES_URL, { cache: "no-store", signal });
    if (!res.ok) return null;
    const body = (await res.json()) as { conversations?: unknown } | null;
    if (!Array.isArray(body?.conversations)) return null;
    const running = new Map<string, string>();
    for (const row of body.conversations as unknown[]) {
      const { id, started_by: startedBy } = (row ?? {}) as { id?: unknown; started_by?: unknown };
      if (typeof id !== "string" || !id) return null;
      running.set(id, typeof startedBy === "string" ? startedBy.trim() : "");
    }
    return running;
  } catch {
    return null;
  }
}

export type RunningRepliesState = {
  // The server's answer; null while it is out, or when it failed or ran out
  // of time (then the page's own knowledge stands in).
  running: RunningReplies | null;
  // False while the read is out, at most RUNNING_REPLIES_DEADLINE_MS.
  settled: boolean;
};

const CLOSED: RunningRepliesState = { running: null, settled: true };
const ASKING: RunningRepliesState = { running: null, settled: false };

/**
 * Asks the server which of the caller's chats are still replying each time
 * `open` turns true (a confirmation opening), and gives up after
 * RUNNING_REPLIES_DEADLINE_MS.
 */
export function useRunningReplies(open: boolean): RunningRepliesState {
  // undefined: no answer yet for this opening.
  const [answer, setAnswer] = useState<{ running: RunningReplies | null } | undefined>(undefined);
  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    const deadline = window.setTimeout(() => controller.abort(), RUNNING_REPLIES_DEADLINE_MS);
    let cancelled = false;
    void fetchRunningReplies(controller.signal).then((running) => {
      window.clearTimeout(deadline);
      if (!cancelled) setAnswer({ running });
    });
    return () => {
      cancelled = true;
      window.clearTimeout(deadline);
      controller.abort();
      // A confirmation opened again asks again: it never shows the answer of
      // an earlier opening as if it were current.
      setAnswer(undefined);
    };
  }, [open]);
  if (!open) return CLOSED;
  return answer ? { running: answer.running, settled: true } : ASKING;
}

/**
 * Whether a chat is still replying: the server's answer when it gave one,
 * else whether this page follows a reply in it.
 */
export function isReplying(
  conversationId: string,
  running: RunningReplies | null,
  following: ReadonlySet<string>,
): boolean {
  return running ? running.has(conversationId) : following.has(conversationId);
}

function sameEmail(a: string, b: string): boolean {
  return a.trim().toLowerCase() === b.trim().toLowerCase();
}

/**
 * The person whose reply stops when the owner ends the chat's sharing: the
 * one who started the running turn, when that is not the owner. "" when no
 * reply is running, or it is the owner's own, or the server did not say.
 */
export function participantReplying(
  running: RunningReplies | null,
  conversationId: string,
  ownerEmail: string,
): string {
  const startedBy = running?.get(conversationId) ?? "";
  if (!startedBy || !ownerEmail.trim()) return "";
  return sameEmail(startedBy, ownerEmail) ? "" : startedBy;
}

/**
 * The line for a confirmation that ends Multiplayer participants' access
 * (archive, stop sharing, moving the chat): the participant whose reply stops
 * with it. "" when there is none.
 */
export function participantReplyStopsText(participant: string): string {
  return participant
    ? tr("This chat is still replying to {0}, and that reply stops when they lose access.", [participant])
    : "";
}
