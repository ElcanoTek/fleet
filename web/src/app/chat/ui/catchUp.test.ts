import { describe, expect, it } from "vitest";
import {
  advanceHeldMark,
  cardsMoved,
  historyMoved,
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

const markOf = (...ids: number[]) => ({
  lastId: Math.max(0, ...ids),
  rows: ids.length,
  idSum: ids.reduce((a, b) => a + b, 0),
});

describe("the held mark", () => {
  it("follows this tab's own turn, whose prompt is named twice", () => {
    let held = markOf(1, 2);
    held = advanceHeldMark(held, [3]);
    held = advanceHeldMark(held, [3, 4, 5]);
    held = advanceHeldMark(held, [3, 4, 5]); // a replay
    expect(held).toEqual(markOf(1, 2, 3, 4, 5));
    expect(historyMoved(held, markOf(1, 2, 3, 4, 5))).toBe(false);
  });

  it("gives away what this tab missed before its own turn", () => {
    const held = advanceHeldMark(markOf(1, 2), [5, 6]);
    expect(historyMoved(held, markOf(1, 2, 3, 4, 5, 6))).toBe(true); // a turn added
    expect(historyMoved(held, markOf(5, 6))).toBe(true); // one deleted
    // One run again elsewhere: as many rows, and the same newest one.
    expect(historyMoved(held, markOf(3, 4, 5, 6))).toBe(true);
  });

  it("sees a new turn, a removed tail and a turn removed before the newest", () => {
    const held = markOf(1, 2, 3, 4);
    expect(historyMoved(held, markOf(1, 2, 3, 4, 5, 6))).toBe(true);
    expect(historyMoved(held, markOf(1, 2))).toBe(true);
    expect(historyMoved(held, markOf(3, 4))).toBe(true);
    expect(historyMoved(undefined, held)).toBe(true);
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
    expect(parseStoredState({ history_mark: { last_id: 1, rows: 1, id_sum: 1 } })).toBeNull();
    expect(parseStoredState({ history_mark: { last_id: "1", rows: 1, id_sum: 1 }, open_cards: {} })).toBeNull();
    expect(parseStoredState({ history_mark: { last_id: 1, rows: 1 }, open_cards: {} })).toBeNull();
    expect(parseStoredState(null)).toBeNull();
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
