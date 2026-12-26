import { describe, expect, it, vi } from "vitest";
import {
  applyContextCompacted,
  contextCompactedFromRecords,
  applyContextPressure,
  applyModelRequired,
  applyRetryNotice,
  applyToolResult,
  cardCallFromResult,
  applyTurnOutcome,
  cachedPercent,
  clearRetryNotice,
  conversationTotals,
  historyToMessages,
  hydrateResolvedApproval,
  approvalStatusFromOutcome,
  approvalMayHaveChangedSchedules,
  effectiveToolName,
  humanToolLabel,
  recentSteps,
  toolActivityLabel,
  toolCallLabel,
  isResendablePrompt,
  isResendableAt,
  parsePythonStream,
  prettyToolName,
  safePretty,
  shortModelName,
  toolIcon,
  type HistoryEntry,
  type Message,
  type ModelRequiredEventPayload,
  type ToolCall,
  type TurnSummary,
} from "./history";
import { isNotRun } from "./ToolChips";
import { NOT_RUN_TEXTS } from "@/app/shared/lib/notRun";
import { showsEmptyReplyNotice } from "./transcriptRows";

// Small helper so test fixtures read like a transcript.
const user = (text: string): HistoryEntry => ({
  role: "user",
  type: "text",
  content: { text },
});
const asText = (text: string): HistoryEntry => ({
  role: "assistant",
  type: "text",
  content: { text },
});
const reasoning = (text: string): HistoryEntry => ({
  role: "assistant",
  type: "reasoning",
  content: { text },
});
const toolCall = (id: string, name: string, input = "{}"): HistoryEntry => ({
  role: "assistant",
  type: "tool_call",
  content: { id, name, input },
});
const toolResult = (id: string, name: string, text: string, is_err = false): HistoryEntry => ({
  role: "tool",
  type: "tool_result",
  content: { id, name, text, is_err },
});

