import { describe, expect, it } from "vitest";
import { historyToMessages, type HistoryEntry, type Message } from "./history";
import {
  answersPrompt,
  askingAfterSends,
  awaitedPrompt,
  beforeReplay,
  mergeReload,
  laterPromptShown,
  openPromptRow,
  parseSentInputs,
  promptAbove,
  replySlot,
  splitUnsent,
  storedTurnShown,
  unsentEnd,
  unsentPrompts,
  withSentRows,
  withTurnLast,
  withUnsentSend,
  type RunningTurn,
  type SentInput,
} from "./tabOnly";
import { persistedAnswersLocalTurn } from "./useTurnStream";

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
  reply(id + 1, `${text} failed`, { failed: true, madeHere: true }),
];
const texts = (messages: readonly Message[]) => messages.map((m) => m.content);
const sentMap = (o: Record<string, SentInput> = {}) => new Map(Object.entries(o));

// The rule, over every combination. P is the turn under test (row 10 when it
// is stored), between a stored turn and what `position` puts below it. What the
// server answers is made of rows by the loader itself, so that anything the
// loader can produce is taken for what it is: the server's.
const MODEL = { reason: "fatal" as const, failedModel: "m", statusCode: 400, message: "pick" };
const card = (id: string) => ({ id, status: "pending" }) as NonNullable<Message["approvals"]>[number];
const text = (id: number, role: "user" | "assistant", content: string): HistoryEntry =>
  ({ id, type: "text", role, content: { text: content } });
const rows = (row: number): HistoryEntry[] => [text(row, "user", `t${row}`), text(row + 1, "assistant", `a${row}`)];
const PROMPTS = {
  stored: { dbId: 10, sentAs: "in-P" },
  "another person's": { dbId: 10 },
  "never stored": { sentAs: "in-P" },
  "stored, row not known yet": { sentAs: "in-P" },
  "server did not say": { sentAs: "in-P" },
};
const REPLIES: Record<string, Partial<Message> | null> = {
  none: null,
  streaming: { state: "streaming" },
  done: {},
  failed: { failed: true },
  cancelled: { cancelled: true },
  "model required": { failed: true, modelRequired: MODEL },
  "failed, holding a card": { failed: true, approvals: [card("c1"), card("c2")] },
};
const POSITIONS = ["last", "above a stored turn", "above another unsent message"] as const;
// What the server has besides. The last five are rows right under P.
const SERVERS: Record<string, HistoryEntry[]> = {
  "the same": [],
  "a turn more above": rows(5),
  "a turn more below": rows(30),
  "a copy of the text": [text(40, "user", "P"), text(41, "assistant", "a40")],
  "the turn removed": [],
  "its answer": [text(11, "assistant", "stored reply of P")],
  "a notice under it": [{ id: 12, type: "notice", role: "system", content: { text: "note", kind: "x" } } as unknown as HistoryEntry],
  "a summary under it": [{ id: 13, type: "summary", role: "assistant", content: { text: "sum" } } as unknown as HistoryEntry],
  "a card under it": [],
  "a card's outcome under it": [{ id: 14, type: "tool_result", role: "tool", content: { id: "call-0", name: "bash", text: "ok", is_err: false } }],
};
const UNDER = ["its answer", "a notice under it", "a summary under it", "a card under it", "a card's outcome under it"];

const cases = Object.keys(PROMPTS).flatMap((prompt) =>
  Object.keys(REPLIES).flatMap((state) =>
    [false, true].flatMap((steered) =>
      POSITIONS.flatMap((position) =>
        Object.keys(SERVERS)
          .filter((server) => !UNDER.includes(server) || !["never stored", "server did not say"].includes(prompt))
          .flatMap((server) => [false, true].map((adopt) => ({ prompt, state, steered, position, server, adopt }))),
      ),
    ),
  ),
).filter((c) => !c.steered || REPLIES[c.state]);
type Case = (typeof cases)[number];

