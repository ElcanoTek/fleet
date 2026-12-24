import { describe, expect, it } from "vitest";
import {
  buildTranscriptRows,
  canRetryTurn,
  hasHiddenOtherUserTurnDetails,
  messageHasRenderableContent,
  sentRunningTurn,
  showsEmptyReplyNotice,
  turnSendersByMessageId,
  type BuildTranscriptRowsInput,
} from "./transcriptRows";
import type { Message } from "./history";

const userMsg = (id: number, content: string, injectedContext?: string): Message => ({
  id,
  role: "user",
  content,
  injectedContext,
  state: "done",
});
const assistantMsg = (id: number, content: string, state: Message["state"] = "done"): Message => ({
  id,
  role: "assistant",
  content,
  state,
});

const build = (
  messages: Message[],
  over: Partial<BuildTranscriptRowsInput> = {},
) =>
  buildTranscriptRows({
    messages,
    summaryIndex: -1,
    summaryExpanded: false,
    isSummarizing: false,
    summarizeError: null,
    ...over,
  });

describe("messageHasRenderableContent", () => {
  it("keeps a user turn with text", () => {
    expect(messageHasRenderableContent(userMsg(1, "hello"))).toBe(true);
  });

  it("keeps a user turn whose only content is injected context", () => {
    expect(messageHasRenderableContent(userMsg(1, "", "\n---\n**User attached files:**"))).toBe(
      true,
    );
  });

  it("drops a user turn with nothing at all", () => {
    expect(messageHasRenderableContent(userMsg(1, ""))).toBe(false);
    expect(messageHasRenderableContent(userMsg(1, "   \n "))).toBe(false);
    expect(messageHasRenderableContent(userMsg(1, "", "  "))).toBe(false);
  });

  it("never drops an assistant turn — empty ones still draw an affordance", () => {
    // In flight: the thinking indicator. Finished with no text: the
    // "finished without a written reply" safety net.
    expect(messageHasRenderableContent(assistantMsg(1, "", "thinking"))).toBe(true);
    expect(messageHasRenderableContent(assistantMsg(1, ""))).toBe(true);
  });

  it("never drops a compaction summary — the banner is its own chrome", () => {
    expect(
      messageHasRenderableContent({ ...assistantMsg(1, ""), kind: "summary" }),
    ).toBe(true);
  });
});

describe("buildTranscriptRows", () => {
  it("emits one message row per message, in order", () => {
    const rows = build([userMsg(1, "q"), assistantMsg(2, "a")]);
    expect(rows).toEqual([
      { kind: "message", message: userMsg(1, "q"), isPreSummary: false },
      { kind: "message", message: assistantMsg(2, "a"), isPreSummary: false },
    ]);
  });

  // QA finding #11: an image-only user turn in a teammate-branched chat came
  // across with its images stripped. Branches created before the server-side
  // fix still hold that row, so the renderer must emit NO element for it —
  // an empty bubble is a container whose height is decided by padding and
  // line-box rounding, which is exactly what the stick-to-bottom loop
  // oscillates against.
  it("emits no row for residue left by a transcript-only branch copy", () => {
    const rows = build([userMsg(1, "q"), assistantMsg(2, "a"), userMsg(3, "")]);
    expect(rows).toHaveLength(2);
    expect(rows.some((r) => r.kind === "message" && r.message.id === 3)).toBe(false);
  });

  it("keeps the leading summarize card and error rows", () => {
    const rows = build([userMsg(1, "q")], {
      isSummarizing: true,
      summarizeError: "nope",
    });
    expect(rows[0]).toEqual({ kind: "summarizing" });
    expect(rows[1]).toEqual({ kind: "summarize-error" });
  });

  // docs/CHAT-HISTORY-WINDOW.md: a conversation loaded in part offers the
  // turns before it as the first row, above everything loaded.
  it("puts the load-earlier row first when older turns are not loaded", () => {
    const messages = [
      userMsg(1, "old q"),
      assistantMsg(2, "old a"),
      { ...assistantMsg(3, "summary text"), kind: "summary" as const },
      userMsg(4, "new q"),
    ];
    expect(build([userMsg(1, "q")], { hasEarlier: true }).map((r) => r.kind)).toEqual(["load-earlier", "message"]);
    expect(
      build(messages, { hasEarlier: true, summaryIndex: 2, summaryExpanded: false, isSummarizing: true }).map((r) => r.kind),
    ).toEqual(["load-earlier", "summarizing", "expander", "summary", "message"]);
    // Nothing older: no row, as before the window existed.
    expect(build([userMsg(1, "q")]).map((r) => r.kind)).toEqual(["message"]);
    expect(build([userMsg(1, "q")], { hasEarlier: false }).map((r) => r.kind)).toEqual(["message"]);
  });

  it("collapses the pre-summary range behind a single expander", () => {
    const messages = [
      userMsg(1, "old q"),
      assistantMsg(2, "old a"),
      { ...assistantMsg(3, "summary text"), kind: "summary" as const },
      userMsg(4, "new q"),
    ];
    const rows = build(messages, { summaryIndex: 2, summaryExpanded: false });
    expect(rows.map((r) => r.kind)).toEqual(["expander", "summary", "message"]);
  });

  it("shows the pre-summary range dimmed when expanded", () => {
    const messages = [
      userMsg(1, "old q"),
      { ...assistantMsg(2, "summary text"), kind: "summary" as const },
      userMsg(3, "new q"),
    ];
    const rows = build(messages, { summaryIndex: 1, summaryExpanded: true });
    expect(rows.map((r) => r.kind)).toEqual(["message", "summary", "message"]);
    expect(rows[0]).toMatchObject({ isPreSummary: true });
    expect(rows[2]).toMatchObject({ isPreSummary: false });
  });

  it("still emits the expander when the first collapsed turn is itself empty", () => {
    // The expander stands in for the whole hidden RANGE, not for message 0.
    const messages = [
      userMsg(1, ""),
      { ...assistantMsg(2, "summary text"), kind: "summary" as const },
    ];
    const rows = build(messages, { summaryIndex: 1, summaryExpanded: false });
    expect(rows.map((r) => r.kind)).toEqual(["expander", "summary"]);
  });
});

