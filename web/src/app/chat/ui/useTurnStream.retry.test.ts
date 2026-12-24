import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream } from "./useTurnStream";
import type { Message } from "./history";
import { createTurnStreamHarness } from "./turnStreamTestHarness";

// Retry, Regenerate, "Retry with <model>" and Switch & retry all run
// retryLastUserMessage, and Edit runs resendUserMessage. Both delete the last
// turn (locally, and with /truncate?mode=edit_last when the server stored it)
// and post its text to /api/chat as an ordinary turn from the chat's owner.
//
// A turn fleet started itself (an approval resume, an in-chat patrol) or a
// message an administrator sent (ADR-0115) is not the owner's prompt. Re-sent
// that way it would come back as the owner's own bubble holding fleet's
// wrapper text, the administrator's provenance would be deleted with the row,
// and the turn would run without the limits the server keys on its kind (an
// admin message always runs in Manual approval mode). So both refuse those
// turns before anything is deleted.

const CONV = "conv-1";

afterEach(() => {
  vi.unstubAllGlobals();
});

const reply: Message = { id: 2, role: "assistant", content: "Done.", state: "done" };

// Records every request; /api/chat answers 500 so a re-send that does go out
// ends without a stream to follow.
function recordFetches(): string[] {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      if (url === "/api/chat") return new Response("boom", { status: 500 });
      if (url.includes("/truncate")) return new Response(null, { status: 204 });
      return new Response("{}", { status: 404 });
    }),
  );
  return calls;
}

const resends = (calls: string[]) =>
  calls.filter((url) => url.includes("/truncate") || url === "/api/chat");

describe("retrying a turn that is not the owner's prompt", () => {
  it.each([
    ["admin_message", "[Message from an administrator: robbie@ops]\nPublish the log."],
    ["chat_patrol", "[Scheduled patrol: Pacing (run #3)]\ncheck pacing"],
    ["approval_resume", "The approval card was settled. Continue."],
  ] as const)("leaves a %s turn and its reply in place and sends nothing", async (kind, content) => {
    const turn: Message[] = [{ id: 1, role: "user", kind, content, state: "done" }, reply];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: turn });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage();
    });
    await act(async () => {
      await result.current.retryLastUserMessage({ model: "advanced/model" });
    });
    await act(async () => {
      await result.current.regenerateLastAssistant();
    });

    expect(resends(calls)).toEqual([]);
    expect(h.store.get(CONV)).toEqual(turn);
  });

  it("does not edit and re-send an administrator's message", async () => {
    const turn: Message[] = [
      { id: 1, role: "user", kind: "admin_message", content: "[Message from an administrator: robbie@ops]\nPublish the log.", state: "done" },
      reply,
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: turn });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.resendUserMessage(1, "Publish the log now.");
    });

    expect(resends(calls)).toEqual([]);
    expect(h.store.get(CONV)).toEqual(turn);
  });

  it("still retries the owner's own prompt", async () => {
    const turn: Message[] = [{ id: 1, role: "user", content: "Summarize the report", state: "done" }, reply];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: turn });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last`, "/api/chat"]);
  });
});

// In a Multiplayer chat the last user turn may be a teammate's. The owner's
// Retry or Edit would delete it and post its words as the owner's own turn,
// which the server then runs as the owner: the owner's connections, memories,
// session pre-approvals and approval mode (a teammate's turn always asks), and
// the owner's name on the bubble. A Multiplayer chat stamps every user turn
// with its sender, the owner's own included (the harness's viewer is
// tester@example.com).
describe("retrying a teammate's turn in a Multiplayer chat", () => {
  const theirs: Message[] = [
    { id: 1, role: "user", content: "Raise the budget to $50k", senderEmail: "bob@example.com", state: "done" },
    reply,
  ];

  it("leaves the teammate's turn and its reply in place and sends nothing", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: theirs });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage();
    });
    await act(async () => {
      await result.current.retryLastUserMessage({ model: "advanced/model" });
    });
    await act(async () => {
      await result.current.regenerateLastAssistant();
    });

    expect(resends(calls)).toEqual([]);
    expect(h.store.get(CONV)).toEqual(theirs);
  });

  it("does not edit and re-send the teammate's message", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: theirs });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.resendUserMessage(1, "Raise the budget to $500k");
    });

    expect(resends(calls)).toEqual([]);
    expect(h.store.get(CONV)).toEqual(theirs);
  });

  it("still retries the owner's own message, which carries their email", async () => {
    const mine: Message[] = [
      { id: 1, role: "user", content: "Summarize the report", senderEmail: "Tester@Example.com", state: "done" },
      reply,
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: mine });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last`, "/api/chat"]);
  });
});