function setUp(c: Case) {
  const stored = !["never stored", "server did not say"].includes(c.prompt);
  const removed = c.server === "the turn removed";
  const more = REPLIES[c.state];
  const before: Message[] = [
    ...historyToMessages(rows(1)),
    user(1000, "P", PROMPTS[c.prompt as keyof typeof PROMPTS]),
    ...(c.steered ? [user(1002, "steer", { steered: true, madeHere: true })] : []),
    ...(more ? [reply(1001, "reply of P", { madeHere: true, ...more })] : []),
    ...(c.position === "above a stored turn" ? historyToMessages(rows(20)).map((m) => ({ ...m, id: m.id + 100 })) : []),
    ...(c.position === "above another unsent message" ? unsent(1010, "X") : []),
  ];
  const extra = SERVERS[c.server];
  const load = (later: HistoryEntry[] = []): Message[] => {
    const loaded = historyToMessages([
      ...(removed && !stored ? [] : rows(1)),
      ...(c.server === "a turn more above" ? extra : []),
      ...(stored && !removed ? [text(10, "user", "P")] : []),
      ...(UNDER.includes(c.server) ? extra : []),
      ...(c.position === "above a stored turn" ? rows(20) : []),
      ...(["a turn more below", "a copy of the text"].includes(c.server) ? extra : []),
      ...later,
    ]);
    if (c.server === "a card's outcome under it") return loaded.map((m) => (m.dbId === 14 ? { ...m, approvals: [card("c1")] } : m));
    if (c.server !== "a card under it") return loaded;
    const at = loaded.findIndex((m) => m.dbId === 10) + 1;
    return [...loaded.slice(0, at), reply(900, "", { cardHolder: true, approvals: [card("c1")] }), ...loaded.slice(at)];
  };
  const sent = c.prompt === "server did not say" ? undefined
    : sentMap(c.prompt === "stored, row not known yet" ? { "in-P": { state: "completed", messageId: removed ? 0 : 10 } } : {});
  return { before, load, sent, stored, removed, more };
}
const cards = (messages: Message[]) => messages.flatMap((m) => m.approvals ?? []).map((a) => a.id);

