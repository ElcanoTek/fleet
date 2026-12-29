// Whether the server has something the open chat does not show, decided from
// a few numbers (docs/CHAT-STREAM-RECOVERY.md, "Coming back to an idle chat").
//
// GET /conversations/{id}/inflight carries, next to the running turn, two
// facts read from the database: how far the stored history goes
// (`history_mark`) and which of the viewer's cards are still open
// (`open_cards`). This module compares them with what the tab holds, so a
// chat is read again only when it moved on somewhere else, and says what must
// be kept when it is.

import type { Approval, Message } from "./history";

/** The server's history_mark (store.HistoryMark). */
export type HistoryMark = { lastId: number; rows: number };

/**
 * What this tab holds of a conversation's stored history. `rows` is null when
 * this tab removed a turn itself (Edit, Retry): how many rows went is the
 * server's to say, and the next comparison takes its count.
 */
export type HeldMark = { lastId: number; rows: number | null };

/** The server's open_cards (store.OpenCards). */
export type OpenCards = { approvals: string[]; running: string[]; memories: string[] };

export type StoredState = { mark: HistoryMark; cards: OpenCards };

const isCount = (v: unknown): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= 0;

export function parseHistoryMark(v: unknown): HistoryMark | null {
  const m = v as { last_id?: unknown; rows?: unknown } | null | undefined;
  return m && isCount(m.last_id) && isCount(m.rows) ? { lastId: m.last_id, rows: m.rows } : null;
}

/** The stored half of an /inflight answer; null when the server left it out. */
export function parseStoredState(probe: unknown): StoredState | null {
  const p = probe as { history_mark?: unknown; open_cards?: Record<string, unknown> | null } | null;
  const mark = parseHistoryMark(p?.history_mark);
  if (!mark || !p?.open_cards || typeof p.open_cards !== "object") return null;
  const ids = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []);
  const { approvals, running, memories } = p.open_cards;
  return { mark, cards: { approvals: ids(approvals), running: ids(running), memories: ids(memories) } };
}

/**
 * The held mark after a turn this tab followed named the rows it stored
 * (history.persisted). Ids only rise, so a row already counted (the prompt is
 * named twice, a replay names all of them again) is not counted again. A turn
 * this tab missed before its own leaves the count short of the server's,
 * which is what gives it away.
 */
export function advanceHeldMark(held: HeldMark, ids: readonly number[]): HeldMark {
  const added = new Set(ids.filter((id) => id > held.lastId));
  if (added.size === 0) return held;
  return {
    lastId: Math.max(...added),
    rows: held.rows === null ? null : held.rows + added.size,
  };
}

/** Whether the stored history is not the one this tab holds. */
export function historyMoved(held: HeldMark | undefined, stored: HistoryMark): boolean {
  if (!held) return true;
  return held.lastId !== stored.lastId || (held.rows !== null && held.rows !== stored.rows);
}

/**
 * Whether a card on screen was settled elsewhere, or one opened that is not
 * on screen. It reads the cards themselves, so a decision made in this tab,
 * whose card already says so, is no difference. `deferred` are the cards held
 * back until the older page with their turn is loaded (HistoryWindow).
 */
export function cardsMoved(
  messages: readonly Message[],
  stored: OpenCards,
  deferred: readonly Approval[] = [],
): boolean {
  const approvals = new Set(stored.approvals);
  const running = new Set(stored.running);
  const memories = new Set(stored.memories);
  const shown = new Set<string>();
  for (const a of [...messages.flatMap((m) => m.approvals ?? []), ...deferred]) {
    shown.add(a.id);
    if (a.status !== "pending" || approvals.has(a.id)) continue;
    // Still running there: the same card, unless it still asks here.
    if (!a.executing || !running.has(a.id)) return true;
  }
  for (const m of messages) {
    for (const p of m.memoryProposals ?? []) {
      shown.add(p.id);
      if (p.status === "pending" && !memories.has(p.id)) return true;
    }
  }
  return [...approvals, ...running, ...memories].some((id) => !shown.has(id));
}

/**
 * Whether the transcript holds a message the server never took. It exists only
 * here, with its Retry, so a reload would lose it.
 */
export function holdsUnsentMessage(messages: readonly Message[]): boolean {
  return messages.some(
    (m, i) =>
      m.role === "user" &&
      (m.notSent === true || (m.dbId === undefined && !m.steered && messages[i + 1]?.failed === true)),
  );
}

/**
 * keepRowIds gives the messages of a reload the ids they already have on
 * screen. A row is keyed by its message's id, and a reload numbers its
 * messages afresh, so without this every row is mounted anew: an opened tool
 * result closes, a form half filled in empties, and the reader's place moves.
 * A user message is matched by its stored row, a reply by its position after
 * one (its own last row changes when a card in it settles). A message that is
 * new takes an id from `freshId` on, which must be unused.
 */
export function keepRowIds(before: readonly Message[], loaded: Message[], freshId: number): Message[] {
  const held = new Map<string, number>();
  for (const [key, m] of rowKeys(before)) {
    if (!held.has(key)) held.set(key, m.id);
  }
  if (held.size === 0) return loaded;
  let next = freshId;
  return rowKeys(loaded).map(([key, m]) => {
    const id = held.get(key);
    held.delete(key);
    return { ...m, id: id ?? next++ };
  });
}

function rowKeys(messages: readonly Message[]): Array<[string, Message]> {
  let anchor = "start";
  let n = 0;
  return messages.map((m, i): [string, Message] => {
    if (m.role === "user" || m.kind === "summary") {
      anchor = m.dbId === undefined ? `local:${i}:${m.id}` : `row:${m.dbId}`;
      n = 0;
      return [anchor, m];
    }
    n += 1;
    return [`${anchor}/${n}`, m];
  });
}
