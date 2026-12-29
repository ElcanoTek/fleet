import { describe, expect, it } from "vitest";
import type { Message } from "./history";
import { carryUnsent, unsentEnd, unsentInputIds, unsentPrompts, type SendOutcome } from "./unsent";

const ME = "me@example.com";
const user = (id: number, content: string, more: Partial<Message> = {}): Message => ({
  id, role: "user", content, state: "done", ...more,
});
const reply = (id: number, more: Partial<Message> = {}): Message => ({
  id, role: "assistant", content: `a${id}`, state: "done", ...more,
});
// A stored turn: its prompt's row is `row`, its reply's the next.
const turn = (row: number, text = `t${row}`): Message[] => [
  user(row, text, { dbId: row }),
  reply(row + 1, { dbId: row + 1 }),
];
const unsent = (id: number, text: string, more: Partial<Message> = {}): Message[] => [
  user(id, text, { sentAs: `in-${id}`, notSent: true, ...more }),
  reply(id + 1, { content: "Failed to fetch", failed: true }),
];
const carry = (before: Message[], loaded: Message[], outcomes: Record<string, SendOutcome> = {}) =>
  carryUnsent(before, loaded, new Map(Object.entries(outcomes)), ME).map((m) => m.content);
const texts = (messages: Message[]) => messages.map((m) => m.content);

describe("unsentEnd", () => {
  it("is a prompt this tab sent, with no stored row, whose reply gave up", () => {
    const at = (messages: Message[]) => unsentEnd(messages, 0);
    expect(at(unsent(100, "x"))).toBe(2);
    expect(at([user(1, "x", { sentAs: "" }), reply(2, { cancelled: true })])).toBe(2);
    expect(at(turn(1))).toBe(-1);
    expect(at([user(1, "x", { sentAs: "a", dbId: 9 }), reply(2, { failed: true })])).toBe(-1);
    expect(at([user(1, "from a teammate"), reply(2, { failed: true })])).toBe(-1);
    expect(at([user(1, "x", { sentAs: "a" })])).toBe(-1);
    // Being sent, or its outcome still being recovered.
    expect(at([user(1, "x", { sentAs: "a", notSent: true }), reply(2, { state: "streaming" })])).toBe(-1);
  });

  it("names the input ids to ask about, and each failed reply's prompt", () => {
    const messages = [...turn(1), ...unsent(100, "x"), user(200, "y", { sentAs: "" }), reply(201, { failed: true })];
    expect(unsentInputIds(messages)).toEqual(["in-100"]);
    expect(unsentPrompts(messages)).toEqual(new Map([[101, 100], [201, 200]]));
  });
});

describe("carryUnsent", () => {
  it("keeps an unsent message at the end, with the turns that ran elsewhere above it", () => {
    const loaded = [...turn(1), ...turn(3)];
    expect(carry([...turn(1), ...unsent(100, "x")], loaded, { "in-100": "no" }))
      .toEqual([...texts(loaded), "x", "Failed to fetch"]);
  });

  it("keeps one that later turns followed where it was", () => {
    const before = [...turn(1), ...unsent(100, "x"), ...turn(3)];
    expect(carry(before, [...turn(1), ...turn(3), ...turn(5)], { "in-100": "no" }))
      .toEqual(["t1", "a2", "x", "Failed to fetch", "t3", "a4", "t5", "a6"]);
    // Its neighbour deleted elsewhere: before the next one that is left.
    expect(carry([...before, ...turn(5)], [...turn(1), ...turn(5)], { "in-100": "no" }))
      .toEqual(["t1", "a2", "x", "Failed to fetch", "t5", "a6"]);
  });

  it("keeps several, in order", () => {
    const before = [...unsent(90, "w"), ...turn(1), ...unsent(100, "x"), ...unsent(110, "y")];
    expect(carry(before, [...turn(1), ...turn(3)], { "in-90": "no", "in-100": "no", "in-110": "no" }))
      .toEqual(["w", "Failed to fetch", "t1", "a2", "t3", "a4", "x", "Failed to fetch", "y", "Failed to fetch"]);
  });

  it("leaves a prompt still waiting for its reply last", () => {
    const loaded = [...turn(1), user(3, "running", { dbId: 3 })];
    expect(carry([...turn(1), ...unsent(100, "x")], loaded, { "in-100": "no" }))
      .toEqual(["t1", "a2", "x", "Failed to fetch", "running"]);
  });

  it("does not repeat one the server took after all", () => {
    const before = [...turn(1), ...unsent(100, "x")];
    const loaded = [...turn(1), ...turn(3, "x")];
    expect(carry(before, loaded, { "in-100": "yes" })).toEqual(texts(loaded));
    expect(carry(before, turn(1), { "in-100": "queued" })).toEqual(texts(turn(1)));
    // The server could not be asked: its text, new on screen, is taken for it.
    expect(carry(before, loaded)).toEqual(texts(loaded));
  });

  it("does not take another message with the same text for it", () => {
    const x = ["x", "Failed to fetch"];
    // On screen already; a teammate's; and the server says it is not this one.
    expect(carry([...turn(1, "x"), ...unsent(100, "x")], turn(1, "x"))).toEqual(["x", "a2", ...x]);
    const mates = [user(3, "x", { dbId: 3, senderEmail: "bob@example.com" }), reply(4, { dbId: 4 })];
    expect(carry([...turn(1), ...unsent(100, "x")], [...turn(1), ...mates])).toEqual(["t1", "a2", "x", "a4", ...x]);
    expect(carry([...turn(1), ...unsent(100, "x")], [...turn(1), ...turn(3, "x")], { "in-100": "no" }))
      .toEqual(["t1", "a2", "x", "a4", ...x]);
    // Two sends of one text, one of which arrived.
    expect(carry([...unsent(100, "x"), ...unsent(110, "x")], turn(1, "x"))).toEqual(["x", "a2", ...x]);
  });

  it("returns the loaded transcript itself when nothing is unsent", () => {
    const loaded = turn(1);
    expect(carryUnsent([...turn(1)], loaded, new Map(), ME)).toBe(loaded);
  });
});
