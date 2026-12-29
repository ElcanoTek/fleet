import { describe, expect, it } from "vitest";
import { persistedAnswersLocalTurn } from "./useTurnStream";
import type { HistoryEntry, Message } from "./history";

// Walk-away-and-come-back recovery.
//
// A phone that locks mid-turn severs the SSE socket while the server keeps
// generating. The turn finishes and lands in Postgres; the browser never
// hears about it. Every finalizer in the turn loop used to settle that
// orphaned slot by stamping `state: "done"` in place, which renders as "The
// assistant finished without a written reply." — a claim the DB flatly
// contradicts, and one the user could only clear by refreshing.
//
// persistedAnswersLocalTurn is the predicate that replaces the guess: does
// the canonical transcript already answer the turn we are holding open, i.e.
// would refreshing right now show the reply? Its second condition (user-turn
// coverage) is what keeps recovery from adopting a STALE transcript whose
// last assistant reply belongs to the PREVIOUS turn.

const user = (text: string): HistoryEntry => ({
  role: "user",
  type: "text",
  content: { text },
});
const assistant = (text: string): HistoryEntry => ({
  role: "assistant",
  type: "text",
  content: { text },
});
const toolCall = (id: string, name: string): HistoryEntry => ({
  role: "assistant",
  type: "tool_call",
  content: { id, name, input: "{}" },
});
// A UI-only note fleet writes into the chat at any time: an administrator's
// notice, a model switch, a skipped approval resume.
const notice = (text: string): HistoryEntry => ({
  role: "system",
  type: "notice",
  content: { text },
});
// The compaction marker a Summarize writes.
const compaction = (text: string): HistoryEntry => ({
  role: "assistant",
  type: "summary",
  content: { text },
});
// The row every finished turn closes with.
const turnSummary = (): HistoryEntry => ({
  role: "assistant",
  type: "turn_summary",
  content: { cost_usd: 0.01, model: "test/model" },
});

// The in-memory transcript as the client holds it while a turn streams: the
// user's prompt plus an assistant slot that never received its answer.
const localMidTurn = (prompts: string[]): Message[] => [
  ...prompts.flatMap((p, i): Message[] => [
    { id: i * 2 + 1, role: "user", content: p, state: "done" },
    { id: i * 2 + 2, role: "assistant", content: "", state: "done" },
  ]).slice(0, prompts.length * 2 - 1),
  { id: 999, role: "assistant", content: "", state: "streaming" },
];