// The empty-reply safety net says the turn COMPLETED without an answer. Every
// other terminal state with its own banner has to silence it, or the transcript
// tells two contradictory stories about one turn — which is what a stopped turn
// did after a reload, when replay forgot to mark it cancelled.
describe("showsEmptyReplyNotice", () => {
  it("shows for a finished assistant turn with no written reply", () => {
    expect(showsEmptyReplyNotice(assistantMsg(1, ""))).toBe(true);
    expect(showsEmptyReplyNotice(assistantMsg(1, "  \n "))).toBe(true);
  });

  it("stays quiet when there is an answer, or the turn is still running", () => {
    expect(showsEmptyReplyNotice(assistantMsg(1, "the answer"))).toBe(false);
    expect(showsEmptyReplyNotice(assistantMsg(1, "", "thinking"))).toBe(false);
    expect(showsEmptyReplyNotice(assistantMsg(1, "", "streaming"))).toBe(false);
  });

  it("defers to a stopped turn's own banner", () => {
    expect(showsEmptyReplyNotice({ ...assistantMsg(1, ""), cancelled: true })).toBe(false);
  });

  it("defers to the failed, model-required and retrying banners", () => {
    expect(showsEmptyReplyNotice({ ...assistantMsg(1, ""), failed: true })).toBe(false);
    expect(
      showsEmptyReplyNotice({
        ...assistantMsg(1, ""),
        modelRequired: { reason: "fatal", failedModel: "m", statusCode: 0, message: "x" },
      }),
    ).toBe(false);
    expect(
      showsEmptyReplyNotice({
        ...assistantMsg(1, ""),
        retrying: { statusCode: 429, title: "", message: "", delayMs: 0 },
      }),
    ).toBe(false);
  });

  it("stays quiet when the turn answered with an interactive card", () => {
    const card = { id: "c1", name: "show_ui", input: "{}", state: "done", resultText: "UI_DISPLAYED card_id=c1" };
    expect(showsEmptyReplyNotice({ ...assistantMsg(1, ""), toolCalls: [card] } as Message)).toBe(false);
    // A refused card drew nothing, so the notice still explains the blank turn.
    const refused = { ...card, resultText: "UI_INVALID: bad spec" };
    expect(showsEmptyReplyNotice({ ...assistantMsg(1, ""), toolCalls: [refused] } as Message)).toBe(true);
  });

  it("defers to approval and memory cards, which own the turn", () => {
    expect(
      showsEmptyReplyNotice({
        ...assistantMsg(1, ""),
        approvals: [{ id: "a1", tool: "bash", summary: {}, status: "pending" }],
      }),
    ).toBe(false);
    expect(
      showsEmptyReplyNotice({
        ...assistantMsg(1, ""),
        memoryProposals: [{ id: "p1", content: "fact", status: "pending" }],
      }),
    ).toBe(false);
  });
});

