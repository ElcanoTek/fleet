import { describe, expect, it } from "vitest";
import {
  advanceHeldMark,
  cardsMoved,
  historyMoved,
  holdsUnsentMessage,
  keepRowIds,
  parseStoredState,
  type OpenCards,
} from "./catchUp";
import type { Approval, Message } from "./history";

const user = (id: number, dbId?: number, more: Partial<Message> = {}): Message => ({
  id, dbId, role: "user", content: `u${id}`, state: "done", ...more,
});
const reply = (id: number, dbId?: number, more: Partial<Message> = {}): Message => ({
  id, dbId, role: "assistant", content: `a${id}`, state: "done", ...more,
});
const card = (id: string, more: Partial<Approval> = {}): Approval => ({
  id, tool: "bash", summary: {}, status: "pending", ...more,
});
const none: OpenCards = { approvals: [], running: [], memories: [] };

describe("the held mark", () => {
  it("follows this tab's own turn, whose prompt is named twice", () => {
    let held = { lastId: 10, rows: 10 as number | null };
    held = advanceHeldMark(held, [11]);
    held = advanceHeldMark(held, [11, 12, 13]);
    held = advanceHeldMark(held, [11, 12, 13]); // a replay
    expect(held).toEqual({ lastId: 13, rows: 13 });
    expect(historyMoved(held, { lastId: 13, rows: 13 })).toBe(false);
  });

  it("gives away a turn missed before this tab's own", () => {
    // 11..14 ran elsewhere; this tab then ran 15..16.
    const held = advanceHeldMark({ lastId: 10, rows: 10 }, [15, 16]);
    expect(historyMoved(held, { lastId: 16, rows: 16 })).toBe(true);
  });

  it("sees a new turn, a removed tail and a turn removed before the newest", () => {
    const held = { lastId: 10, rows: 10 };
    expect(historyMoved(held, { lastId: 14, rows: 14 })).toBe(true);
    expect(historyMoved(held, { lastId: 8, rows: 8 })).toBe(true);
    expect(historyMoved(held, { lastId: 10, rows: 6 })).toBe(true);
    expect(historyMoved(undefined, { lastId: 10, rows: 10 })).toBe(true);
  });

  it("leaves the count open after this tab's own Edit or Retry", () => {
    const held = advanceHeldMark({ lastId: 0, rows: null }, [15, 16]);
    expect(historyMoved(held, { lastId: 16, rows: 7 })).toBe(false);
    expect(historyMoved(held, { lastId: 18, rows: 9 })).toBe(true);
  });
});

describe("cardsMoved", () => {
  it("sees a pending card settled or claimed elsewhere, and one it does not show", () => {
    const shown = [reply(1, 1, { approvals: [card("a")] })];
    expect(cardsMoved(shown, { ...none, approvals: ["a"] })).toBe(false);
    expect(cardsMoved(shown, none)).toBe(true);
    expect(cardsMoved(shown, { ...none, running: ["a"] })).toBe(true);
    expect(cardsMoved(shown, { ...none, approvals: ["a", "b"] })).toBe(true);
  });

  it("sees a running card finish, and lets this tab's click get to the server", () => {
    const shown = [reply(1, 1, { approvals: [card("a", { executing: true })] })];
    expect(cardsMoved(shown, { ...none, running: ["a"] })).toBe(false);
    expect(cardsMoved(shown, { ...none, approvals: ["a"] })).toBe(false);
    expect(cardsMoved(shown, none)).toBe(true);
  });

  it("does not take a decision made here for news", () => {
    const shown = [reply(1, 1, {
      approvals: [card("a", { status: "approved" })],
      memoryProposals: [{ id: "m", content: "x", status: "saved" }],
    })];
    expect(cardsMoved(shown, none)).toBe(false);
  });

  it("knows a card whose turn is not loaded yet", () => {
    const stored = { ...none, approvals: ["old"] };
    expect(cardsMoved([reply(1, 1)], stored)).toBe(true);
    expect(cardsMoved([reply(1, 1)], stored, [card("old")])).toBe(false);
    expect(cardsMoved([reply(1, 1)], none, [card("old")])).toBe(true);
  });

  it("sees a memory proposal answered elsewhere", () => {
    const shown = [reply(1, 1, { memoryProposals: [{ id: "m", content: "x", status: "pending" }] })];
    expect(cardsMoved(shown, { ...none, memories: ["m"] })).toBe(false);
    expect(cardsMoved(shown, none)).toBe(true);
  });
});

describe("parseStoredState", () => {
  it("is null for a server that does not say", () => {
    expect(parseStoredState({ inflight: false })).toBeNull();
    expect(parseStoredState({ history_mark: { last_id: 1, rows: 1 } })).toBeNull();
    expect(parseStoredState({ history_mark: { last_id: "1", rows: 1 }, open_cards: {} })).toBeNull();
    expect(parseStoredState(null)).toBeNull();
  });
});

describe("holdsUnsentMessage", () => {
  it("is a prompt the server never took, not one whose stored turn failed", () => {
    expect(holdsUnsentMessage([user(1, 1), reply(2, 2), user(3, undefined, { notSent: true }), reply(4)])).toBe(true);
    expect(holdsUnsentMessage([user(3), reply(4, undefined, { failed: true })])).toBe(true);
    expect(holdsUnsentMessage([user(3, 3), reply(4, undefined, { failed: true })])).toBe(false);
    expect(holdsUnsentMessage([user(3), reply(4, 4)])).toBe(false);
  });
});

describe("keepRowIds", () => {
  it("keeps the ids on screen and gives new messages unused ones", () => {
    const before = [user(1, 1), reply(2, 4), user(1700, 5), reply(1701, 8)];
    // A reload numbers from 1; the last reply's row moved when its card
    // settled, and a turn ran elsewhere.
    const loaded = [user(1, 1), reply(2, 4), user(3, 5), reply(4, 9), user(5, 10), reply(6, 12)];
    const out = keepRowIds(before, loaded, 5000);
    expect(out.map((m) => m.id)).toEqual([1, 2, 1700, 1701, 5000, 5001]);
    expect(out.map((m) => m.dbId)).toEqual([1, 4, 5, 9, 10, 12]);
  });

  it("does not hand a removed turn's ids to another turn", () => {
    const before = [user(1, 1), reply(2, 2), user(3, 3), reply(4, 4)];
    const out = keepRowIds(before, [user(1, 3), reply(2, 4)], 5000);
    expect(out.map((m) => m.id)).toEqual([3, 4]);
  });

  it("leaves a first load as it is", () => {
    const loaded = [user(1, 1), reply(2, 2)];
    expect(keepRowIds([], loaded, 5000)).toBe(loaded);
  });
});
