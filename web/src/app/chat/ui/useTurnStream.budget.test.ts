import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream, type QueuedInput } from "./useTurnStream";
import type { Message } from "./history";
import { createTurnStreamHarness } from "./turnStreamTestHarness";

// docs/BUDGETS.md: a send the server refuses because of the sender's budget
// (402, or 503 when it could not be read) leaves the transcript as it was and
// the text in the composer, with the reason as a notice.

const CONV = "conv-1";
const REACHED = { code: "budget_reached", error: "x", person: "a@x.com", window: "day", opens_at: 1_900_000_000 };
const NOTICE = { kind: "reached", person: "a@x.com", opensAt: 1_900_000_000 };
const turn: Message[] = [
  { id: 1, role: "user", content: "Summarize the report", state: "done", dbId: 1 },
  { id: 2, role: "assistant", content: "Done.", state: "done" },
];

afterEach(() => vi.unstubAllGlobals());

const refuse = (body: unknown = REACHED, status = 402) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

function setup(answer: (url: string) => Response, over: { busy?: boolean } = {}) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return answer(String(input));
    }),
  );
  const restored: [string, string][] = [];
  const h = createTurnStreamHarness({
    conversationId: CONV,
    initial: turn,
    overrides: {
      restorePromptForKey: (key: string, text: string) => void restored.push([key, text]),
      ...(over.busy ? { isStreaming: true, streamingConvsRef: { current: new Set([CONV]) } } : {}),
    },
  });
  const view = renderHook(() => useTurnStream(h.deps));
  return { ...view, h, calls, restored };
}

const chatOnly = (res: () => Response) => (url: string) =>
  url === "/api/chat" ? res() : new Response("{}", { status: 404 });

describe("a send refused by the sender's budget", () => {
  it.each([
    ["reached", () => refuse(), NOTICE],
    ["unreadable", () => refuse({ code: "budget_unavailable", error: "x" }, 503), { kind: "unavailable" }],
  ] as const)("%s: gives the text back, adds no turn, and says why", async (_name, res, notice) => {
    const { result, h, restored } = setup(chatOnly(res));
    await act(async () => {
      await result.current.submitPrompt("Raise the floor");
    });
    expect(restored).toEqual([[CONV, "Raise the floor"]]);
    expect(h.store.get(CONV)).toEqual(turn);
    expect(result.current.budgetNotices.get(CONV)).toEqual(notice);
    expect(h.streaming.size).toBe(0);
  });

  it("is given back too when it was to be queued behind a running turn", async () => {
    const { result, h, restored } = setup(chatOnly(() => refuse()), { busy: true });
    await act(async () => {
      await result.current.submitPrompt("Raise the floor");
    });
    expect(restored).toEqual([[CONV, "Raise the floor"]]);
    expect(h.store.get(CONV)).toEqual(turn);
    expect(result.current.budgetNotices.get(CONV)).toEqual(NOTICE);
  });

  it("another 402 or 503 is an ordinary error, not a budget notice", async () => {
    const { result } = setup(chatOnly(() => new Response("payment required", { status: 402 })));
    await act(async () => {
      await result.current.submitPrompt("Raise the floor");
    });
    expect(result.current.budgetNotices.size).toBe(0);
  });
});

describe("Edit and Retry at the limit", () => {
  it("Edit keeps the turn and puts the new text in the composer", async () => {
    const { result, h, calls, restored } = setup(() => refuse());
    await act(async () => {
      await result.current.resendUserMessage(1, "Summarize it in one line");
    });
    expect(calls).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=1`]);
    expect(h.store.get(CONV)).toEqual(turn);
    expect(restored).toEqual([[CONV, "Summarize it in one line"]]);
    expect(result.current.budgetNotices.get(CONV)).toEqual(NOTICE);
  });

  it("Retry keeps the turn and its answer", async () => {
    const { result, h, calls, restored } = setup(() => refuse());
    await act(async () => {
      await result.current.retryLastUserMessage();
    });
    expect(calls).toHaveLength(1);
    expect(h.store.get(CONV)).toEqual(turn);
    expect(restored).toEqual([]);
    expect(result.current.budgetNotices.get(CONV)).toEqual(NOTICE);
  });
});

describe("held rows", () => {
  const held: QueuedInput = {
    id: "q1", client_input_id: "c1", mode: "queued", state: "queued", position: 1,
    message_preview: "later", has_attachments: false, budget_held_until: 1_900_000_000,
  };
  it("Send now at the limit leaves the row and says why; dismissing takes the notice away", async () => {
    const { result } = setup((url) => (url.endsWith("/send-now") ? refuse() : new Response(JSON.stringify({ items: [held] }), { status: 200 })));
    let answer: unknown = "unset";
    await act(async () => {
      answer = await result.current.sendNowQueuedInput(CONV, "q1");
    });
    expect(answer).toBeUndefined();
    expect(result.current.budgetNotices.get(CONV)).toEqual(NOTICE);
    act(() => result.current.dismissBudgetNotice(CONV));
    expect(result.current.budgetNotices.size).toBe(0);
  });

  it("following the queue ends when a budget holds all of it", async () => {
    const { result, calls } = setup(() => new Response(JSON.stringify({ items: [held] }), { status: 200 }));
    await act(async () => {
      await result.current.followQueueDrain(CONV);
    });
    expect(calls.length).toBeLessThanOrEqual(3);
    expect(calls.every((u) => u.includes("/queue") || u.includes("/conversations/"))).toBe(true);
  });
});