describe("persistedAnswersLocalTurn", () => {
  it("adopts the persisted reply when the DB answered the turn we lost", () => {
    const history = [user("run the long job"), assistant("all done, here are the results")];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["run the long job"]))).toBe(true);
  });

  it("counts a tool-only assistant turn as answered", () => {
    const history = [user("deploy it"), toolCall("t1", "bash")];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["deploy it"]))).toBe(true);
  });

  it("refuses a transcript that stops at the user's prompt (turn still running)", () => {
    const history = [user("run the long job")];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["run the long job"]))).toBe(false);
  });

  it("refuses a STALE transcript whose reply belongs to the previous turn", () => {
    // Two prompts locally, one answered turn on the server: adopting this
    // would drop the user's newest prompt out of the transcript and pass off
    // the old answer as the new one.
    const history = [user("first"), assistant("answer to first")];
    const local = localMidTurn(["first", "second"]);
    expect(persistedAnswersLocalTurn(history, local)).toBe(false);
  });

  it("accepts a transcript that ran ahead of us (queued input already answered)", () => {
    const history = [
      user("first"),
      assistant("answer to first"),
      user("second"),
      assistant("answer to second"),
    ];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["first", "second"]))).toBe(true);
  });

  it("does not count an earlier message the server never stored as a turn", () => {
    const history = [user("first"), assistant("one"), user("second"), assistant("two")];
    const [firstPrompt, firstReply, ...rest] = localMidTurn(["first", "second"]);
    const failed: Message[] = [
      { id: 90, role: "user", content: "lost", state: "done", sentAs: "in-90", notSent: true },
      { id: 91, role: "assistant", content: "Failed to fetch", state: "done", failed: true },
    ];
    expect(persistedAnswersLocalTurn(history, [firstPrompt, firstReply, ...failed, ...rest])).toBe(true);
    expect(persistedAnswersLocalTurn(history.slice(0, 2), [firstPrompt, firstReply, ...failed, ...rest])).toBe(false);
  });

  it("refuses a persisted turn the server recorded as failed", () => {
    // historyToMessages only marks `failed` from an explicit error row; a
    // transcript ending in a user prompt is the common not-yet-answered
    // shape, and an empty history can never be a recovery.
    expect(persistedAnswersLocalTurn([], localMidTurn(["anything"]))).toBe(false);
    expect(persistedAnswersLocalTurn(null, localMidTurn(["anything"]))).toBe(false);
    expect(persistedAnswersLocalTurn(undefined, localMidTurn(["anything"]))).toBe(false);
  });

  it("does not treat a trailing user prompt as an answer", () => {
    // Our newest prompt has no reply behind it: the trailing user row is
    // skipped, and the answer above it covers only the FIRST turn.
    const history = [user("first"), assistant("answer"), user("second")];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["first", "second"]))).toBe(false);
  });

  // Codex round 10 on #1584. The server commits a turn's user message when
  // that turn STARTS, so a successor already running leaves the transcript
  // ending in ITS prompt with OUR completed answer immediately above.
  // Requiring the answer to be the last row read that shape as "no answer for
  // your turn" and stamped a recovered slot failed over an answer sitting
  // right there.
  it("finds our answer behind a running successor's committed prompt", () => {
    const history = [user("first"), assistant("answer to first"), user("second")];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["first"]))).toBe(true);
  });

  it("still refuses when the answer above the successor is not ours", () => {
    // Three prompts locally, and the transcript's newest answer covers only
    // the first: the successor's prompt cannot stand in for the reply we are
    // waiting on.
    const history = [user("first"), assistant("answer to first"), user("second")];
    expect(
      persistedAnswersLocalTurn(history, localMidTurn(["first", "second", "third"])),
    ).toBe(false);
  });

  // F-35. A notice or a compaction summary can land after a turn's committed
  // prompt while that turn has no answer: it failed before writing anything,
  // or it is still running. historyToMessages draws each as an assistant-role
  // message (a notice rides on an empty one when no reply is open), and
  // neither is the turn's reply. Reading one as the answer adopted the
  // transcript and skipped the outcome lookup, so a failed turn lost its error
  // and Retry, and a running turn's recovery ended early.
  it("refuses a notice that landed after our unanswered prompt", () => {
    const history = [user("run the long job"), notice("An administrator switched this chat's model.")];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["run the long job"]))).toBe(false);
  });

  it("refuses a compaction summary that landed after our unanswered prompt", () => {
    const history = [user("run the long job"), compaction("Summary of the chat so far.")];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["run the long job"]))).toBe(false);
  });

  it("refuses a notice above a running successor's prompt when our turn has no answer", () => {
    const history = [
      user("first"),
      assistant("answer to first"),
      user("second"),
      notice("Model upgraded."),
      user("third"),
    ];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["first", "second"]))).toBe(false);
  });

  it("refuses a successor whose only item is a notice when the chase needs its answer", () => {
    const history = [user("first"), assistant("answer to first"), user("second"), notice("Model upgraded.")];
    expect(
      persistedAnswersLocalTurn(history, localMidTurn(["first", "second"]), {
        requireTrailingAnswer: true,
      }),
    ).toBe(false);
  });

  it("still finds our answer behind a later compaction summary and notice", () => {
    const history = [
      user("run the long job"),
      assistant("all done"),
      turnSummary(),
      compaction("Summary of the chat so far."),
      notice("Model upgraded."),
    ];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["run the long job"]))).toBe(true);
    expect(
      persistedAnswersLocalTurn(history, localMidTurn(["run the long job"]), {
        requireTrailingAnswer: true,
      }),
    ).toBe(true);
  });

  it("counts a finished turn with no written reply as answered when a notice landed mid-turn", () => {
    // The prompt commits when the turn starts and the rest when it ends, so a
    // notice written in between sits under the turn's own rows and they join
    // it. The turn_summary is the server's record that the turn finished.
    const history = [user("run the long job"), notice("Model upgraded."), turnSummary()];
    expect(persistedAnswersLocalTurn(history, localMidTurn(["run the long job"]))).toBe(true);
  });
});

