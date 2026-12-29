import { describe, expect, it } from "vitest";
import type { Message } from "./history";
import {
  askingAfterSends,
  mergeReload,
  openTurnNotStored,
  parseSentInputs,
  splitUnsent,
  unsentEnd,
  unsentPrompts,
  type SentInput,
} from "./tabOnly";

const user = (id: number, content: string, more: Partial<Message> = {}): Message => ({
  id, role: "user", content, state: "done", ...more,
});
const reply = (id: number, content: string, more: Partial<Message> = {}): Message => ({
  id, role: "assistant", content, state: "done", ...more,
});
const turn = (row: number, text = `t${row}`): Message[] => [
  user(row, text, { dbId: row }),
  reply(row + 1, `a${row}`, { dbId: row + 1 }),
];
const unsent = (id: number, text: string): Message[] => [
  user(id, text, { sentAs: `in-${id}`, notSent: true }),
  reply(id + 1, `${text} failed`, { failed: true }),
];
const texts = (messages: readonly Message[]) => messages.map((m) => m.content);
const sentMap = (o: Record<string, SentInput> = {}) => new Map(Object.entries(o));

// The rule, over every combination: P is the turn under test (its stored row,
// when it has one, is 10), between a stored turn above it and what `position`
// puts below it.
const MODEL = { reason: "fatal" as const, failedModel: "m", statusCode: 400, message: "pick" };
const PROMPTS = ["stored", "never stored", "stored, row not known yet", "server did not say"] as const;
const REPLIES: Record<string, Partial<Message> | null> = {
  none: null,
  streaming: { state: "streaming" },
  done: {},
  failed: { failed: true },
  cancelled: { cancelled: true },
  "model required": { failed: true, modelRequired: MODEL },
};
const POSITIONS = ["last", "above a stored turn", "above another unsent message"] as const;
const SERVERS = ["the same", "a turn more above", "a turn more below", "the turn removed", "a copy of the text"] as const;

const cases = PROMPTS.flatMap((prompt) =>
  Object.keys(REPLIES).flatMap((state) =>
    POSITIONS.flatMap((position) =>
      SERVERS.flatMap((server) =>
        // Whether the server has a reply for P too: only when it has P.
        (prompt.startsWith("stored") && server !== "the turn removed" ? [false, true] : [false]).map((answered) => ({
          prompt, state, position, server, answered,
        })),
      ),
    ),
  ),
);

describe("mergeReload keeps what only this tab has, once and in place", () => {
  it.each(cases)("$prompt / $state / $position / $server / answered: $answered", (c) => {
    const isStored = c.prompt.startsWith("stored");
    const removed = c.server === "the turn removed";
    const more = REPLIES[c.state];
    const before = [
      ...turn(1),
      user(1000, "P", { sentAs: "in-P", ...(c.prompt === "stored" ? { dbId: 10 } : {}) }),
      ...(more ? [reply(1001, "reply of P", more)] : []),
      ...(c.position === "above a stored turn" ? turn(20) : []),
      ...(c.position === "above another unsent message" ? unsent(1010, "X") : []),
    ];
    const loaded = [
      ...(removed && !isStored ? [] : turn(1)),
      ...(c.server === "a turn more above" ? turn(5) : []),
      ...(isStored && !removed ? [user(10, "P", { dbId: 10 }), ...(c.answered ? [reply(11, "stored reply of P", { dbId: 11 })] : [])] : []),
      ...(c.position === "above a stored turn" ? turn(20) : []),
      ...(c.server === "a turn more below" ? turn(30) : []),
      ...(c.server === "a copy of the text" ? [user(40, "P", { dbId: 40 }), reply(41, "a40", { dbId: 41 })] : []),
    ].map((m, i) => ({ ...m, id: i + 1 }));
    const sent = c.prompt === "server did not say" ? undefined
      : sentMap(c.prompt === "stored, row not known yet" ? { "in-P": { state: "completed", messageId: removed ? 0 : 10 } } : {});

    const out = mergeReload(before, loaded, { sent, freshId: 5000 });
    const count = (text: string) => texts(out).filter((t) => t === text).length;
    const where = (m: Message) => out.findIndex((o) => (m.dbId === undefined ? o.content === m.content : o.dbId === m.dbId));

    // The server's messages: all of them, once, in its order.
    const streamsOn = c.state === "streaming" && !(isStored && (removed || c.answered));
    const settled = loaded.filter((m) => !(streamsOn && m.dbId === 10));
    expect(settled.map(where)).toEqual(settled.map(where).toSorted((a, b) => a - b));
    for (const m of loaded) expect(out.filter((o) => o.dbId === m.dbId)).toHaveLength(1);

    // P and its reply: here unless the server deleted the turn, and the reply
    // only until the server has one.
    const gone = isStored && removed;
    expect(count("P")).toBe((gone ? 0 : 1) + (c.server === "a copy of the text" ? 1 : 0));
    expect(count("reply of P")).toBe(more && !gone && !c.answered ? 1 : 0);
    if (count("reply of P") > 0) {
      const at = texts(out).indexOf("reply of P");
      expect(out[at - 1].content).toBe("P");
      expect(out[at]).toMatchObject({ id: 1001, ...more });
    }
    if (c.position === "above another unsent message") {
      expect([count("X"), count("X failed")]).toEqual([1, 1]);
      expect(where(before.at(-1)!)).toBe(where(before.at(-2)!) + 1);
    }

    // What was on screen and still is keeps its order, but for a reply still
    // streaming in, which is last.
    const p = (m: Message) => m.content === "P" || m.content === "reply of P";
    const outAt = (m: Message) => (p(m) && m.role === "user" ? out.findIndex((o) => o.id === 1000) : where(m));
    const order = before.filter((m) => !(streamsOn && p(m))).map(outAt).filter((at) => at >= 0);
    expect(order).toEqual(order.toSorted((a, b) => a - b));
    if (streamsOn) expect(texts(out.slice(-2))).toEqual(["P", "reply of P"]);

    // Rows are keyed by id, and the same answer again changes nothing.
    expect(new Set(out.map((m) => m.id)).size).toBe(out.length);
    expect(texts(mergeReload(out, loaded, { sent, freshId: 9000 }))).toEqual(texts(out));
  });
});