describe("historyToMessages", () => {
  it("returns empty for empty input", () => {
    expect(historyToMessages([])).toEqual([]);
  });

  it("opens a fresh user Message per user text row", () => {
    const msgs = historyToMessages([user("first"), user("second")]);
    expect(msgs).toHaveLength(2);
    expect(msgs[0]).toMatchObject({ role: "user", content: "first" });
    expect(msgs[1]).toMatchObject({ role: "user", content: "second" });
  });

  // QA finding #6: server-injected context (the attachment manifest, the
  // "Shared file library (files your administrator published…)" block, …) now
  // arrives in its own field so the transcript can render it outside the user's
  // bubble. `content.text` must be exactly what the user typed.
  it("carries injected_context beside the user's text without merging it in", () => {
    const injected =
      "\n\n---\n**Shared file library (files your administrator published):**\n- `rates.csv`\n";
    const msgs = historyToMessages([
      { role: "user", type: "text", content: { text: "what is the CPM?" }, injected_context: injected },
    ]);
    expect(msgs).toHaveLength(1);
    expect(msgs[0].content).toBe("what is the CPM?");
    expect(msgs[0].injectedContext).toBe(injected);
  });

  it("leaves a legacy row alone — blocks stay in the text, no injectedContext", () => {
    // Rows written before migration 056 have the column empty and the blocks
    // still inside content.text. We deliberately do NOT parse them back out.
    const legacy = "what is the CPM?\n\n---\n**User attached files:**\n- `spend.csv`";
    const msgs = historyToMessages([user(legacy)]);
    expect(msgs[0].content).toBe(legacy);
    expect(msgs[0].injectedContext).toBeUndefined();
  });

  it("normalises an absent or blank injected_context to undefined", () => {
    expect(historyToMessages([user("hi")])[0].injectedContext).toBeUndefined();
    expect(
      historyToMessages([
        { role: "user", type: "text", content: { text: "hi" }, injected_context: "   \n " },
      ])[0].injectedContext,
    ).toBeUndefined();
  });

  it("coalesces assistant text + reasoning + tool calls into one Message", () => {
    const msgs = historyToMessages([
      user("go"),
      reasoning("thinking"),
      toolCall("c1", "run_python", '{"code":"1+1"}'),
      toolResult("c1", "run_python", `{"stdout":"2"}`),
      asText("two"),
    ]);
    expect(msgs).toHaveLength(2);
    const assistant = msgs[1];
    expect(assistant.role).toBe("assistant");
    expect(assistant.reasoning).toBe("thinking");
    expect(assistant.content).toBe("two");
    expect(assistant.toolCalls).toHaveLength(1);
    expect(assistant.toolCalls?.[0]).toMatchObject({
      id: "c1",
      name: "run_python",
      state: "done",
    });
    expect(assistant.toolCalls?.[0].resultText).toContain("stdout");
  });

  it("parses run_python tool result into stdout/stderr (not the raw JSON envelope)", () => {
    const msgs = historyToMessages([
      user("go"),
      toolCall("c1", "run_python"),
      toolResult(
        "c1",
        "run_python",
        `{"status":"success","stdout":"hi\\n","stderr":"","execution_time_ms":42}`,
      ),
      asText("ok"),
    ]);
    const stream = msgs[1].pythonStreams?.[0];
    expect(stream).toBeDefined();
    expect(stream?.stdout).toBe("hi\n");
    expect(stream?.executionMs).toBe(42);
  });

  it("falls back to raw text when the run_python envelope is unparsable", () => {
    const msgs = historyToMessages([
      user("go"),
      toolCall("c1", "run_python"),
      toolResult("c1", "run_python", "not json"),
    ]);
    expect(msgs[1].pythonStreams?.[0].stdout).toBe("not json");
  });

  // Separate reasoning blocks are separate paragraphs, as they stream live: a
  // single newline is a soft break in Markdown, and rendered "first second".
  it("joins multiple reasoning blocks as paragraphs", () => {
    const msgs = historyToMessages([
      user("go"),
      reasoning("first"),
      reasoning("second"),
      asText("ok"),
    ]);
    expect(msgs[1].reasoning).toBe("first\n\nsecond");
  });

  // Journal recovery persists one text row per step; read back they must not
  // run together as "deal.Found it."
  it("joins multiple assistant text rows as paragraphs", () => {
    const msgs = historyToMessages([
      user("go"),
      asText("Let me check the deal."),
      toolCall("c1", "bash"),
      toolResult("c1", "bash", "ok"),
      asText("Found it."),
    ]);
    expect(msgs[1].content).toBe("Let me check the deal.\n\nFound it.");
  });

  it("marks a tool_result as errored when is_err=true", () => {
    const msgs = historyToMessages([
      user("go"),
      toolCall("c1", "bash"),
      toolResult("c1", "bash", "exit 1", true),
      asText("failed"),
    ]);
    expect(msgs[1].toolCalls?.[0].state).toBe("error");
  });

  it("carries a by-reference show_ui card's spec from its result row; other rows get none", () => {
    const spec = JSON.stringify({ title: "Intake", components: [{ type: "text", text: "x" }] });
    const msgs = historyToMessages([
      user("go"),
      toolCall("b1", "bash"),
      toolResult("b1", "bash", "ok"),
      toolCall("u1", "show_ui", JSON.stringify({ from_result: { call_id: "b1" } })),
      { role: "tool", type: "tool_result", content: { id: "u1", name: "show_ui", text: "UI_DISPLAYED card_id=u1", is_err: false, card: spec } },
      asText("done"),
    ]);
    const [bash, ui] = msgs[1].toolCalls ?? [];
    expect(ui.card).toBe(spec);
    expect(bash.card).toBeUndefined();
  });

  it("binds each result to its own occurrence of a reused call id (Codex P2 on #1819)", () => {
    const spec = (title: string) => JSON.stringify({ title, components: [{ type: "text", text: "x" }] });
    const ref = JSON.stringify({ from_result: { tool: "intake_card" } });
    const msgs = historyToMessages([
      user("go"),
      toolCall("dup", "show_ui", ref),
      { role: "tool", type: "tool_result", content: { id: "dup", name: "show_ui", text: "UI_DISPLAYED card_id=dup", is_err: false, card: spec("First") } },
      toolCall("dup", "show_ui", ref),
      { role: "tool", type: "tool_result", content: { id: "dup", name: "show_ui", text: "UI_DISPLAYED card_id=dup", is_err: false, card: spec("Second") } },
      asText("done"),
    ]);
    const [first, second] = msgs[1].toolCalls ?? [];
    expect(JSON.parse(first.card ?? "{}").title).toBe("First");
    expect(JSON.parse(second.card ?? "{}").title).toBe("Second");
  });

  it("cardCallFromResult: a result carrying its call's input adds the call once", () => {
    const shown = { id: "ui1", name: "show_ui", input: "{}" };
    // Another participant's card: no call frame came first.
    expect(cardCallFromResult([], shown)).toEqual([{ ...shown, state: "pending" }]);
    // A call already waiting for this result is the one it answers.
    const waiting: ToolCall[] = [{ id: "ui1", name: "show_ui", input: "{}", state: "pending" }];
    expect(cardCallFromResult(waiting, shown)).toBe(waiting);
    // A settled call with a reused id is an earlier card: this one is new.
    const settled: ToolCall[] = [{ ...waiting[0], state: "done", resultText: "UI_DISPLAYED" }];
    expect(cardCallFromResult(settled, shown)).toHaveLength(2);
    // An ordinary result (no input) never adds a call.
    expect(cardCallFromResult([], { id: "q1", name: "run_python" })).toEqual([]);
  });

  it("applyToolResult: first waiting occurrence, else every call with the id", () => {
    const calls = [
      { id: "a", name: "t", input: "{}", state: "done" as const },
      { id: "a", name: "t", input: "{}", state: "done" as const },
    ];
    const once = applyToolResult(calls, "a", (t) => ({ ...t, resultText: "r1" }));
    expect(once.map((t) => t.resultText)).toEqual(["r1", undefined]);
    const twice = applyToolResult(once, "a", (t) => ({ ...t, resultText: "r2" }));
    expect(twice.map((t) => t.resultText)).toEqual(["r1", "r2"]);
    // Both answered: a later row (an approval resolution) replaces them all.
    const resolved = applyToolResult(twice, "a", (t) => ({ ...t, resultText: "final" }));
    expect(resolved.map((t) => t.resultText)).toEqual(["final", "final"]);
  });

  it("ignores a tool_result whose id has no matching call (no retroactive creation)", () => {
    const msgs = historyToMessages([
      user("go"),
      toolResult("missing", "bash", "orphan"),
      asText("what"),
    ]);
    expect(msgs[1].toolCalls ?? []).toHaveLength(0);
  });

  it("applies an approval resolution that lands before its own tool_call (out-of-order)", () => {
    // Repro of the send_email "looks like nothing happened" bug: the user
    // clicks Send before the turn that issued the call is persisted, so the
    // appended 202 result row sorts BEFORE the call + APPROVAL_REQUIRED rows.
    const sent = `{"status_code":202,"status":"queued"}`;
    const msgs = historyToMessages([
      user("put it in an email"),
      toolCall("preview", "preview_email"),
      toolResult("preview", "preview_email", "PREVIEW_DISPLAYED", true),
      asText("Staged a preview for you."),
      // Resolution appended out of order (lower id than the call below):
      toolResult("send1", "mcp_sendgrid_send_email", sent),
      user("send to jeanne"),
      toolCall("send1", "mcp_sendgrid_send_email"),
      toolResult("send1", "mcp_sendgrid_send_email", "APPROVAL_REQUIRED: staged", true),
      asText("I have staged the email."),
    ]);
    const sendCall = msgs
      .flatMap((m) => m.toolCalls ?? [])
      .find((t) => t.id === "send1");
    expect(sendCall).toBeDefined();
    // The real 202 outcome wins over the APPROVAL_REQUIRED placeholder.
    expect(sendCall?.state).toBe("done");
    expect(sendCall?.resultText).toContain("202");
  });

  it("applies an in-order approval resolution appended after its call+placeholder", () => {
    // Non-race ordering: resolution row lands after the call in the same
    // (still-open) assistant turn. Must also win over the placeholder.
    const msgs = historyToMessages([
      user("send it"),
      toolCall("send1", "mcp_sendgrid_send_email"),
      toolResult("send1", "mcp_sendgrid_send_email", "APPROVAL_REQUIRED: staged", true),
      asText("Staged."),
      toolResult("send1", "mcp_sendgrid_send_email", `{"status_code":202}`),
    ]);
    const sendCall = msgs.flatMap((m) => m.toolCalls ?? []).find((t) => t.id === "send1");
    expect(sendCall?.state).toBe("done");
    expect(sendCall?.resultText).toContain("202");
  });

  it("starts an assistant Message even if history opens with a tool call (orphan-safe)", () => {
    const msgs = historyToMessages([toolCall("c1", "bash")]);
    expect(msgs).toHaveLength(1);
    expect(msgs[0].role).toBe("assistant");
    expect(msgs[0].toolCalls?.[0].id).toBe("c1");
  });

  it("assigns stable monotonically increasing ids", () => {
    const msgs = historyToMessages([user("a"), asText("b"), user("c"), asText("d")]);
    expect(msgs.map((m) => m.id)).toEqual([1, 2, 3, 4]);
  });

  it("threads the MAX persisted messages.id onto dbId per group (#454 branch point)", () => {
    const msgs = historyToMessages([
      { id: 100, role: "user", type: "text", content: { text: "go" } },
      { id: 101, role: "assistant", type: "reasoning", content: { text: "think" } },
      { id: 102, role: "assistant", type: "tool_call", content: { id: "c1", name: "run_python", input: "{}" } },
      { id: 103, role: "tool", type: "tool_result", content: { id: "c1", name: "run_python", text: "ok", is_err: false } },
      { id: 104, role: "assistant", type: "text", content: { text: "done" } },
    ]);
    // The user message carries its own id; the aggregated assistant turn carries
    // the MAX id of its entries (104) — the cut point that includes the whole turn.
    expect(msgs[0].dbId).toBe(100);
    expect(msgs[1].dbId).toBe(104);
  });

  it("leaves dbId undefined for entries without a persisted id (in-flight, not branchable)", () => {
    const msgs = historyToMessages([user("hi"), asText("yo")]);
    expect(msgs[0].dbId).toBeUndefined();
    expect(msgs[1].dbId).toBeUndefined();
  });

  it("emits a banner-style summary message with kind=summary + meta", () => {
    const summary: HistoryEntry = {
      role: "assistant",
      type: "summary",
      content: {
        text: "Brief: user asked X, we did Y.",
        model: "anthropic/claude-sonnet-4.6",
        prompt_tokens: 12000,
        completion_tokens: 250,
        cost_usd: 0.04,
      },
    };
    const msgs = historyToMessages([
      user("first"),
      asText("first reply"),
      summary,
      user("after summary"),
    ]);
    // user, assistant, summary banner, user — distinct messages
    expect(msgs).toHaveLength(4);
    const banner = msgs[2];
    expect(banner.kind).toBe("summary");
    expect(banner.role).toBe("assistant");
    expect(banner.content).toBe("Brief: user asked X, we did Y.");
    expect(banner.summaryMeta).toEqual({
      model: "anthropic/claude-sonnet-4.6",
      promptTokens: 12000,
      completionTokens: 250,
      costUsd: 0.04,
    });
  });

  it("splits at a content-free summary boundary (a teammate's branch) without rendering it", () => {
    const msgs = historyToMessages([
      user("go"),
      asText("raw:\n```\n"),
      { id: 7, role: "assistant", type: "summary_boundary", content: {} },
      asText("[after](https://example.com/after)"),
    ]);
    // Same split as the summary banner, but no banner and no empty message.
    expect(msgs.map((m) => [m.role, m.kind, m.content])).toEqual([
      ["user", undefined, "go"],
      ["assistant", undefined, "raw:\n```\n"],
      ["assistant", undefined, "[after](https://example.com/after)"],
    ]);
  });

  it("flushes any in-flight assistant Message when a summary entry arrives", () => {
    const msgs = historyToMessages([
      user("go"),
      asText("partial"),
      reasoning("midway"),
      // summary should NOT collapse into the assistant turn
      {
        role: "assistant",
        type: "summary",
        content: { text: "summary text" },
      },
    ]);
    // user, assistant (text+reasoning coalesced), summary banner
    expect(msgs).toHaveLength(3);
    expect(msgs[1].kind).not.toBe("summary");
    expect(msgs[1].content).toBe("partial");
    expect(msgs[2].kind).toBe("summary");
  });
});

