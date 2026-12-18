import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream } from "./useTurnStream";
import { hydrateResolvedApproval, type Message } from "./history";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// A call fleet recorded as run without asking (a notify-mode record, or
// Autonomous mode's receipt) that was then refused before it ran: the live
// card and the reloaded one stop saying it ran (tool.action_record_refused,
// the resolved row's is_err and not_run).

const CONV = "conv-record-refused";
const NOT_RUN = "Not run: the run ended before this call started, so it did nothing.";

function sse(frames: Array<{ event: string; data: unknown }>): string {
  return frames
    .map((f, i) => `id: ${i + 1}\nevent: ${f.event}\ndata: ${JSON.stringify(f.data)}\n\n`)
    .join("");
}

async function replay(frames: Array<{ event: string; data: unknown }>): Promise<Message> {
  const h = createTurnStreamHarness({
    conversationId: CONV,
    overrides: { loadConversation: async () => {} },
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/api/chat") {
        return new Response(closedStream([sse(frames)]), {
          status: 200,
          headers: { "content-type": "text/event-stream", "X-Fleet-Conversation-Id": CONV },
        });
      }
      if (url.includes("/queue")) return Response.json({ items: [] });
      if (url.includes("/inflight")) return Response.json({ inflight: false });
      return Response.json({});
    }),
  );
  const { result } = renderHook(() => useTurnStream(h.deps));
  await act(async () => {
    await result.current.submitPrompt("deploy the page");
  });
  const assistant = (h.store.get(CONV) ?? []).findLast((m) => m.role === "assistant");
  if (!assistant) throw new Error("no assistant message");
  return assistant;
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const recorded = {
  event: "tool.action_recorded",
  data: {
    approval_id: "ap-1",
    tool: "mcp_pages_deploy_page",
    summary: { tool: "mcp_pages_deploy_page" },
    result_text: "Ran without asking: Autonomous mode is on for this chat.",
  },
};

describe("a recorded call refused before it ran", () => {
  it("turns the live record into a not-run card when the turn ended first", async () => {
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{}" } },
      recorded,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: NOT_RUN, is_err: true, not_run: true } },
      {
        event: "tool.action_record_refused",
        data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: NOT_RUN, is_err: true, not_run: true },
      },
      { event: "turn.cancelled", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "failed", recorded: false, notRun: true, resultText: NOT_RUN });
  });

  it("turns the live record into a failed card when its arguments were refused", async () => {
    const refusal = "invalid arguments: unexpected end of JSON input";
    const m = await replay([
      { event: "tool.call", data: { id: "c1", name: "mcp_pages_deploy_page", input: "{" } },
      recorded,
      { event: "tool.result", data: { id: "c1", name: "mcp_pages_deploy_page", text: refusal, is_err: true } },
      {
        event: "tool.action_record_refused",
        data: { approval_id: "ap-1", tool: "mcp_pages_deploy_page", result_text: refusal, is_err: true },
      },
      { event: "turn.completed", data: { model: "vendor/one" } },
    ]);
    const card = m.approvals?.find((a) => a.id === "ap-1");
    expect(card).toMatchObject({ status: "failed", recorded: false, resultText: refusal });
    expect(card?.notRun).toBeUndefined();
  });

  it("reloads the refused record as not run, or as failed", () => {
    const notRun = hydrateResolvedApproval({
      approval_id: "ap-1",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: NOT_RUN,
      is_err: true,
      not_run: true,
      recorded: false,
    });
    expect(notRun).toMatchObject({ status: "failed", notRun: true, recorded: false });
    // A row from a server without the flag: the not-run text still says so.
    const byText = hydrateResolvedApproval({
      approval_id: "ap-2",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: NOT_RUN,
      is_err: true,
    });
    expect(byText.notRun).toBe(true);
    const failed = hydrateResolvedApproval({
      approval_id: "ap-3",
      tool: "mcp_pages_deploy_page",
      summary: {},
      status: "approved",
      result_text: "invalid arguments: unexpected end of JSON input",
      is_err: true,
    });
    expect(failed.status).toBe("failed");
    expect(failed.notRun).toBeUndefined();
  });
});