// Every Retry under a turn runs retryLastUserMessage, which truncates the
// conversation's NEWEST turn server-side and re-sends the NEWEST prompt —
// whichever bubble the button sits under. Offered under an older turn it
// deletes a later reply and re-runs a later prompt, so only the latest
// assistant turn may offer it (the gate Regenerate always had).
describe("canRetryTurn", () => {
  const stopped = (id: number): Message => ({ ...assistantMsg(id, ""), cancelled: true });
  const prompt = userMsg(3, "Summarize the report");
  const ME = "alice@example.com";

  it("offers Retry on the latest assistant turn when nothing is streaming", () => {
    expect(canRetryTurn(stopped(4), 4, false, prompt, ME)).toBe(true);
    expect(canRetryTurn({ ...assistantMsg(4, ""), failed: true }, 4, false, prompt, ME)).toBe(true);
    expect(canRetryTurn(assistantMsg(4, ""), 4, false, prompt, ME)).toBe(true);
  });

  it("withholds it from an older turn, whatever state that turn ended in", () => {
    expect(canRetryTurn(stopped(2), 4, false, prompt, ME)).toBe(false);
    expect(canRetryTurn({ ...assistantMsg(2, ""), failed: true }, 4, false, prompt, ME)).toBe(false);
    expect(canRetryTurn(assistantMsg(2, ""), 4, false, prompt, ME)).toBe(false);
  });

  it("withholds it while a turn is streaming, even on the latest turn", () => {
    expect(canRetryTurn(stopped(4), 4, true, prompt, ME)).toBe(false);
  });

  it("withholds it when the transcript has no assistant turn to point at", () => {
    expect(canRetryTurn(stopped(4), null, false, prompt, ME)).toBe(false);
  });

  it("withholds it when there is no user turn to re-send", () => {
    expect(canRetryTurn(stopped(4), 4, false, undefined, ME)).toBe(false);
  });

  // Retry re-posts the last user turn as the owner's own prompt. A turn fleet
  // started itself or an administrator's message is not that: re-posting it
  // would show fleet's wrapper text as the owner's bubble, delete the
  // administrator's provenance, and run it without the limits its kind
  // carries (an admin message's Manual approvals).
  it.each([
    ["admin_message", "[Message from an administrator: robbie@ops]\nPublish the log."],
    ["chat_patrol", "[Scheduled patrol: Pacing (run #3)]\ncheck pacing"],
    ["approval_resume", "The approval card was settled. Continue."],
  ] as const)("withholds it when the last user turn is a %s turn", (kind, content) => {
    const last: Message = { id: 3, role: "user", kind, content, state: "done" };
    expect(canRetryTurn(stopped(4), 4, false, last, ME)).toBe(false);
    expect(canRetryTurn({ ...assistantMsg(4, ""), failed: true }, 4, false, last, ME)).toBe(false);
    expect(canRetryTurn(assistantMsg(4, "done"), 4, false, last, ME)).toBe(false);
  });

  it("offers it on an explicit plain-text user turn", () => {
    expect(canRetryTurn(stopped(4), 4, false, { ...prompt, kind: "text" }, ME)).toBe(true);
  });

  // In a Multiplayer chat the last user turn may be a teammate's. Re-sent by
  // the owner it would run as the owner, with the owner's connections and
  // approval mode, under the owner's name. The owner's own turns there carry
  // their email too.
  it("withholds it when the last user turn is a teammate's", () => {
    const theirs: Message = { ...prompt, senderEmail: "bob@example.com" };
    expect(canRetryTurn(stopped(4), 4, false, theirs, ME)).toBe(false);
    expect(canRetryTurn({ ...assistantMsg(4, ""), failed: true }, 4, false, theirs, ME)).toBe(false);
    expect(canRetryTurn(assistantMsg(4, "done"), 4, false, theirs, ME)).toBe(false);
  });

  it("offers it on the viewer's own turn in a Multiplayer chat", () => {
    expect(canRetryTurn(stopped(4), 4, false, { ...prompt, senderEmail: "Alice@Example.com" }, ME)).toBe(true);
  });
});