describe("mergeReload", () => {
  const failed = reply(1001, "no credit", { failed: true });

  it("leaves a prompt that is new here and unanswered last: its reply streams in under it", () => {
    const loaded = [...turn(1), user(3, "running", { dbId: 3 })];
    expect(texts(mergeReload([...turn(1), ...unsent(100, "x")], loaded, { sent: sentMap() })))
      .toEqual(["t1", "a1", "x", "x failed", "running"]);
    // One that was on screen, above the message, is not new.
    expect(texts(mergeReload([...loaded, ...unsent(100, "x")], loaded, { sent: sentMap() })))
      .toEqual(["t1", "a1", "running", "x", "x failed"]);
  });

  it("does not show a message the queue holds, or a steer took, a second time", () => {
    const before = [...turn(1), ...unsent(100, "x")];
    const states = ["queued", "injected", "completed", "running", "cancelled"];
    const has = (state: string) =>
      texts(mergeReload(before, turn(1), { sent: sentMap({ "in-100": { state, messageId: 0 } }) })).includes("x");
    // Running: accepted, its prompt not stored; it can still fail before that.
    expect(states.map(has)).toEqual([false, false, false, true, true]);
    // Stored after the history was read: the next look has it.
    expect(texts(mergeReload(before, turn(1), { sent: sentMap({ "in-100": { state: "running", messageId: 9 } }) }))).toContain("x");
  });

  it("keeps a message steered into the turn that failed, and drops an empty reply", () => {
    const before = [user(1000, "P", { dbId: 10 }), user(1002, "and this", { steered: true }), failed];
    expect(texts(mergeReload(before, [user(10, "P", { dbId: 10 })]))).toEqual(["P", "and this", "no credit"]);
    expect(texts(mergeReload([before[0], reply(1001, "")], [user(10, "P", { dbId: 10 })]))).toEqual(["P"]);
  });

  it("shows a card once, where the server's copy has it", () => {
    const card = (id: string) => ({ id, status: "pending" }) as NonNullable<Message["approvals"]>[number];
    const holder = reply(11, "", { cardHolder: true, approvals: [card("c1")] });
    const before = [user(1000, "P", { dbId: 10 }), { ...failed, approvals: [card("c1"), card("c2")] }];
    const out = mergeReload(before, [user(10, "P", { dbId: 10 }), holder]);
    expect(out.flatMap((m) => m.approvals ?? []).map((a) => a.id).toSorted()).toEqual(["c1", "c2"]);
    // The holder itself is the server's.
    expect(mergeReload([before[0], holder], [user(10, "P", { dbId: 10 })])).toHaveLength(1);
  });

  it("lets recovery replace the turn it waited on, but not lose a prompt the server lacks", () => {
    const before = [...unsent(90, "First"), user(100, "Second", { sentAs: "in-100" }), reply(101, "Sec", { state: "streaming" })];
    const loaded = turn(3, "Second");
    const landed = sentMap({ "in-100": { state: "completed", messageId: 3 } });
    expect(texts(mergeReload(before, loaded, { sent: landed, adopt: true }))).toEqual(["First", "First failed", "Second", "a3"]);
    expect(texts(mergeReload(before, loaded, { adopt: true }))).toEqual(["Second", "a3", "First", "First failed"]);
    expect(texts(mergeReload(before, turn(3, "other"), { sent: sentMap(), adopt: true })))
      .toEqual(["other", "a3", "First", "First failed", "Second"]);
  });

  it("keeps the ids of the rows on screen, a landed send's too, and takes unused ones for the rest", () => {
    const before = [...turn(1), user(1000, "P", { sentAs: "in-P" }), failed];
    const loaded = [...turn(1), ...turn(5), user(10, "P", { dbId: 10 }), reply(11, "answer", { dbId: 11 })].map((m, i) => ({ ...m, id: i + 1 }));
    const out = mergeReload(before, loaded, { sent: sentMap({ "in-P": { state: "completed", messageId: 10 } }), freshId: 5000 });
    expect(out.map((m) => [m.content, m.id])).toEqual([["t1", 1], ["a1", 2], ["t5", 5000], ["a5", 5001], ["P", 1000], ["answer", 1001]]);
  });

  it("matches rows by what they are, not where they stand", () => {
    const before = [user(1, "a", { dbId: 11 }), reply(2, "b", { dbId: 12 }), user(3, "c", { dbId: 13 }), reply(4, "d", { dbId: 14 })];
    // The first turn deleted elsewhere, and the second's reply ends at a later row.
    const loaded = [user(1, "c", { dbId: 13 }), reply(2, "d", { dbId: 20 })];
    expect(mergeReload(before, loaded, { freshId: 100 }).map((m) => m.id)).toEqual([3, 4]);
  });

  it("returns the loaded transcript itself when there is nothing to keep", () => {
    const loaded = turn(1);
    expect(mergeReload(turn(1), loaded)).toBe(loaded);
  });
});