describe("mergeReload keeps what only this tab has, once and in place", () => {
  it.each(cases)("$prompt / $state / steered: $steered / $position / $server / adopt: $adopt", (c) => {
    const { before, load, sent, stored, removed, more } = setUp(c);
    const everything = load();
    const out = mergeReload(before, everything, { sent, freshId: 5000, adopt: c.adopt });
    const count = (t: string) => texts(out).filter((x) => x === t).length;
    const open = c.state === "streaming";

    // P is gone only with the server's copy of it, or when recovery, told
    // nothing about it, puts the server's transcript in the place of its turn.
    const gone = (stored && removed) || (c.prompt === "server did not say" && open && c.adopt);
    // Its reply also when the server has one, or when recovery replaces it.
    const kept = Boolean(more) && !gone && c.server !== "its answer" && !(open && c.adopt && stored);
    // The server went on to a later prompt: P's turn is over.
    const over = stored && (c.position === "above a stored turn" || ["a turn more below", "a copy of the text"].includes(c.server));
    const streams = kept && open && !over;

    // The message made of a card's outcome says nothing: P's own reply, when it
    // stays, has the card.
    const folded = kept && c.server === "a card's outcome under it";
    const loaded = everything.filter((m) => !folded || m.dbId !== 14);
    if (UNDER.slice(3).includes(c.server)) expect(cards(out)).toContain("c1");

    // Everything the server has: once, in its order.
    const serverAt = loaded.map((m) =>
      out.findIndex((o) => (m.dbId !== undefined ? o.dbId === m.dbId : o.content === m.content && o.notices?.length === m.notices?.length && !o.madeHere)));
    expect(serverAt).not.toContain(-1);
    expect(new Set(serverAt).size).toBe(loaded.length);
    // But for P itself, and what the server has under it, while it is lifted
    // to the end with a reply still streaming in.
    const below = (at: number) => texts(out).indexOf("P") <= at;
    const inPlace = serverAt.filter((at) => !(streams && below(at)));
    expect(inPlace).toEqual(inPlace.toSorted((a, b) => a - b));
    expect(out).toHaveLength(
      loaded.length + (gone || stored ? 0 : 1) + (kept ? 1 : 0) + (kept && c.steered ? 1 : 0) + (!gone && !stored && !kept && c.steered ? 1 : 0) +
        (c.position === "above another unsent message" ? 2 : 0),
    );

    // P, its reply and what was steered into it.
    expect(count("P")).toBe((gone ? 0 : 1) + (c.server === "a copy of the text" ? 1 : 0));
    expect(count("reply of P")).toBe(kept ? 1 : 0);
    if (kept) {
      const at = texts(out).indexOf("reply of P");
      const underP = out.slice(texts(out).lastIndexOf("P", at) + 1, at);
      expect(texts(underP.filter((m) => m.madeHere))).toEqual(c.steered ? ["steer"] : []);
      // Only a reply still streaming in has the server's rows above it, and any
      // reply a card that waits: Retry is offered on the last message.
      const above = (streams && UNDER.includes(c.server) && !folded) || c.server === "a card under it";
      expect(underP.filter((m) => !m.madeHere)).toHaveLength(above ? 1 : 0);
      expect(out[at]).toMatchObject(open && over ? { state: "done", failed: true } : { state: open ? "streaming" : "done", id: 1001 });
      if (streams) expect(at).toBe(out.length - 1);
    }
    // Nothing is left in progress that is not last: only there does recovery
    // or a stream find it.
    expect(out.slice(0, -1).filter((m) => m.state !== "done")).toEqual([]);
    if (c.position === "above another unsent message") {
      expect([count("X"), count("X failed")]).toEqual([1, 1]);
      expect(texts(out).indexOf("X failed")).toBe(texts(out).indexOf("X") + 1);
    }
    expect(cards(out).length).toBe(new Set(cards(out)).size);
    expect(cards(out).includes("c2")).toBe(kept && c.state.includes("card"));

    // What was on screen and still is keeps its order, but for a turn still
    // being answered, which is last.
    const key = (m: Message) => (m.dbId === 10 || m.content === "P" && m.dbId !== 40 ? "P" : m.dbId ? `row ${m.dbId}` : m.content);
    const seen = before.map(key);
    const now = out.map(key).filter((k) => seen.includes(k));
    const mine = ["P", "steer", "reply of P"];
    const was = seen.filter((k) => now.includes(k));
    expect(now).toEqual(streams ? [...was.filter((k) => !mine.includes(k)), ...was.filter((k) => mine.includes(k))] : was);
    expect(new Set(out.map((m) => m.id)).size).toBe(out.length);

    // Again, with nothing new on the server: nothing changes. Then with a turn
    // more each time: that turn is added, and nothing else changes.
    let shown = out;
    for (let n = 2; n <= 3; n++) {
      shown = mergeReload(shown, load(), { sent, freshId: 5000 + 100 * n });
      expect(shown.map((m) => [m.content, m.notices?.length, m.state, m.failed])).toEqual(out.map((m) => [m.content, m.notices?.length, m.state, m.failed]));
    }
    for (let n = 1; n <= 2; n++) {
      const later = [...rows(60), ...rows(70)].slice(0, 2 * n);
      shown = mergeReload(shown, load(later), { sent, freshId: 6000 + 100 * n });
      const added = shown.filter((m) => (m.dbId ?? 0) >= 60);
      expect(added).toHaveLength(2 * n);
      expect(texts(shown.filter((m) => !added.includes(m))).toSorted()).toEqual(texts(out).toSorted());
      expect(shown.slice(0, -1).filter((m) => m.state !== "done")).toEqual([]);
    }
  });
});