// A stopped turn has to read as stopped after a reload, the way it did live.
// Live, `turn.cancelled` marks the message cancelled ("Turn stopped. Retry").
// What Postgres keeps of that turn is below — identical for the web's Stop and
// for `POST /conversations/{id}/cancel` — and the ONLY durable trace of the
// stop is the summary's `cancelled`: no assistant text, no error row. Replay
// used to copy that flag onto the summary alone, so the reloaded message looked
// completed and the transcript said "The assistant finished without a written
// reply." about a turn the user had stopped.
describe("historyToMessages — a stopped turn replayed from history", () => {
  const prompt: HistoryEntry = {
    id: 41,
    role: "user",
    type: "text",
    content: { text: "Use run_python to sleep for 60 seconds, then say done." },
  };
  const sleepCall: HistoryEntry = {
    id: 42,
    role: "assistant",
    type: "tool_call",
    content: { id: "call_1", name: "run_python", input: '{"code":"import time; time.sleep(60)"}' },
  };
  const cancelledResult: HistoryEntry = {
    id: 43,
    role: "tool",
    type: "tool_result",
    content: {
      id: "call_1",
      name: "run_python",
      text: "python execution cancelled (context canceled); sandbox retired: run aborted",
      is_err: true,
    },
  };
  const summary = (extra: Record<string, unknown> = {}): HistoryEntry => ({
    id: 44,
    role: "assistant",
    type: "turn_summary",
    content: {
      cost_usd: 0.0012,
      prompt_tokens: 5100,
      completion_tokens: 40,
      duration_ms: 4200,
      model: "anthropic/claude-sonnet-4.6",
      ...extra,
    },
  });

  it("marks the reply of a patrol run that saved notes for the next one", () => {
    const text: HistoryEntry = { id: 43, role: "assistant", type: "text", content: { text: "At 91%." } };
    const reply = (extra?: Record<string, unknown>) => historyToMessages([text, summary(extra)]).at(-1);
    expect(reply({ carry_forward: { text: "[context compaction] notes" } })?.carryForward).toBe(true);
    expect(reply()?.carryForward).toBeUndefined();
  });

  it("marks the message cancelled, as the live turn.cancelled does", () => {
    const msgs = historyToMessages([
      prompt,
      sleepCall,
      cancelledResult,
      summary({ cancelled: true }),
    ]);
    expect(msgs).toHaveLength(2);
    const stopped = msgs[1];
    expect(stopped).toMatchObject({
      role: "assistant",
      content: "",
      state: "done",
      cancelled: true,
      dbId: 44,
    });
    // The "stopped ·" chip (Show details) keys on the summary's own flag.
    expect(stopped.summary?.cancelled).toBe(true);
    expect(stopped.failed).toBeUndefined();
    expect(stopped.toolCalls?.[0]).toMatchObject({ id: "call_1", state: "error" });
    // "Turn stopped." renders; the completed-turn safety net does not.
    expect(showsEmptyReplyNotice(stopped)).toBe(false);
  });

  it("does the same when the stopped turn also persisted reasoning", () => {
    const msgs = historyToMessages([
      prompt,
      { id: 42, role: "assistant", type: "reasoning", content: { text: "I'll sleep first." } },
      { ...sleepCall, id: 43 },
      { ...cancelledResult, id: 44 },
      { ...summary({ cancelled: true }), id: 45 },
    ]);
    expect(msgs).toHaveLength(2);
    expect(msgs[1].reasoning).toBe("I'll sleep first.");
    expect(msgs[1].cancelled).toBe(true);
    expect(showsEmptyReplyNotice(msgs[1])).toBe(false);
  });

  it("keeps text that streamed before the stop and still reads as stopped", () => {
    const msgs = historyToMessages([
      prompt,
      asText("Starting the sleep now. "),
      sleepCall,
      cancelledResult,
      summary({ cancelled: true }),
    ]);
    const stopped = msgs[1];
    expect(stopped.content).toBe("Starting the sleep now. ");
    expect(stopped.cancelled).toBe(true);
    expect(stopped.summary?.cancelled).toBe(true);
    expect(showsEmptyReplyNotice(stopped)).toBe(false);
  });

  // A Stop that lands while the step's first call runs leaves the step's other
  // calls unstarted: fleet answers each with a fixed "Not run" result flagged
  // not_run (the chat-stream recording stopped-mid-step.sse). After a reload
  // they still draw as not run, and the call the stop interrupted still as
  // failed.
  it("still draws the calls a stop kept from starting as not run", () => {
    const notRunCall: HistoryEntry = {
      id: 45,
      role: "assistant",
      type: "tool_call",
      content: { id: "call_2", name: "write_file", input: '{"path":"notes.txt","content":"x"}' },
    };
    const notRunResult: HistoryEntry = {
      id: 46,
      role: "tool",
      type: "tool_result",
      content: { id: "call_2", name: "write_file", text: NOT_RUN_TEXTS[0], is_err: true, not_run: true },
    };
    const msgs = historyToMessages([
      prompt,
      sleepCall,
      notRunCall,
      cancelledResult,
      notRunResult,
      { ...summary({ cancelled: true }), id: 47 },
    ]);
    expect(msgs).toHaveLength(2);
    const stopped = msgs[1];
    expect(stopped.cancelled).toBe(true);
    const [interrupted, notRun] = stopped.toolCalls ?? [];
    expect(interrupted).toMatchObject({ id: "call_1", state: "error" });
    expect(notRun).toMatchObject({ id: "call_2", state: "error", resultText: NOT_RUN_TEXTS[0], notRun: true });
    expect(interrupted.notRun).toBeUndefined();
    expect(isNotRun(interrupted)).toBe(false);
    expect(isNotRun(notRun)).toBe(true);
  });

  // Crash recovery flags a call that never dispatched and was not answered
  // before the restart: it draws as not run too, though the turn ended in an
  // error, not a stop.
  it("draws a call recovery flagged as not run as not run", () => {
    const msgs = historyToMessages([
      prompt,
      sleepCall,
      {
        id: 43,
        role: "tool",
        type: "tool_result",
        content: {
          id: "call_1",
          name: "run_python",
          text: "[fleet] This tool call was refused or blocked before execution and then the server restarted. It did NOT execute; no side effect occurred.",
          is_err: true,
          not_run: true,
        },
      },
      summary(),
    ]);
    const [recovered] = msgs[1].toolCalls ?? [];
    expect(recovered).toMatchObject({ id: "call_1", state: "error", notRun: true });
    expect(isNotRun(recovered)).toBe(true);
  });

  it("leaves a completed turn with no written reply to the safety net", () => {
    // Same rows, but the turn ran to completion without writing an answer.
    for (const completed of [summary(), summary({ cancelled: false })]) {
      const msgs = historyToMessages([
        prompt,
        sleepCall,
        { ...cancelledResult, content: { id: "call_1", name: "run_python", text: '{"stdout":""}', is_err: false } },
        completed,
      ]);
      const done = msgs[1];
      expect(done.cancelled).toBeUndefined();
      expect(done.summary?.cancelled).toBeFalsy();
      expect(showsEmptyReplyNotice(done)).toBe(true);
    }
  });

  it("restores the failed-turn card when the provider failed after a tool ran", () => {
    // The tool ran, then the provider failed: fleet commits the tool records
    // and a summary carrying the turn.model_required card it showed live.
    const failure = {
      reason: "retry_exhausted",
      failed_model: "google/gemini-4-argon",
      status_code: 502,
      message: "The selected model's provider is failing repeatedly. Pick a different model to continue.",
    };
    const msgs = historyToMessages([
      prompt,
      sleepCall,
      { ...cancelledResult, content: { id: "call_1", name: "run_python", text: '{"stdout":""}', is_err: false } },
      summary({ failure }),
    ]);
    expect(msgs).toHaveLength(2);
    const failed = msgs[1];
    expect(failed).toMatchObject({
      state: "done",
      failed: true,
      content: failure.message,
      modelRequired: {
        reason: "retry_exhausted",
        failedModel: "google/gemini-4-argon",
        statusCode: 502,
        message: failure.message,
      },
    });
    expect(failed.cancelled).toBeUndefined();
    expect(failed.summary?.costUsd).toBe(0.0012);
    expect(failed.toolCalls?.[0]).toMatchObject({ id: "call_1", state: "done" });
    expect(showsEmptyReplyNotice(failed)).toBe(false);
  });

  it("keeps the stop on its own turn — the next turn is not cancelled", () => {
    const msgs = historyToMessages([
      prompt,
      sleepCall,
      cancelledResult,
      summary({ cancelled: true }),
      { id: 50, role: "user", type: "text", content: { text: "try again, 1 second" } },
      { id: 51, role: "assistant", type: "text", content: { text: "done" } },
      { ...summary(), id: 52 },
    ]);
    expect(msgs).toHaveLength(4);
    expect(msgs[1].cancelled).toBe(true);
    expect(msgs[3].cancelled).toBeUndefined();
    expect(msgs[3].content).toBe("done");
  });
});

describe("prettyToolName", () => {
  it.each([
    ["mcp_explorer_search_emails", "explorer: search_emails"],
    ["mcp_email_search_emails", "email: search_emails"],
    ["mcp_sendgrid_send_email", "sendgrid: send_email"],
    ["mcp_fastio_download", "fastio_download"],
    ["bash", "bash"],
    ["run_python", "run_python"],
  ])("%s → %s", (input, expected) => {
    expect(prettyToolName(input)).toBe(expected);
  });
});