describe("asking what became of a send", () => {
  it("names each send with no known row, the newest hundred at most", () => {
    const messages = [...turn(1), user(5, "s", { sentAs: "known", dbId: 5 }), ...unsent(100, "x"), user(200, "y", { sentAs: "a b" })];
    expect(askingAfterSends("/c", messages)).toBe("/c?sent=in-100&sent=a%20b");
    expect(askingAfterSends("/c?from=1", messages)).toBe("/c?from=1&sent=in-100&sent=a%20b");
    expect(askingAfterSends("/c", turn(1))).toBe("/c");
    const many = Array.from({ length: 150 }, (_, i) => user(i, "z", { sentAs: `k${i}` }));
    expect(askingAfterSends("/c", many).match(/sent=/g)).toHaveLength(100);
    expect(askingAfterSends("/c", many)).toMatch(/sent=k149$/);
  });

  it("reads the answer, and tells none given from none stored", () => {
    expect(parseSentInputs({ a: { state: "completed", message_id: 7 }, b: { state: "queued" } })).toEqual(
      sentMap({ a: { state: "completed", messageId: 7 }, b: { state: "queued", messageId: 0 } }),
    );
    expect(parseSentInputs({})).toEqual(new Map());
    expect(parseSentInputs(undefined)).toBeUndefined();
  });

  it("knows when the turn being waited on has no stored prompt", () => {
    const open = [...turn(1), user(100, "x", { sentAs: "in-100" }), reply(101, "", { state: "streaming" })];
    expect(openTurnNotStored(open, sentMap())).toBe(true);
    expect(openTurnNotStored(open, sentMap({ "in-100": { state: "running", messageId: 3 } }))).toBe(false);
    expect(openTurnNotStored(open, undefined)).toBe(false);
    expect(openTurnNotStored([...turn(1), ...unsent(100, "x")], sentMap())).toBe(false);
    expect(openTurnNotStored(turn(1), sentMap())).toBe(false);
  });
});

describe("an unsent message", () => {
  it("is a prompt this tab sent, with no stored row, whose reply gave up", () => {
    const at = (messages: Message[]) => unsentEnd(messages, 0);
    expect(at(unsent(100, "x"))).toBe(2);
    expect(at([user(1, "x", { sentAs: "a" }), reply(2, "", { cancelled: true })])).toBe(2);
    expect(at(turn(1))).toBe(-1);
    expect(at([user(1, "x", { sentAs: "a", dbId: 9 }), reply(2, "e", { failed: true })])).toBe(-1);
    expect(at([user(1, "from a teammate"), reply(2, "e", { failed: true })])).toBe(-1);
    expect(at([user(1, "x", { sentAs: "a" })])).toBe(-1);
    // Being sent, or its outcome still being recovered.
    expect(at([user(1, "x", { sentAs: "a", notSent: true }), reply(2, "", { state: "streaming" })])).toBe(-1);
  });

  it("is told apart from the turns around it", () => {
    const messages = [...turn(1), ...unsent(100, "x"), ...turn(3), ...unsent(200, "y")];
    expect(unsentPrompts(messages)).toEqual(new Map([[101, 100], [201, 200]]));
    expect(texts(splitUnsent(messages).unsent)).toEqual(["x", "x failed", "y", "y failed"]);
    expect(texts(splitUnsent(messages).rest)).toEqual(["t1", "a1", "t3", "a3"]);
  });
});