describe("turnSendersByMessageId and hasHiddenOtherUserTurnDetails", () => {
  it("flags teammate turns in a multiplayer chat and owner turns when viewed by a teammate", () => {
    const msgs: Message[] = [
      { id: 1, role: "user", content: "owner question", state: "done" },
      { id: 2, role: "assistant", content: "owner answer", state: "done" },
      { id: 3, role: "user", content: "teammate question", senderEmail: "alice@elcanotek.com", state: "done" },
      { id: 4, role: "assistant", content: "teammate answer", state: "done" },
      { id: 5, role: "user", content: "my question", senderEmail: "brad@elcanotek.com", state: "done" },
      {
        id: 6,
        role: "assistant",
        content: "my answer",
        state: "done",
        summary: {
          costUsd: 0.03,
          promptTokens: 1200,
          completionTokens: 300,
          cachedTokens: 0,
          cacheCreationTokens: 0,
          durationMs: 2500,
          model: "anthropic/claude-sonnet-4.6",
        },
      },
    ];
    const senders = turnSendersByMessageId(msgs);
    expect(senders.get(2)).toBeUndefined();
    expect(senders.get(4)).toBe("alice@elcanotek.com");
    expect(senders.get(6)).toBe("brad@elcanotek.com");

    // As the conversation owner (Brad):
    // - Turn 2 (owner's own unattributed turn): not another user's turn.
    expect(hasHiddenOtherUserTurnDetails(msgs[1], senders.get(2), "brad@elcanotek.com", true)).toBe(false);
    // - Turn 4 (Alice's turn in Brad's multiplayer chat): hidden turn details!
    expect(hasHiddenOtherUserTurnDetails(msgs[3], senders.get(4), "brad@elcanotek.com", true)).toBe(true);
    // - Turn 6 (Brad's own attributed turn): not another user's turn.
    expect(hasHiddenOtherUserTurnDetails(msgs[5], senders.get(6), "brad@elcanotek.com", true)).toBe(false);

    // As a non-owner participant (Brad viewing Alice's multiplayer chat):
    // - Turn 2 (unattributed owner turn): hidden turn details!
    expect(hasHiddenOtherUserTurnDetails(msgs[1], senders.get(2), "brad@elcanotek.com", false)).toBe(true);
    // - Turn 4 (Alice's turn): hidden turn details!
    expect(hasHiddenOtherUserTurnDetails(msgs[3], senders.get(4), "brad@elcanotek.com", false)).toBe(true);
    // - Turn 6 (Brad's own turn in Alice's chat): Brad's own turn -> false.
    expect(hasHiddenOtherUserTurnDetails(msgs[5], senders.get(6), "brad@elcanotek.com", false)).toBe(false);
  });

  it("still flags a cancelled or failed teammate turn whose summary was redacted to zero metrics", () => {
    const msg: Message = {
      id: 2,
      role: "assistant",
      content: "",
      cancelled: true,
      state: "done",
      summary: {
        costUsd: 0,
        promptTokens: 0,
        completionTokens: 0,
        cachedTokens: 0,
        cacheCreationTokens: 0,
        durationMs: 0,
        cancelled: true,
        model: "anthropic/claude-sonnet-4.6",
      },
    };
    expect(hasHiddenOtherUserTurnDetails(msg, "alice@elcanotek.com", "brad@elcanotek.com", true)).toBe(true);
  });

  it("preserves the initiating turn sender when another participant steers mid-turn", () => {
    const msgs: Message[] = [
      { id: 1, role: "user", content: "start turn", senderEmail: "alice@elcanotek.com", state: "done" },
      { id: 2, role: "user", content: "also check Q4", senderEmail: "brad@elcanotek.com", steered: true, state: "done" },
      { id: 3, role: "assistant", content: "working on it", state: "done" },
    ];
    const senders = turnSendersByMessageId(msgs);
    expect(senders.get(3)).toBe("alice@elcanotek.com");
    expect(hasHiddenOtherUserTurnDetails(msgs[2], senders.get(3), "brad@elcanotek.com", true)).toBe(true);
  });

  it("resets turn sender attribution on unattributed automatic turns (approval_resume / chat_patrol)", () => {
    const msgs: Message[] = [
      { id: 1, role: "user", content: "teammate question", senderEmail: "alice@elcanotek.com", state: "done" },
      { id: 2, role: "assistant", content: "teammate answer", state: "done" },
      { id: 3, role: "user", kind: "approval_resume", content: "resume notice", state: "done" },
      { id: 4, role: "assistant", content: "owner resumed answer", state: "done" },
    ];
    const senders = turnSendersByMessageId(msgs);
    expect(senders.get(2)).toBe("alice@elcanotek.com");
    expect(senders.get(4)).toBeUndefined();
    expect(hasHiddenOtherUserTurnDetails(msgs[3], senders.get(4), "brad@elcanotek.com", true)).toBe(false);
    expect(hasHiddenOtherUserTurnDetails(msgs[3], senders.get(4), "alice@elcanotek.com", false)).toBe(true);
  });
});


describe("sentRunningTurn", () => {
  const sent = (id: number, senderEmail?: string, steered?: boolean): Message => ({
    ...userMsg(id, "go"),
    ...(senderEmail ? { senderEmail } : {}),
    ...(steered ? { steered } : {}),
  });
  it("is the viewer's when they sent the prompt being answered", () => {
    expect(sentRunningTurn([sent(1, "a@x.com"), sent(2, "B@x.com")], "b@x.com")).toBe(true);
    expect(sentRunningTurn([sent(1)], "b@x.com")).toBe(true);
  });
  it("is not when a teammate sent it, even if the viewer steered it", () => {
    expect(sentRunningTurn([sent(1, "a@x.com"), sent(2, "b@x.com", true)], "b@x.com")).toBe(false);
    expect(sentRunningTurn([], "b@x.com")).toBe(false);
  });
});