describe("humanToolLabel", () => {
  it.each([
    ["view_file", "Reading file"],
    ["find_files", "Finding files"],
    ["search_files", "Searching files"],
    ["edit_file", "Editing file"],
    ["write_file", "Writing file"],
    ["run_python", "Running Python"],
    ["bash", "Running shell"],
    ["task_tracker", "Updating plan"],
    ["web_fetch", "Fetching page"],
    ["smart_search", "Searching the web"],
    ["mcp_email_send_email", "Sending email"],
    ["mcp_explorer_search_emails", "Searching inbox"],
    ["mcp_explorer_search_emails_fuzzy", "Searching inbox"],
    ["mcp_explorer_find_latest_report", "Email find latest report"],
    ["mcp_email_search_emails", "Searching inbox"],
    ["mcp_email_archive_thread", "Email archive thread"],
    ["mcp_sendgrid_send", "SendGrid send"],
    // SSP MCPs strip both `mcp_<server>_` and the redundant tool
    // prefix (`pm_`, `ix_`, etc.) so we don't get
    // "Pubmatic pm run standard report" which is triple-redundant.
    ["mcp_pubmatic_pm_run_standard_report", "PubMatic run standard report"],
    ["mcp_indexexchange_ix_list_report_files", "Index Exchange list report files"],
    ["mcp_indexexchange_ix_run_marketplace_draft_report", "Index Exchange run marketplace draft report"],
    ["mcp_magnite_magnite_download_report", "Magnite download report"],
    ["mcp_xandr_xandr_run_curator_report", "Xandr run curator report"],
    ["mcp_medianet_mn_queue_report_data", "Media.net queue report data"],
    // Production bundles' server ids carry the `_mcp` suffix.
    ["mcp_magnite_mcp_magnite_update_deal", "Magnite update deal"],
    ["mcp_pubmatic_mcp_pm_run_standard_report", "PubMatic run standard report"],
    ["mcp_openx_mcp_ox_create_deal", "OpenX create deal"],
    ["mcp_triplelift_mcp_tl_update_deal", "TripleLift update deal"],
    ["mcp_equativ_mcp_eq_create_deal", "Equativ create deal"],
    ["mcp_nexxen_mcp_nx_create_deal", "Nexxen create deal"],
    ["mcp_medianet_mcp_medianet_list_deals", "Media.net list deals"],
    ["mcp_fastio_download", "Fastio download"],
    ["web_search", "Searching the web"],
    ["tool_search", "Finding the right tool"],
    ["tool_describe", "Checking tool options"],
    ["tool_call", "Using a tool"],
    ["xlsx_workbook", "Working on spreadsheet"],
    ["preview_email", "Previewing email"],
    ["download_url", "Downloading file"],
    ["show_ui", "Building view"],
    ["generate_image", "Creating image"],
    ["playwright_browser", "Using the browser"],
    ["manage_tasks", "Checking scheduled tasks"],
    ["schedule_task", "Scheduling task"],
    ["save_memory", "Checking memory"],
    ["propose_memory", "Suggesting a memory"],
    ["mcp_fastio_helpers_find", "Searching Fast.io"],
    ["mcp_fastio_helpers_workspace_info", "Checking Fast.io folders"],
    ["mcp_fastio_helpers_download_partitions", "Downloading Fast.io data"],
    ["mcp_fastio_helpers_upload_file", "Uploading to Fast.io"],
    // Lists, moves or deletes, depending on its input.
    ["mcp_fast_io_storage", "Working in Fast.io"],
    ["mcp_fast_io_comment", "Fast.io comment"],
    ["mcp_ses_outbound_send_email", "Sending email"],
    ["mcp_ses_outbound_render_email", "Rendering email"],
    ["mcp_ses_outbound_validate_email_content", "Validating email"],
    ["mcp_ses_outbound_check_email_template", "Validating email"],
    ["mcp_ses_outbound_list_email_templates", "Preparing email"],
    ["mcp_microsoft-365_list-mail-messages", "Microsoft 365 list mail messages"],
    ["mcp_microsoft_365_get_me", "Microsoft 365 get me"],
    ["mcp_pages_get_page", "Pages get page"],
    ["mcp_pages_refresh_refresh_campaign_page", "Pages refresh campaign page"],
    ["mcp_keel_list_datasets", "Keel list datasets"],
    ["mcp_lens_get_job", "Lens get job"],
    ["unknown_tool", "Unknown tool"],
  ])("%s → %s", (input, expected) => {
    expect(humanToolLabel(input)).toBe(expected);
  });
});

describe("effectiveToolName", () => {
  it.each([
    ["bash", '{"name":"mcp_x_y"}', "bash"],
    ["tool_call", '{"name":"mcp_explorer_search_emails","arguments":{}}', "mcp_explorer_search_emails"],
    ["tool_call", '{"name":" mcp_x_y "}', "mcp_x_y"],
    ["tool_call", '{"name":""}', "tool_call"],
    ["tool_call", '{"name":7}', "tool_call"],
    ["tool_call", "null", "tool_call"],
    ["tool_call", '{"name":"mcp_x', "tool_call"],
    ["tool_call", "", "tool_call"],
  ])("%s %s → %s", (name, input, expected) => {
    expect(effectiveToolName({ name, input })).toBe(expected);
  });
});

describe("toolCallLabel", () => {
  const label = (name: string, args: unknown) => toolCallLabel({ name, input: JSON.stringify(args) });

  it.each([
    ["view_file", { path: "/workspace/protocols/fastio-mcp.md" }, "Reading fastio-mcp.md"],
    ["edit_file", { path: "notes.md" }, "Editing notes.md"],
    ["write_file", { path: "C:\\Users\\brad\\plan.md" }, "Writing plan.md"],
    ["xlsx_workbook", { action: "set_cell", path: "out/qa_test.xlsx" }, "Updating qa_test.xlsx"],
    ["xlsx_workbook", { action: "inspect", path: "out/qa_test.xlsx" }, "Reading qa_test.xlsx"],
    ["view_file", { path: "/" }, "Reading file"],
    ["web_search", { query: "  weather\n in   Boston " }, "Searching the web for “weather in Boston”"],
    ["smart_search", { query: "" }, "Searching the web"],
    ["mcp_explorer_search_emails", { query: "Amazon" }, "Searching inbox for “Amazon”"],
    ["mcp_explorer_search_emails_fuzzy", { keywords: ["pacing", "Q3"] }, "Searching inbox for “pacing, Q3”"],
    ["mcp_explorer_search_emails", { date_from: "2026-01-01" }, "Searching inbox"],
    ["mcp_fastio_helpers_find", { query: "invoices" }, "Searching Fast.io for “invoices”"],
    ["web_fetch", { url: "https://docs.example.com/a/b?token=s3cret#frag" }, "Fetching docs.example.com"],
    ["download_url", { url: "https://user:pa55@files.example.com:8443/x.csv?sig=abc" }, "Downloading from files.example.com"],
    ["download_url", { url: "fleet-download://opaque-handle" }, "Downloading file"],
    ["web_fetch", { url: "/relative?token=s3cret" }, "Fetching page"],
    // Nothing else of an input is ever shown.
    ["bash", { command: "cat /etc/secret", path: "/etc/secret", query: "x" }, "Running shell"],
    ["mcp_keel_list_datasets", { query: "x", path: "/a/b" }, "Keel list datasets"],
    ["view_file", ["not", "an", "object"], "Reading file"],
  ])("%s %j → %s", (name, args, expected) => {
    expect(label(name, args)).toBe(expected);
  });

  it("reads through the tool_call bridge, wrapped arguments included", () => {
    const name = "mcp_explorer_search_emails";
    expect(label("tool_call", { name, arguments: { query: "Amazon" } })).toBe("Searching inbox for “Amazon”");
    expect(label("tool_call", { name, arguments: [{ query: "Amazon" }] })).toBe("Searching inbox for “Amazon”");
    expect(label("tool_call", { name })).toBe("Searching inbox");
  });

  it("cuts long values on whole characters and drops invisible ones", () => {
    expect(label("web_search", { query: "x".repeat(28) })).toBe(`Searching the web for “${"x".repeat(28)}”`);
    expect(label("web_search", { query: "🎄".repeat(29) })).toBe(`Searching the web for “${"🎄".repeat(27)}…”`);
    expect(label("view_file", { path: `a/${"n".repeat(60)}.md` })).toBe(`Reading ${"n".repeat(39)}…`);
    expect(label("view_file", { path: "a/evil\u202Efdp.exe" })).toBe("Reading evil fdp.exe");
  });

  it("falls back to the plain label for an input that is not whole", () => {
    expect(toolCallLabel({ name: "view_file", input: '{"path":"a' })).toBe("Reading file");
    expect(toolCallLabel({ name: "view_file" })).toBe("Reading file");
  });
});

