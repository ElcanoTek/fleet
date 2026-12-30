// readyReplies — which chats have a reply that finished and that the person
// has not looked at yet: GET /api/ready-replies (docs/READY-REPLIES.md). The
// sidebar marks them "Ready".
//
// One store for the whole page, like agentCapacity: the first subscriber
// starts one shared poll (only while the tab is visible), so a reply that
// finishes while the person is on another page, or in a chat this tab never
// streamed, is marked within seconds. Chat also reads it the moment a reply of
// its own ends. The server holds the marks, so they survive a reload and clear
// on every device at once.

import { useLayoutEffect, useSyncExternalStore } from "react";
import { startVisibleInterval } from "@/app/shared/lib/visibleInterval";

/** Chat id → when its reply finished, in unix ms. */
export type ReadyReplies = ReadonlyMap<string, number>;

export const READY_REPLIES_POLL_MS = 15_000;
/** A read that has not answered by then fails, so it cannot hold up the next. */
export const READY_REPLIES_TIMEOUT_MS = 10_000;

const NONE: ReadyReplies = new Map();

let ready: ReadyReplies = NONE;
// What this page already saw: a read that left before its "seen" landed would
// bring the mark back. A reply that finished later is past it, and shows.
const seenThrough = new Map<string, number>();
let unsupported = false;
let inflight: Promise<void> | null = null;
let again = false;
const listeners = new Set<() => void>();
let stopPoll: (() => void) | null = null;

export function readyReplies(): ReadyReplies {
  return ready;
}

function publish(next: ReadyReplies): void {
  if (next.size === ready.size && [...next].every(([id, at]) => ready.get(id) === at)) return;
  ready = next;
  for (const l of listeners) l();
}

/**
 * Reads the marks. A call made while a read is on its way is owed another
 * after it: that read may have left before the reply this call is about ended.
 */
export function refreshReadyReplies(): Promise<void> {
  if (unsupported) return Promise.resolve();
  if (inflight) {
    again = true;
    return inflight;
  }
  inflight = (async () => {
    do {
      again = false;
      await read();
    } while (again && !unsupported);
  })().finally(() => {
    inflight = null;
  });
  return inflight;
}

async function read(): Promise<void> {
  try {
    const res = await fetch("/api/ready-replies", {
      cache: "no-store",
      signal: AbortSignal.timeout(READY_REPLIES_TIMEOUT_MS),
    });
    if (res.status === 404 || res.status === 501) {
      // A server older than the page. It cannot start answering without a
      // deploy, and that reloads the page.
      unsupported = true;
      stopPolling();
      publish(NONE);
      return;
    }
    // A failed read keeps the marks: they are news, not a live number.
    if (!res.ok) return;
    const body = (await res.json()) as { ready?: unknown } | null;
    if (!body || typeof body.ready !== "object" || body.ready === null) return;
    const next = new Map<string, number>();
    for (const [id, at] of Object.entries(body.ready)) {
      if (typeof at === "number" && at > (seenThrough.get(id) ?? 0)) next.set(id, at);
    }
    publish(next);
  } catch {
    /* As for a failed read: the next one says. */
  }
}

/**
 * The person is looking at this chat: its mark comes off here at once, and on
 * the server for their other tabs and devices. If that write fails, the next
 * read brings the mark back, and the chat being on screen clears it again.
 */
export function markReplySeen(id: string): void {
  const through = ready.get(id);
  if (through === undefined) return;
  seenThrough.set(id, through);
  const next = new Map(ready);
  next.delete(id);
  publish(next);
  const failed = () => {
    if (seenThrough.get(id) === through) seenThrough.delete(id);
  };
  void fetch("/api/ready-replies/seen", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ conversation_id: id, through }),
    // It outlives the page: looking at a reply and closing the tab counts.
    keepalive: true,
  }).then((res) => {
    if (!res.ok) failed();
  }, failed);
}

function subscribe(onChange: () => void): () => void {
  listeners.add(onChange);
  if (!stopPoll && !unsupported) {
    stopPoll = startVisibleInterval(() => void refreshReadyReplies(), READY_REPLIES_POLL_MS);
    void refreshReadyReplies();
  }
  return () => {
    listeners.delete(onChange);
    if (listeners.size === 0) stopPolling();
  };
}

function stopPolling(): void {
  stopPoll?.();
  stopPoll = null;
}

export function useReadyReplies(): ReadyReplies {
  return useSyncExternalStore(subscribe, readyReplies);
}

/**
 * Clears the mark of the chat on screen: when it opens, when a reply finishes
 * in it, and when the person comes back to the tab. `id` is null while
 * something else covers the chat. Before paint, so the open chat's own row
 * never flashes "Ready".
 */
export function useSeeOpenReply(id: string | null): void {
  const at = useReadyReplies().get(id ?? "");
  useLayoutEffect(() => {
    if (!id || at === undefined) return;
    const see = () => {
      if (document.visibilityState === "visible") markReplySeen(id);
    };
    see();
    document.addEventListener("visibilitychange", see);
    return () => document.removeEventListener("visibilitychange", see);
  }, [id, at]);
}

/** Test seam: forget everything between cases. */
export function _resetReadyRepliesForTests(): void {
  stopPolling();
  listeners.clear();
  seenThrough.clear();
  ready = NONE;
  unsupported = false;
  inflight = null;
  again = false;
}