describe("mergeReload", () => {
  const failed = reply(1001, "no credit", { failed: true, madeHere: true });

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
    const before = [user(1000, "P", { dbId: 10 }), user(1002, "and this", { steered: true, madeHere: true }), failed];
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
    const before = [...unsent(90, "First"), user(100, "Second", { sentAs: "in-100" }), reply(101, "Sec", { state: "streaming", madeHere: true })];
    const loaded = turn(3, "Second");
    const landed = sentMap({ "in-100": { state: "completed", messageId: 3 } });
    expect(texts(mergeReload(before, loaded, { sent: landed, adopt: true }))).toEqual(["First", "First failed", "Second", "a3"]);
    expect(texts(mergeReload(before, loaded, { adopt: true }))).toEqual(["Second", "a3", "First", "First failed"]);
    expect(texts(mergeReload(before, turn(3, "other"), { sent: sentMap(), adopt: true })))
      .toEqual(["other", "a3", "First", "First failed", "Second", "Sec"]);
  });

  it("keeps two unsent messages apart when the turn between them is deleted elsewhere", () => {
    const before = [...turn(1), ...unsent(100, "x"), ...turn(3), ...unsent(200, "y"), ...turn(5)];
    expect(texts(mergeReload(before, [...turn(1), ...turn(5), ...turn(7)], { sent: sentMap() })))
      .toEqual(["t1", "a1", "x", "x failed", "y", "y failed", "t5", "a5", "t7", "a7"]);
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
    expect(parseSentInputs({ a: { state: "completed", message_id: 7, turn_id: "t" }, b: { state: "queued" } })).toEqual(
      sentMap({ a: { state: "completed", messageId: 7, turnId: "t" }, b: { state: "queued", messageId: 0 } }),
    );
    expect(parseSentInputs({})).toEqual(new Map());
    expect(parseSentInputs(undefined)).toBeUndefined();
  });

  it("knows the stored prompt a reply is awaited for", () => {
    const open = [...turn(1), user(100, "x", { sentAs: "in-100" }), reply(101, "", { state: "streaming" })];
    expect(openPromptRow(open, sentMap())).toBe(0);
    expect(openPromptRow(open, sentMap({ "in-100": { state: "running", messageId: 3 } }))).toBe(3);
    expect(openPromptRow(open, undefined)).toBeUndefined();
    expect(openPromptRow([user(100, "x", { dbId: 7 }), open[3]], undefined)).toBe(7);
    // Nothing is awaited.
    expect(openPromptRow([...turn(1), ...unsent(100, "x")], sentMap())).toBeUndefined();
    expect(openPromptRow(turn(1), sentMap())).toBeUndefined();
  });

  it("takes only a finished reply in that prompt's own turn for its answer", () => {
    const loaded = historyToMessages([...rows(1), text(3, "user", "A"), text(4, "assistant", "for A"), text(5, "user", "B")]);
    expect([1, 3, 5, 0, 99].map((row) => answersPrompt(loaded, row))).toEqual([true, true, false, false, false]);
    // The one above has the same: as many prompts as here, and an answer. The
    // lost send A is not counted here, and is stored after all.
    const local = [...turn(1), ...unsent(100, "A"), user(102, "B", { sentAs: "b", dbId: 5 }), reply(103, "half", { state: "streaming" })];
    const history = [...rows(1), text(3, "user", "A"), text(4, "assistant", "for A"), text(5, "user", "B")];
    expect(persistedAnswersLocalTurn(history, local)).toBe(false);
    expect(persistedAnswersLocalTurn([...history, text(6, "assistant", "for B")], local)).toBe(true);
    expect(answersPrompt(historyToMessages([text(5, "user", "B"), ...SERVERS["a notice under it"], ...rows(20)]), 5)).toBe(false);
  });

});