describe("toolActivityLabel", () => {
  const call = (name: string, state: ToolCall["state"] = "pending", args: unknown = {}): ToolCall => ({ id: name, name, input: JSON.stringify(args), state });
  const search = (query: string) => call("mcp_explorer_search_emails", "pending", { query });
  const read = (path: string, state: ToolCall["state"] = "pending") => call("view_file", state, { path });

  it.each<[string, ToolCall[], string]>([
    ["nothing yet", [], ""],
    ["one call, with what it is on", [call("bash", "done"), search("Amazon")], "Searching inbox for “Amazon”"],
    ["the newest call when none is running", [call("bash", "done"), read("a/b.md", "error")], "Reading b.md"],
    ["one tool running three times", [search("a"), search("b"), search("c")], "Searching inbox (3)"],
    ["two tools", [search("a"), read("b.md")], "Searching inbox · Reading file"],
    ["two tools, one twice", [read("a"), call("bash"), read("b")], "Reading file (2) · Running shell"],
    ["two tools that read the same", [search("a"), call("mcp_email_search_emails")], "Searching inbox (2)"],
    ["three tools", [search("a"), read("b"), call("bash")], "Searching inbox +2 more"],
    ["many calls", [read("a"), read("b"), call("bash"), call("run_python"), call("bash")], "Reading file (2) +3 more"],
  ])("%s", (_when, calls, expected) => {
    expect(toolActivityLabel(calls)).toBe(expected);
  });
});

describe("recentSteps", () => {
  let n = 0;
  const call = (name: string, state: ToolCall["state"] = "done", args: unknown = {}): ToolCall => ({ id: `c${n++}`, name, input: JSON.stringify(args), state });
  const labels = (calls: ToolCall[], statusNamesLast = true) => recentSteps(calls, statusNamesLast).map((s) => s.label);

  it("lists the last three finished steps, oldest first", () => {
    const calls = [call("bash"), call("run_python"), call("web_fetch", "done", { url: "https://a.example/x?t=1" }), call("view_file", "done", { path: "d/a.md" }), call("xlsx_workbook", "pending")];
    expect(labels(calls)).toEqual(["Running Python", "Fetching a.example", "Reading a.md"]);
  });

  it("counts calls in a row to one kind of tool as one step", () => {
    const search = () => call("mcp_explorer_search_emails", "done", { query: "a" });
    expect(labels([search(), search(), search(), call("bash"), search(), call("view_file", "pending")])).toEqual([
      "Searching inbox (3)",
      "Running shell",
      "Searching inbox for “a”",
    ]);
  });

  it("leaves out the call the status line shows between steps", () => {
    const calls = [call("bash"), call("run_python")];
    expect(labels(calls)).toEqual(["Running shell"]);
    // "Answering now…" shows instead of it.
    expect(labels(calls, false)).toEqual(["Running shell", "Running Python"]);
    expect(labels([call("bash")])).toEqual([]);
    expect(labels([])).toEqual([]);
  });

  it("checks off only calls that worked", () => {
    expect(labels([call("bash", "error"), call("run_python"), call("view_file", "pending")])).toEqual(["Running Python"]);
  });

  it("keeps keys apart when a call id is reused", () => {
    const same = (name: string): ToolCall => ({ id: "x", name, input: "{}", state: "done" });
    const ids = recentSteps([same("bash"), same("run_python"), same("bash")], false).map((s) => s.id);
    expect(new Set(ids).size).toBe(3);
  });
});

describe("toolIcon", () => {
  it("picks emoji by tool class", () => {
    expect(toolIcon("run_python")).toBe("🐍");
    expect(toolIcon("bash")).toBe("❯");
    expect(toolIcon("task_tracker")).toBe("✓");
    expect(toolIcon("view_file")).toBe("📄");
    expect(toolIcon("write_file")).toBe("📄");
    expect(toolIcon("edit_file")).toBe("📄");
    expect(toolIcon("find_files")).toBe("🔎");
    expect(toolIcon("search_files")).toBe("🔎");
    expect(toolIcon("web_fetch")).toBe("🔎");
    expect(toolIcon("smart_search")).toBe("🔎");
    expect(toolIcon("mcp_explorer_search_emails")).toBe("📧");
    expect(toolIcon("mcp_email_search_emails")).toBe("📧");
    expect(toolIcon("mcp_sendgrid_send_email")).toBe("📤");
    expect(toolIcon("something_unknown")).toBe("🛠");
  });
});

describe("safePretty", () => {
  it("pretty-prints valid JSON", () => {
    const out = safePretty(`{"a":1,"b":[2,3]}`);
    expect(out).toContain('"a": 1');
    expect(out.split("\n").length).toBeGreaterThan(1);
  });

  it("returns the raw string when input is not valid JSON", () => {
    expect(safePretty("not json")).toBe("not json");
  });

  it("handles empty string", () => {
    expect(safePretty("")).toBe("");
  });

  it("handles parsing failures by returning raw string", () => {
    expect(safePretty("{malformed")).toBe("{malformed");
  });

  it("handles thrown errors during parsing", () => {
    const spy = vi.spyOn(JSON, "parse").mockImplementation(() => {
      throw new Error("mock error");
    });
    expect(safePretty("{}")).toBe("{}");
    spy.mockRestore();
  });
});

describe("cachedPercent", () => {
  // OpenRouter's `prompt_tokens` already contains cached+fresh; the formula
  // must use promptTokens as the denominator alone. These fixtures come from
  // real OpenRouter responses captured while debugging.

  it("returns null when no prompt tokens yet", () => {
    expect(cachedPercent({ promptTokens: 0, cachedTokens: 0 })).toBeNull();
  });

  it("returns 0 when nothing was cached", () => {
    expect(cachedPercent({ promptTokens: 4028, cachedTokens: 0 })).toBe(0);
  });

  it("matches OpenRouter's reported hit rate on a warm cache", () => {
    // gpt-4o-mini, second call with 4028 prompt tokens, 3968 served from cache.
    expect(cachedPercent({ promptTokens: 4028, cachedTokens: 3968 })).toBe(98);
  });

  it("floors a near-total hit to 99 rather than rounding up to 100", () => {
    // claude-sonnet-4.5, second call with 6424 prompt tokens, 6410 from cache.
    // Real ratio is 99.78%; the latest user message can never be cached, so
    // displaying "100% cached" on a warm turn would look like a broken chip.
    expect(cachedPercent({ promptTokens: 6424, cachedTokens: 6410 })).toBe(99);
  });

  it("caps at 100 when cachedTokens exceeds promptTokens (defensive)", () => {
    // Shouldn't happen in practice but we guard against upstream accounting drift.
    expect(cachedPercent({ promptTokens: 100, cachedTokens: 200 })).toBe(100);
  });
});

describe("shortModelName", () => {
  it("strips the OpenRouter provider prefix", () => {
    expect(shortModelName("anthropic/claude-sonnet-4.6")).toBe("claude-sonnet-4.6");
    expect(shortModelName("openai/gpt-5.4")).toBe("gpt-5.4");
  });

  it("passes through slugs without a provider segment", () => {
    expect(shortModelName("claude")).toBe("claude");
  });

  it("returns empty string for missing input", () => {
    expect(shortModelName(undefined)).toBe("");
    expect(shortModelName("")).toBe("");
  });
});

describe("conversationTotals", () => {
  const summary = (partial: Partial<TurnSummary>): TurnSummary => ({
    costUsd: 0,
    promptTokens: 0,
    completionTokens: 0,
    cachedTokens: 0,
    cacheCreationTokens: 0,
    durationMs: 0,
    ...partial,
  });

  it("returns zeroed totals with null cache% when there are no summaries", () => {
    const t = conversationTotals([]);
    expect(t.costUsd).toBe(0);
    expect(t.turns).toBe(0);
    expect(t.cachedPercent).toBeNull();
  });

  it("sums cost and token-weights the cache-hit %", () => {
    // Two turns: one cold (17k fresh), one warm (17k with 15k cached). A
    // naive mean-of-percents would say (0 + 88) / 2 = 44%; token-weighted
    // says 15k / 34k = 44%. These happen to match here — the point is to
    // guard against silently switching back to a mean-of-percents later.
    const t = conversationTotals([
      summary({ costUsd: 0.003, promptTokens: 17000, cachedTokens: 0 }),
      summary({ costUsd: 0.0005, promptTokens: 17000, cachedTokens: 15000 }),
    ]);
    expect(t.turns).toBe(2);
    expect(t.costUsd).toBeCloseTo(0.0035, 6);
    expect(t.cachedPercent).toBe(44);
  });

  it("caps cached at prompt per-turn before summing", () => {
    // One turn with cached > prompt (defensive) — the cap happens per-turn,
    // not on the sum, so the conversation total can't exceed 100.
    const t = conversationTotals([
      summary({ promptTokens: 100, cachedTokens: 500 }),
      summary({ promptTokens: 100, cachedTokens: 0 }),
    ]);
    expect(t.cachedPercent).toBe(50);
  });

  it("returns null cache% when no turn has prompt tokens yet", () => {
    const t = conversationTotals([summary({ costUsd: 0.01, promptTokens: 0 })]);
    expect(t.cachedPercent).toBeNull();
  });
});