// submitPrompt refuses to send while the selected model is unavailable
// (modelError, e.g. a lockdown allow-list that no longer lists it) or before
// the viewer's email has loaded. Retry and Edit delete the last turn first,
// locally and with /truncate?mode=edit_last, so they check the same gate
// before deleting anything: a refused re-send would otherwise lose the turn,
// and the edit, for good.
describe("retrying or editing while the send gate is closed", () => {
  const mine: Message[] = [{ id: 1, role: "user", content: "Summarize the report", state: "done" }, reply];

  const closedGates = [
    ["the selected model is unavailable", { modelError: { message: "This model is not allowed.", modelsUrl: "/settings" } }],
    ["the viewer's email has not loaded", { userEmail: "" }],
  ] as const;
  const actions = [
    ["Edit", (r: ReturnType<typeof useTurnStream>) => r.resendUserMessage(1, "Summarize the report in French")],
    ["Retry", (r: ReturnType<typeof useTurnStream>) => r.retryLastUserMessage()],
    ["Regenerate", (r: ReturnType<typeof useTurnStream>) => r.regenerateLastAssistant()],
  ] as const;

  it.each(actions.flatMap(([name, run]) => closedGates.map(([why, overrides]) => [name, why, run, overrides] as const)))(
    "%s keeps the last turn and sends nothing when %s",
    async (_name, _why, run, overrides) => {
      const h = createTurnStreamHarness({ conversationId: CONV, initial: mine, overrides });
      const calls = recordFetches();
      const { result } = renderHook(() => useTurnStream(h.deps));

      await act(async () => {
        await run(result.current);
      });

      expect(resends(calls)).toEqual([]);
      expect(h.store.get(CONV)).toEqual(mine);
    },
  );

  it("still retries on an explicitly named model while the selected one is unavailable", async () => {
    const h = createTurnStreamHarness({
      conversationId: CONV,
      initial: mine,
      overrides: { modelError: { message: "This model is not allowed.", modelsUrl: "/settings" } },
    });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage({ model: "advanced/model" });
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last`, "/api/chat"]);
  });

  it("still edits and re-sends the owner's prompt when the gate is open", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: mine });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.resendUserMessage(1, "Summarize the report in French");
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last`, "/api/chat"]);
  });
});

// Edit deletes with /truncate?mode=edit_last, which the server applies to the
// conversation's LAST user turn. An editor held open on an older prompt (the
// send was refused, then a patrol, an approval resume or a teammate added a
// turn) must not re-send it: locally it would drop that prompt and everything
// after it, while the server deleted only the newest turn, so the newer turn
// and its reply would be gone from Postgres while the screen still disagreed.
describe("editing a prompt that is no longer the last one", () => {
  it("sends nothing and leaves the newer turn in place", async () => {
    const turns: Message[] = [
      { id: 1, role: "user", content: "Summarize the report", state: "done" },
      reply,
      { id: 3, role: "user", content: "Now in French", state: "done" },
      { id: 4, role: "assistant", content: "Voici le résumé.", state: "done" },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: turns });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.resendUserMessage(1, "Summarize the report in German");
    });

    expect(resends(calls)).toEqual([]);
    expect(h.store.get(CONV)).toEqual(turns);
  });
});

// A follow-up the server refused before taking it (a 429 rate limit, a spend
// limit, a payload too large) is never written to the conversation: its
// bubble reads "not sent" (notSent) and its slot "Turn failed.", and both
// still offer Retry and Edit. /truncate?mode=edit_last deletes the
// conversation's LAST STORED user turn, which for an unsent prompt is the
// previous, completed one. So a re-send of an unsent prompt only replaces it
// on screen and posts it again: asking the server to truncate would delete
// that earlier turn and its reply from Postgres for good.
describe("retrying or editing a prompt the server refused", () => {
  const earlier: Message[] = [{ id: 1, role: "user", content: "Summarize the report", state: "done" }, reply];

  // /api/chat refuses every post with 429; the conversation has no turn in
  // flight, so the client settles the follow-up as failed and unsent.
  function refuseChat(): string[] {
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        calls.push(url);
        if (url === "/api/chat") {
          return new Response(JSON.stringify({ error: "rate limited" }), {
            status: 429,
            headers: { "Content-Type": "application/json" },
          });
        }
        if (url.includes("/truncate")) return new Response(null, { status: 204 });
        if (url.includes("/inflight")) {
          return new Response(JSON.stringify({ inflight: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        return new Response("{}", { status: 404 });
      }),
    );
    return calls;
  }

  async function refusedFollowUp() {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: earlier });
    const calls = refuseChat();
    const hook = renderHook(() => useTurnStream(h.deps));
    await act(async () => {
      await hook.result.current.submitPrompt("Now in French");
    });
    const unsent = h.store.get(CONV)?.find((m) => m.role === "user" && m.content === "Now in French");
    // The precondition the bug needs: the refused prompt is on screen,
    // marked unsent, after the earlier turn, which is untouched.
    expect(unsent?.notSent).toBe(true);
    expect(h.store.get(CONV)?.slice(0, 2)).toEqual(earlier);
    calls.length = 0;
    return { h, calls, hook, unsent: unsent! };
  }

  it("Retry re-sends the refused prompt without deleting the earlier turn", async () => {
    const { h, calls, hook } = await refusedFollowUp();

    await act(async () => {
      await hook.result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual(["/api/chat"]);
    expect(h.store.get(CONV)?.slice(0, 2)).toEqual(earlier);
    expect(h.store.get(CONV)?.filter((m) => m.content === "Now in French")).toHaveLength(1);
  });

  it("Edit re-sends the edited prompt without deleting the earlier turn", async () => {
    const { h, calls, hook, unsent } = await refusedFollowUp();

    await act(async () => {
      await hook.result.current.resendUserMessage(unsent.id, "Now in German");
    });

    expect(resends(calls)).toEqual(["/api/chat"]);
    expect(h.store.get(CONV)?.slice(0, 2)).toEqual(earlier);
    const prompts = h.store.get(CONV)?.filter((m) => m.role === "user").map((m) => m.content);
    expect(prompts).toEqual(["Summarize the report", "Now in German"]);
  });
});