describe("a turn told again by its stream", () => {
  const own = user(3, "ask", { sentAs: "in-3" });
  const thinking = (id: number, more: Partial<Message> = {}) => reply(id, "", { state: "thinking", madeHere: true, ...more });
  const failed = reply(4, "", { failed: true, madeHere: true });

  it("is on screen once its stored reply is, not when only its reason is", () => {
    expect(storedTurnShown([...turn(1), ...turn(10)], 10)).toBe(true);
    expect(storedTurnShown([...turn(1), user(10, "t10", { dbId: 10 }), failed], 10)).toBe(false);
    expect(storedTurnShown([...turn(1)], 10)).toBe(false);
    // Nor when only a card's outcome, or a notice, is under its prompt: those
    // are stored while it runs.
    for (const beside of ["a card's outcome under it", "a notice under it"]) {
      const loaded = historyToMessages([...rows(1), text(10, "user", "P"), ...SERVERS[beside]]);
      expect(loaded.at(-1)?.role).toBe("assistant");
      expect([storedTurnShown(loaded, 10), answersPrompt(loaded, 10)]).toEqual([false, false]);
    }
    // A turn that ended with no written reply is over all the same.
    const summary: HistoryEntry = { id: 11, type: "turn_summary", role: "assistant", content: { cost_usd: 0 } };
    expect(storedTurnShown(historyToMessages([text(10, "user", "P"), summary]), 10)).toBe(true);
  });

  it("is waited for until its reply is over", () => {
    expect(awaitedPrompt([...turn(1), own, thinking(4)])).toBe(own);
    expect(awaitedPrompt([...turn(1), own, failed])).toBeUndefined();
    expect(awaitedPrompt([...turn(1), own, failed, thinking(5)])).toBeUndefined();
  });

  it("goes below the unsent messages, wherever it was", () => {
    const [prompt, answer] = turn(10);
    expect(texts(withTurnLast([...turn(1), prompt, answer, ...unsent(30, "offline")], { row: 10 }))).toEqual([
      "t1", "a1", "offline", "offline failed", "t10", "a10",
    ]);
    expect(texts(withTurnLast([own, failed, ...unsent(30, "offline")], { sentAs: "in-3" }))).toEqual([
      "offline", "offline failed", "ask", "",
    ]);
    const same = [...turn(1), own];
    expect(withTurnLast(same, { sentAs: "in-3" })).toBe(same);
    expect(withTurnLast(same, { row: 99 })).toBe(same);
    // It names nothing: no turn is moved.
    expect(withTurnLast(same, {})).toBe(same);
  });

  it("is told where what was stored beside it stands", () => {
    const beside = [...SERVERS["a card's outcome under it"], ...SERVERS["a notice under it"]];
    const loaded = historyToMessages([...rows(1), text(10, "user", "P"), ...beside]);
    const [slot] = withTurnLast(loaded, { row: 10 }).slice(-1);
    expect(slot).toMatchObject({ state: "thinking", madeHere: true, notices: ["note"] });
    expect(slot.dbId).toBeUndefined();
    expect(replySlot(withTurnLast(loaded, { row: 10 }), { row: 10 })).toBe(slot.id);
    // Another turn's stays as it is.
    expect(withTurnLast(loaded, { row: 99 })).toBe(loaded);
    // A reply this tab already has is the turn's, below them.
    const reply: Message = { id: 7, role: "assistant", content: "half", state: "done", madeHere: true };
    const [prompt, holder] = loaded.slice(-2);
    const last = withTurnLast([prompt, reply, holder], { row: 10 });
    expect(last).toEqual([prompt, holder, reply]);
    expect(replySlot(last, { row: 10 })).toBe(7);
    // Its prompt is found above them, and no other message is taken for it.
    expect(promptAbove(last, 7)).toBe(0);
    expect(promptAbove([...turn(1), holder, reply], 7)).toBe(-1);
  });

  it("is not taken for the prompt above it that another turn failed on", () => {
    const failedAsk = user(10, "failed ask", { dbId: 10 });
    const at = (prompt: Message, running?: RunningTurn) => promptAbove([...turn(1), prompt, thinking(50)], 50, running);
    // Its own, by row or by send.
    expect([at(failedAsk, { row: 10 }), at(own, { row: 0, sentAs: "in-3" }), at(own, { row: 10, sentAs: "in-3" })]).toEqual([2, 2, 2]);
    // Another turn's: by the row, and by the send while nothing is stored yet.
    expect([at(failedAsk, { row: 12 }), at(failedAsk, { row: 0, sentAs: "in-3" }), at(own, { row: 0, sentAs: "in-4" })]).toEqual([-1, -1, -1]);
    // Its stream stands there before the row has a name, and an older server
    // names neither: then the message above is the turn's.
    expect([at(user(3, "ask"), { row: 0, sentAs: "in-3" }), at(failedAsk), at(failedAsk, { sentAs: "in-3" })]).toEqual([2, 2, 2]);
    // What is steered into a turn is part of it.
    expect(at(user(11, "also", { dbId: 11, steered: true }), { row: 10 })).toBe(2);
    expect([laterPromptShown([...turn(1), failedAsk, ...turn(12)], 10), laterPromptShown([...turn(1), failedAsk], 10)]).toEqual([true, false]);
  });

  it("is told in the reply it has here, and in no other's", () => {
    expect(replySlot([own, thinking(4)], {})).toBe(4);
    expect(replySlot([own, failed], { sentAs: "in-3" })).toBe(4);
    expect(replySlot([own, failed], { sentAs: "in-other" })).toBeUndefined();
    expect(replySlot(turn(10), { row: 10 })).toBeUndefined();
    expect(replySlot([own], { sentAs: "in-3" })).toBeUndefined();
  });

  it("starts from an empty reply, and tells what was steered into it again", () => {
    const steered = user(5, "also", { steered: true, madeHere: true });
    const half = reply(6, "half", { state: "streaming", madeHere: true, toolCalls: [{ id: "c", name: "bash", input: "{}", state: "done" }] });
    const before = [...turn(1), own, steered, half];
    expect(beforeReplay(before, 6)).toEqual([...turn(1), own, { id: 6, role: "assistant", content: "", state: "streaming", madeHere: true }]);
    // What the person did with its cards stays too: no replay tells that.
    const held = {
      approvals: [{ ...card("c1"), status: "approved" as const }],
      memoryProposals: [{ id: "m1", content: "tea", status: "saved" }] as unknown as Message["memoryProposals"],
      autoSavedMemories: [{ id: "m2", content: "milk", undone: true }] as unknown as Message["autoSavedMemories"],
      connectorReauths: [{ id: "r1", dismissed: true }] as unknown as Message["connectorReauths"],
      notices: ["note"],
      noticeItems: [{ text: "note" }],
    };
    expect(beforeReplay([own, { ...half, ...held }], 6)[1]).toEqual({ id: 6, role: "assistant", content: "", state: "streaming", madeHere: true, ...held });
    // A stored steer stays, and a failed reply is in progress again.
    const stored = { ...steered, dbId: 7 };
    expect(beforeReplay([own, stored, failed], 4)).toEqual([own, stored, { id: 4, role: "assistant", content: "", state: "thinking", madeHere: true }]);
    expect(beforeReplay(before, 99)).toBe(before);
  });
});