// Small helper so each test starts from a known-shape message.
const assistantMessage = (overrides: Partial<Message> = {}): Message => ({
  id: 1,
  role: "assistant",
  content: "",
  state: "thinking",
  ...overrides,
});

describe("applyRetryNotice", () => {
  it("stamps a retry notice with all four fields", () => {
    const out = applyRetryNotice(assistantMessage(), {
      status_code: 429,
      title: "too many requests",
      message: "rate limited",
      delay_ms: 500,
    });
    expect(out.retrying).toEqual({
      statusCode: 429,
      title: "too many requests",
      message: "rate limited",
      delayMs: 500,
    });
  });

  it("defaults missing fields rather than blowing up", () => {
    const out = applyRetryNotice(assistantMessage(), {});
    expect(out.retrying).toEqual({ statusCode: 0, title: "", message: "", delayMs: 0 });
  });

  it("does not change state — a retry is non-terminal", () => {
    const out = applyRetryNotice(assistantMessage({ state: "streaming" }), { status_code: 503 });
    expect(out.state).toBe("streaming");
    expect(out.failed).toBeUndefined();
    expect(out.modelRequired).toBeUndefined();
  });

  it("does not touch content or reasoning buffers", () => {
    const out = applyRetryNotice(
      assistantMessage({ content: "half a reply", reasoning: "partial thought" }),
      { status_code: 429 },
    );
    expect(out.content).toBe("half a reply");
    expect(out.reasoning).toBe("partial thought");
  });
});

describe("clearRetryNotice", () => {
  it("is a no-op on messages without a retry flag", () => {
    const m = assistantMessage();
    expect(clearRetryNotice(m)).toBe(m); // same reference so React can skip re-render
  });

  it("removes the retry flag when present", () => {
    const withRetry = applyRetryNotice(assistantMessage(), { status_code: 429 });
    const cleared = clearRetryNotice(withRetry);
    expect(cleared.retrying).toBeUndefined();
  });
});

describe("applyContextPressure", () => {
  it("stamps the pressure fields from a snake_case payload", () => {
    const out = applyContextPressure(assistantMessage(), {
      used_tokens: 150000,
      window_size: 200000,
      pct: 0.75,
    });
    expect(out.contextPressure).toEqual({ usedTokens: 150000, windowSize: 200000, pct: 0.75 });
  });

  it("defaults missing fields to zero rather than throwing", () => {
    const out = applyContextPressure(assistantMessage(), {});
    expect(out.contextPressure).toEqual({ usedTokens: 0, windowSize: 0, pct: 0 });
  });

  it("is non-terminal — state, content, and reasoning are untouched", () => {
    const out = applyContextPressure(
      assistantMessage({ state: "streaming", content: "hi", reasoning: "thinking" }),
      { pct: 0.8 },
    );
    expect(out.state).toBe("streaming");
    expect(out.content).toBe("hi");
    expect(out.reasoning).toBe("thinking");
    expect(out.failed).toBeUndefined();
  });
});

describe("applyContextCompacted", () => {
  it("stamps the compaction fields and clears any prior pressure warning", () => {
    const warned = applyContextPressure(assistantMessage(), { pct: 0.95 });
    const out = applyContextCompacted(warned, { removed_turns: 12, summary_tokens: 4200 });
    expect(out.contextCompacted).toEqual({ removedTurns: 12, summaryTokens: 4200 });
    expect(out.contextPressure).toBeUndefined();
  });

  it("defaults missing fields to zero", () => {
    const out = applyContextCompacted(assistantMessage(), {});
    expect(out.contextCompacted).toEqual({ removedTurns: 0, summaryTokens: 0 });
  });
  it("names the skills the latest summary kept", () => {
    const once = applyContextCompacted(assistantMessage(), {
      removed_turns: 110,
      kept_skills: ["user-skills/deal-quality-check/SKILL.md", "skills/lens-classification/SKILL.md"],
    });
    expect(once.contextCompacted?.keptSkills).toEqual(["deal-quality-check", "lens-classification"]);
    // A later summary that could keep only one copy is the current state.
    const twice = applyContextCompacted(once, {
      removed_turns: 76,
      kept_skills: ["user-skills/deal-quality-check/SKILL.md"],
    });
    expect(twice.contextCompacted).toEqual({ removedTurns: 76, summaryTokens: 0, keptSkills: ["deal-quality-check"] });
    // An elision writes no summary and leaves the whole note alone.
    const elided = applyContextCompacted(twice, { trigger: "elision" });
    expect(elided.contextCompacted).toEqual(twice.contextCompacted);
    // An elision with no summary before it still shows the plain note.
    expect(applyContextCompacted(assistantMessage(), { trigger: "elision" }).contextCompacted).toEqual({
      removedTurns: 0,
      summaryTokens: 0,
    });
  });
});

describe("contextCompactedFromRecords", () => {
  it("rebuilds the notice the latest compaction showed live", () => {
    expect(
      contextCompactedFromRecords([
        { head: 1, removed: 110, summary: "s1", skills: ["skills/old/SKILL.md"] },
        { head: 1, removed: 76, summary: "s2", skills: ["user-skills/deal-quality-check/SKILL.md"] },
      ]),
    ).toEqual({ removedTurns: 76, summaryTokens: 0, keptSkills: ["deal-quality-check"] });
    // The latest record keeping no copy means none is kept now.
    expect(
      contextCompactedFromRecords([
        { removed: 10, skills: ["skills/old/SKILL.md"] },
        { removed: 5 },
      ]),
    ).toEqual({ removedTurns: 5, summaryTokens: 0 });
  });

  it("is undefined for a turn that did not compact", () => {
    expect(contextCompactedFromRecords(undefined)).toBeUndefined();
    expect(contextCompactedFromRecords([])).toBeUndefined();
  });

  it("survives a reload through historyToMessages", () => {
    const msgs = historyToMessages([
      { id: 1, role: "user", type: "text", content: { text: "/deal-quality-check" }, created_at: 1 },
      { id: 2, role: "assistant", type: "text", content: { text: "Done." }, created_at: 2 },
      {
        id: 3,
        role: "assistant",
        type: "turn_summary",
        content: { compactions: [{ head: 1, removed: 12, summary: "s", skills: ["skills/x/SKILL.md"] }] },
        created_at: 3,
      },
    ] as HistoryEntry[]);
    const assistant = msgs.find((m) => m.role === "assistant");
    expect(assistant?.contextCompacted).toEqual({ removedTurns: 12, summaryTokens: 0, keptSkills: ["x"] });
  });
});

describe("applyModelRequired", () => {
  it("marks the turn done+failed and stashes the server reason", () => {
    const out = applyModelRequired(assistantMessage({ content: "partial output" }), {
      reason: "retry_exhausted",
      failed_model: "anthropic/claude-sonnet-4.6",
      status_code: 429,
      message: "The selected model is rate-limiting this request. Retrying did not help.",
    });
    expect(out.state).toBe("done");
    expect(out.failed).toBe(true);
    expect(out.content).toBe("partial output");
    expect(out.modelRequired).toEqual({
      reason: "retry_exhausted",
      failedModel: "anthropic/claude-sonnet-4.6",
      statusCode: 429,
      message: "The selected model is rate-limiting this request. Retrying did not help.",
    });
  });

  it("uses the server message as fallback content when nothing streamed", () => {
    const out = applyModelRequired(assistantMessage(), {
      reason: "context_too_large",
      failed_model: "anthropic/claude-haiku-4.5",
      message: "Conversation exceeds the selected model's window.",
    });
    expect(out.content).toBe("Conversation exceeds the selected model's window.");
  });

  it("defaults reason to 'fatal' when the server sends an unknown value", () => {
    const out = applyModelRequired(assistantMessage(), {
      reason: "whatever-new-thing",
      message: "x",
    });
    expect(out.modelRequired?.reason).toBe("fatal");
  });

  it("clears any in-flight retry notice — model_required supersedes retry", () => {
    const withRetry = applyRetryNotice(assistantMessage(), { status_code: 429 });
    const out = applyModelRequired(withRetry, { reason: "retry_exhausted", message: "x" });
    expect(out.retrying).toBeUndefined();
  });

  it("falls back to generic copy when the server omits the message", () => {
    const out = applyModelRequired(assistantMessage(), { reason: "fatal" });
    expect(out.modelRequired?.message).toContain("different model");
    expect(out.content).toContain("different model");
  });

  it("falls back to generic copy when payload.message is an empty string", () => {
    const out = applyModelRequired(assistantMessage(), { reason: "fatal", message: "" });
    expect(out.modelRequired?.message).toContain("different model");
    expect(out.content).toContain("different model");
  });

  it("safely handles wrong types for failed_model and status_code in payload", () => {
    const out = applyModelRequired(assistantMessage(), {
      reason: "retry_exhausted",
      failed_model: 123, // Should be string
      status_code: "429", // Should be number
    } as unknown as ModelRequiredEventPayload);

    expect(out.modelRequired?.failedModel).toBe(""); // Default for wrong type
    expect(out.modelRequired?.statusCode).toBe(0); // Default for wrong type
  });

  it("preserves credits_exhausted reason and falls back to the Elcano licensing message", () => {
    const out = applyModelRequired(assistantMessage(), {
      reason: "credits_exhausted",
      failed_model: "anthropic/claude-sonnet-4.6",
      status_code: 403,
    });
    expect(out.modelRequired?.reason).toBe("credits_exhausted");
    expect(out.modelRequired?.statusCode).toBe(403);
    expect(out.modelRequired?.message).toContain("licensing@elcanotek.com");
    expect(out.content).toContain("licensing@elcanotek.com");
  });

  it("maps a fatal 402 payload to credits_exhausted and replaces legacy message", () => {
    const out = applyModelRequired(assistantMessage(), {
      reason: "fatal",
      failed_model: "anthropic/claude-sonnet-4.6",
      status_code: 402,
      message: "The selected model returned an error (HTTP 402). Pick a different model to continue.",
    });
    expect(out.modelRequired?.reason).toBe("credits_exhausted");
    expect(out.modelRequired?.message).toContain("licensing@elcanotek.com");
    expect(out.content).toContain("licensing@elcanotek.com");
  });
});

// A server-reported outcome (#1593) is what the client stamps on a slot whose
// stream died and whose turn Postgres has no answer for. Before it existed,
// that slot was either called a dropped connection (whatever really happened)
// or left as a blank reply with no Retry.
describe("applyTurnOutcome", () => {
  it("recovers the model-picker banner from a model_required outcome", () => {
    const out = applyTurnOutcome(assistantMessage(), {
      state: "failed",
      reason: "model_required",
      detail: {
        reason: "retry_exhausted",
        failed_model: "anthropic/claude-sonnet-4.6",
        status_code: 429,
        message: "The selected model is rate-limiting this request.",
      },
    });
    expect(out.state).toBe("done");
    expect(out.failed).toBe(true);
    expect(out.modelRequired?.reason).toBe("retry_exhausted");
    expect(out.modelRequired?.failedModel).toBe("anthropic/claude-sonnet-4.6");
  });

  it("uses the server's own message for a generic failure", () => {
    const out = applyTurnOutcome(assistantMessage(), {
      state: "failed",
      reason: "error",
      detail: { message: "the turn ended unexpectedly due to an internal error" },
    });
    expect(out.failed).toBe(true);
    expect(out.content).toBe(
      "the turn ended unexpectedly due to an internal error",
    );
  });

  it("keeps whatever streamed rather than overwriting it with the reason", () => {
    const out = applyTurnOutcome(
      assistantMessage({ content: "partial answer" }),
      { state: "failed", reason: "error", detail: { message: "boom" } },
    );
    expect(out.content).toBe("partial answer");
    expect(out.failed).toBe(true);
  });

  it("falls back to generic copy when the record names no cause", () => {
    const out = applyTurnOutcome(assistantMessage(), { state: "failed" });
    expect(out.failed).toBe(true);
    expect(out.content).toContain("ended before it could answer");
  });

  it("marks a cancelled turn cancelled, not failed", () => {
    const out = applyTurnOutcome(assistantMessage({ content: "half" }), {
      state: "cancelled",
      reason: "cancelled",
      detail: { reason: "cost_ceiling_reached" },
    });
    expect(out.state).toBe("done");
    expect(out.cancelled).toBe(true);
    expect(out.failed).toBeUndefined();
    expect(out.content).toBe("half");
  });

  it("clears an in-flight retry notice — the turn is over either way", () => {
    const withRetry = applyRetryNotice(assistantMessage(), { status_code: 429 });
    const out = applyTurnOutcome(withRetry, { state: "failed", reason: "error" });
    expect(out.retrying).toBeUndefined();
  });
});

describe("parsePythonStream", () => {
  it("parses valid JSON with all fields", () => {
    const raw = JSON.stringify({
      stdout: "hello",
      stderr: "world",
      error: "err",
      execution_time_ms: 100,
    });
    expect(parsePythonStream(raw)).toEqual({
      stdout: "hello",
      stderr: "world",
      error: "err",
      executionMs: 100,
    });
  });

  it("falls back to output if stdout is missing", () => {
    const raw = JSON.stringify({ output: "fallback" });
    expect(parsePythonStream(raw)).toEqual({
      stdout: "fallback",
    });
  });

  it("falls back to raw text for malformed JSON", () => {
    const raw = "{ invalid json";
    expect(parsePythonStream(raw)).toEqual({ stdout: raw });
  });

  it("handles missing optional fields", () => {
    const raw = JSON.stringify({ stdout: "hi" });
    expect(parsePythonStream(raw)).toEqual({
      stdout: "hi",
    });
  });

  it("parses image_files into imageFiles (inline figures, #213)", () => {
    const raw = JSON.stringify({
      stdout: "FIGURE_DONE\n",
      image_files: ["figures/fig-a.png", "figures/fig-b.png"],
    });
    expect(parsePythonStream(raw)).toEqual({
      stdout: "FIGURE_DONE\n",
      imageFiles: ["figures/fig-a.png", "figures/fig-b.png"],
    });
  });

  it("omits imageFiles when image_files is absent, empty, or non-array", () => {
    expect(parsePythonStream(JSON.stringify({ stdout: "x" })).imageFiles).toBeUndefined();
    expect(parsePythonStream(JSON.stringify({ stdout: "x", image_files: [] })).imageFiles).toBeUndefined();
    expect(parsePythonStream(JSON.stringify({ stdout: "x", image_files: "nope" })).imageFiles).toBeUndefined();
  });

  it("filters non-string entries out of image_files", () => {
    const raw = JSON.stringify({ stdout: "x", image_files: ["figures/ok.png", 123, "", null] });
    expect(parsePythonStream(raw).imageFiles).toEqual(["figures/ok.png"]);
  });
});

describe("approvalStatusFromOutcome", () => {
  it("keeps in-flight execution pending (null)", () => {
    expect(
      approvalStatusFromOutcome({
        status: "approved",
        executing: true,
        result_text: "Approved — executing…",
      }),
    ).toBeNull();
  });

  it("maps is_err true to failed, not approved", () => {
    expect(
      approvalStatusFromOutcome({
        status: "approved",
        is_err: true,
        result_text: "send failed: boom",
      }),
    ).toBe("failed");
  });

  it("maps is_err false to approved", () => {
    expect(approvalStatusFromOutcome({ status: "approved", is_err: false })).toBe("approved");
  });

  it("treats approved without is_err as execution_unknown", () => {
    expect(approvalStatusFromOutcome({ status: "approved", result_text: "ok" })).toBe(
      "execution_unknown",
    );
    expect(
      approvalStatusFromOutcome({ status: "approved", execution_unknown: true, result_text: "ok" }),
    ).toBe("execution_unknown");
  });

  it("passes rejected through", () => {
    expect(approvalStatusFromOutcome({ status: "rejected" })).toBe("rejected");
  });
});

describe("hydrateResolvedApproval", () => {
  it("hydrates an executing GET row as pending with executing=true", () => {
    const card = hydrateResolvedApproval({
      approval_id: "a1",
      tool: "bash",
      summary: { command: "ls" },
      status: "approved",
      result_text: "Approved — executing…",
      executing: true,
    });
    expect(card.status).toBe("pending");
    expect(card.executing).toBe(true);
    expect(card.id).toBe("a1");
  });

  it("hydrates a failed GET row as failed", () => {
    const card = hydrateResolvedApproval({
      approval_id: "a1",
      tool: "mcp_email_send_email",
      summary: {},
      status: "approved",
      result_text: "send failed: boom",
      is_err: true,
    });
    expect(card.status).toBe("failed");
  });
});