describe("a send the server names a row for", () => {
  it("is a stored message from then on", () => {
    const messages = unsent(30, "lost");
    const [prompt, answer] = withSentRows(messages, sentMap({ "in-30": { state: "completed", messageId: 9 } }));
    expect(prompt).toMatchObject({ dbId: 9, notSent: false });
    expect(unsentEnd([prompt, answer], 0)).toBe(-1);
    expect(withSentRows(messages, sentMap({ "in-30": { state: "cancelled", messageId: 0 } }))).toBe(messages);
    expect(withSentRows(messages, undefined)).toBe(messages);
  });

});

describe("a reply in progress under a reply that is over", () => {
  it("is not kept: nothing will finish it", () => {
    const before = [...unsent(30, "offline"), reply(40, "", { state: "thinking", madeHere: true })];
    expect(texts(mergeReload(before, turn(1), { sent: sentMap() }))).toEqual(["t1", "a1", "offline", "offline failed"]);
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

  it("goes above the later send, known by its input or its row and never by its text", () => {
    const [prompt, failed] = unsent(100, "x");
    const place = (messages: Message[], later: Parameters<typeof withUnsentSend>[3]) =>
      texts(withUnsentSend(messages, prompt, failed, later));
    const X = ["x", "x failed"];
    const chat = [...turn(1, "go on"), ...turn(3), ...turn(5, "go on")];
    const go = { id: "in-200", row: 5 };
    expect(place(chat, [go])).toEqual(["go on", "a1", "t3", "a3", ...X, "go on", "a5"]);
    expect(place([...turn(1, "go on"), ...unsent(200, "go on")], [go])).toEqual(["go on", "a1", ...X, "go on", "go on failed"]);
    // Not stored, and not on screen.
    expect(place(chat, [{ id: "in-200", row: 0 }])).toEqual([...texts(chat), ...X]);
    expect(place([...turn(1), user(7, "go on"), reply(8, "", { state: "streaming" })], [])).toEqual(["t1", "a1", ...X, "go on", ""]);
    // Once.
    expect(place([...turn(1), prompt, failed], [])).toEqual(["t1", "a1", ...X]);
  });
});