describe("historyToMessages: when a message was stored", () => {
  const at = 1_795_000_000;
  const entries: HistoryEntry[] = [
    { id: 1, role: "user", type: "text", content: { text: "what is the CPM?" }, created_at: at },
    { id: 2, role: "assistant", type: "reasoning", content: { text: "thinking" }, created_at: at + 40 },
    { id: 3, role: "assistant", type: "text", content: { text: "It is $4.20." }, created_at: at + 42 },
    { id: 4, role: "assistant", type: "turn_summary", content: {}, created_at: at + 42 },
    { id: 5, role: "user", type: "text", content: { text: "an old row" } },
  ];

  it("gives a user message the time it was sent and a reply the time it finished, in milliseconds", () => {
    const [question, reply, old] = historyToMessages(entries);
    expect(question.createdAt).toBe(at * 1000);
    expect(reply.role).toBe("assistant");
    expect(reply.createdAt).toBe((at + 42) * 1000);
    expect(old.createdAt).toBeUndefined();
  });

  it("keeps a reply's finish time when an approval is settled later", () => {
    const [, reply] = historyToMessages([
      { id: 1, role: "user", type: "text", content: { text: "send it" }, created_at: at },
      { id: 2, role: "assistant", type: "tool_call", content: { id: "c1", name: "send_email", input: "{}" }, created_at: at + 30 },
      { id: 3, role: "tool", type: "tool_result", content: { id: "c1", name: "send_email", text: "APPROVAL_REQUIRED" }, created_at: at + 30 },
      { id: 4, role: "assistant", type: "text", content: { text: "Ready to send." }, created_at: at + 30 },
      { id: 5, role: "assistant", type: "turn_summary", content: {}, created_at: at + 30 },
      // The click, three hours on: appended out-of-band with the call's id.
      { id: 6, role: "tool", type: "tool_result", content: { id: "c1", name: "send_email", text: "sent" }, created_at: at + 3 * 3600 },
    ]);
    expect(reply.role).toBe("assistant");
    expect(reply.createdAt).toBe((at + 30) * 1000);
    expect(reply.dbId).toBeGreaterThanOrEqual(5);
  });

  it("gives a steered message no time: its row is written when the turn ends", () => {
    const messages = historyToMessages([
      { id: 1, role: "user", type: "text", content: { text: "start" }, created_at: at },
      { id: 2, role: "user", type: "text", content: { text: "also check Q3", steered: true }, created_at: at + 600 },
      { id: 3, role: "assistant", type: "text", content: { text: "Done." }, created_at: at + 600 },
    ]);
    const steer = messages.find((m) => m.steered);
    expect(steer?.content).toBe("also check Q3");
    expect(steer?.createdAt).toBeUndefined();
  });

  it("leaves the time unset when the server sent none", () => {
    const bare = entries.map(({ created_at: _unused, ...e }) => e);
    for (const m of historyToMessages(bare)) expect(m.createdAt).toBeUndefined();
  });
});

// An approved chat_patrol card ran its action outside any turn, so the page
// re-reads the chat's schedules (ChatTranscript → onSchedulesChanged).
describe("approvalMayHaveChangedSchedules", () => {
  const card = (status: "pending" | "approved" | "rejected" | "failed" | "execution_unknown", extra = {}) => ({
    tool: "chat_patrol",
    status,
    ...extra,
  });

  it("is true for every approved outcome of a chat_patrol card", () => {
    expect(approvalMayHaveChangedSchedules(card("approved"))).toBe(true);
    // A cancel of every schedule that stopped partway, or an outcome the
    // server could not record, may still have changed them.
    expect(approvalMayHaveChangedSchedules(card("failed"))).toBe(true);
    expect(approvalMayHaveChangedSchedules(card("execution_unknown"))).toBe(true);
  });

  it("is false for a card that ran nothing, or has not finished", () => {
    // Declined, or timed out ("Approval timed out…" is a rejection).
    expect(approvalMayHaveChangedSchedules(card("rejected"))).toBe(false);
    expect(approvalMayHaveChangedSchedules(card("pending"))).toBe(false);
    expect(approvalMayHaveChangedSchedules(card("pending", { executing: true }))).toBe(false);
  });

  it("is false for any other tool's card", () => {
    for (const tool of ["schedule_task", "manage_tasks", "bash", "mcp_pages_deploy"]) {
      expect(approvalMayHaveChangedSchedules({ tool, status: "approved" })).toBe(false);
    }
  });
});

// Retry and Edit delete the chat's last user turn and post its text again as
// a turn from the person pressing the button. In a Multiplayer chat that turn
// may be a teammate's: re-sent, it would run as the viewer (their connections,
// memories and approval mode) under the viewer's name. A Multiplayer chat
// stamps every user turn with its sender, the owner's own included.
describe("isResendablePrompt", () => {
  const ME = "alice@example.com";
  const prompt = (over: Partial<Message> = {}): Message => ({
    id: 1,
    role: "user",
    content: "Pause the campaign",
    state: "done",
    ...over,
  });

  it("accepts the viewer's own prompt, with or without their email on it", () => {
    expect(isResendablePrompt(prompt(), ME)).toBe(true);
    expect(isResendablePrompt(prompt({ kind: "text" }), ME)).toBe(true);
    expect(isResendablePrompt(prompt({ senderEmail: ME }), ME)).toBe(true);
    expect(isResendablePrompt(prompt({ senderEmail: " Alice@Example.COM " }), ME)).toBe(true);
  });

  it("refuses a teammate's prompt", () => {
    expect(isResendablePrompt(prompt({ senderEmail: "bob@example.com" }), ME)).toBe(false);
    expect(isResendablePrompt(prompt({ senderEmail: "bob@example.com", steered: true }), ME)).toBe(false);
  });

  it("refuses a prompt someone sent when the viewer is not known", () => {
    expect(isResendablePrompt(prompt({ senderEmail: "bob@example.com" }), "")).toBe(false);
    expect(isResendablePrompt(prompt({ senderEmail: "bob@example.com" }), undefined)).toBe(false);
  });

  it("still refuses a turn fleet started, an administrator's message and a reply", () => {
    for (const kind of ["admin_message", "chat_patrol", "approval_resume"] as const) {
      expect(isResendablePrompt(prompt({ kind }), ME)).toBe(false);
    }
    expect(isResendablePrompt({ id: 2, role: "assistant", content: "Paused.", state: "done" }, ME)).toBe(false);
  });
});

// A steered message's Edit or Retry also replaces the rest of the turn it was
// steered into, so that turn must be the viewer's own prompt too: an
// administrator's message, a turn fleet started or a teammate's turn would
// lose its reply and be left unanswered ahead of an ordinary owner turn.
describe("isResendableAt", () => {
  const ME = "alice@example.com";
  const user = (id: number, over: Partial<Message> = {}): Message => ({
    id,
    role: "user",
    content: `prompt ${id}`,
    state: "done",
    ...over,
  });
  const reply = (id: number): Message => ({ id, role: "assistant", content: "ok", state: "done" });

  it("accepts the viewer's own prompt and a steer into the viewer's own turn", () => {
    const msgs = [user(1), reply(2), user(3), user(4, { steered: true })];
    expect(isResendableAt(msgs, 2, ME)).toBe(true);
    expect(isResendableAt(msgs, 3, ME)).toBe(true);
    // Two steers into one turn: the opening is the turn's first prompt.
    expect(isResendableAt([...msgs, user(5, { steered: true })], 4, ME)).toBe(true);
  });

  it.each([
    ["an administrator's message", { kind: "admin_message" }],
    ["a patrol run", { kind: "chat_patrol" }],
    ["an approval resume", { kind: "approval_resume" }],
    ["a teammate's turn", { senderEmail: "bob@example.com" }],
  ] as const)("refuses a steer into %s", (_what, over) => {
    const msgs = [user(1, over), user(2, { steered: true })];
    expect(isResendableAt(msgs, 1, ME)).toBe(false);
  });

  it("refuses a steer whose turn is not in the transcript, and what is not a prompt", () => {
    expect(isResendableAt([user(1, { steered: true })], 0, ME)).toBe(false);
    expect(isResendableAt([user(1), reply(2)], 1, ME)).toBe(false);
    expect(isResendableAt([user(1)], 5, ME)).toBe(false);
  });
});
