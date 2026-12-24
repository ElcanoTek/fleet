import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream } from "./useTurnStream";
import type { Message } from "./history";
import { closedStream, createTurnStreamHarness } from "./turnStreamTestHarness";

// Retry, Regenerate, "Retry with <model>" and Switch & retry all run
// retryLastUserMessage, and Edit runs resendUserMessage. Both delete the last
// turn (locally, and with /truncate?mode=edit_last&row=<its stored row> when
// the server stored it) and post its text to /api/chat as an ordinary turn
// from the chat's owner.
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
    const turn: Message[] = [{ id: 1, role: "user", content: "Summarize the report", state: "done", dbId: 1 }, reply];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: turn });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=1`, "/api/chat"]);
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
      { id: 1, role: "user", content: "Summarize the report", senderEmail: "Tester@Example.com", state: "done", dbId: 1 },
      reply,
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: mine });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=1`, "/api/chat"]);
  });
});

// submitPrompt refuses to send while the selected model is unavailable
// (modelError, e.g. a lockdown allow-list that no longer lists it) or before
// the viewer's email has loaded. Retry and Edit delete the last turn first,
// locally and with /truncate?mode=edit_last, so they check the same gate
// before deleting anything: a refused re-send would otherwise lose the turn,
// and the edit, for good.
describe("retrying or editing while the send gate is closed", () => {
  const mine: Message[] = [{ id: 1, role: "user", content: "Summarize the report", state: "done", dbId: 1 }, reply];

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

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=1`, "/api/chat"]);
  });

  it("still edits and re-sends the owner's prompt when the gate is open", async () => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: mine });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.resendUserMessage(1, "Summarize the report in French");
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=1`, "/api/chat"]);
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

// /truncate?mode=edit_last&row=<id> deletes the stored user turn whose user
// row is <id> (Message.dbId, stamped by history.persisted as soon as the
// server stores the prompt, even when its turn then fails). A prompt with no
// stored row (refused before acceptance, or its turn failed before it
// committed its input) sends no truncate at all: deleting "the latest user
// turn" by position removed the turn BEFORE it for good (F-110).
describe("which stored turn a re-send deletes", () => {
  const earlier: Message[] = [
    { id: 1, role: "user", content: "Summarize the report", state: "done", dbId: 11 },
    { id: 2, role: "assistant", content: "Done.", state: "done", dbId: 13 },
  ];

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

  async function refusedFollowUp(before: Message[] = earlier) {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: before });
    const calls = refuseChat();
    const hook = renderHook(() => useTurnStream(h.deps));
    await act(async () => {
      await hook.result.current.submitPrompt("Now in French");
    });
    const unsent = h.store.get(CONV)?.find((m) => m.role === "user" && m.content === "Now in French");
    // The F-110 precondition: the refused prompt is on screen, marked
    // unsent, after the earlier turn, which is untouched.
    expect(unsent?.notSent).toBe(true);
    expect(h.store.get(CONV)?.slice(0, before.length)).toEqual(before);
    calls.length = 0;
    return { h, calls, hook, unsent: unsent! };
  }

  it("Retry of a refused prompt deletes nothing on the server", async () => {
    const { h, calls, hook } = await refusedFollowUp();

    await act(async () => {
      await hook.result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual(["/api/chat"]);
    expect(h.store.get(CONV)?.slice(0, 2)).toEqual(earlier);
    expect(h.store.get(CONV)?.filter((m) => m.content === "Now in French")).toHaveLength(1);
  });

  it("Edit of a refused prompt deletes nothing on the server", async () => {
    const { h, calls, hook, unsent } = await refusedFollowUp();

    await act(async () => {
      await hook.result.current.resendUserMessage(unsent.id, "Now in German");
    });

    expect(resends(calls)).toEqual(["/api/chat"]);
    expect(h.store.get(CONV)?.slice(0, 2)).toEqual(earlier);
    const prompts = h.store.get(CONV)?.filter((m) => m.role === "user").map((m) => m.content);
    expect(prompts).toEqual(["Summarize the report", "Now in German"]);
  });

  // The turn before the refused prompt failed after the server stored its
  // prompt, so its reply has no stored row on screen. Retry of the refused
  // prompt must still delete nothing: nothing about it is stored.
  it("Retry of a refused prompt after a failed stored turn deletes nothing", async () => {
    const failedBefore: Message[] = [
      ...earlier,
      { id: 3, role: "user", content: "Check pacing", state: "done", dbId: 14 },
      { id: 4, role: "assistant", content: "", state: "done", failed: true },
    ];
    const { calls, hook } = await refusedFollowUp(failedBefore);

    await act(async () => {
      await hook.result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual(["/api/chat"]);
  });

  // A turn that stored its prompt and then failed sends no finished turn's
  // ids, but the server announces the prompt's row the moment it stores it
  // (history.persisted with the user entry alone). Retry deletes that turn by
  // it, so the prompt is not stored twice.
  it("Retry of a turn that failed after storing its prompt deletes that turn", async () => {
    const sse = (event: string, data: unknown) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
    const h = createTurnStreamHarness({ conversationId: CONV, initial: earlier });
    const calls: string[] = [];
    let chatPosts = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        calls.push(url);
        if (url === "/api/chat" && chatPosts++ === 0) {
          return new Response(
            closedStream([
              sse("turn.started", { turn_id: "turn-2" }),
              sse("history.persisted", { entries: [{ id: 14, role: "user" }] }),
              sse("turn.error", { message: "The model provider failed." }),
            ]),
            { status: 200, headers: { "Content-Type": "text/event-stream" } },
          );
        }
        if (url === "/api/chat") return new Response("boom", { status: 500 });
        if (url.includes("/truncate")) return new Response(null, { status: 204 });
        if (url.includes("/inflight")) return Response.json({ inflight: false });
        return new Response("{}", { status: 404 });
      }),
    );
    const { result } = renderHook(() => useTurnStream(h.deps));
    await act(async () => {
      await result.current.submitPrompt("Now in French");
    });
    expect(h.store.get(CONV)?.find((m) => m.content === "Now in French")?.dbId).toBe(14);
    calls.length = 0;

    await act(async () => {
      await result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=14`, "/api/chat"]);
  });

  // The prompt's own flags do not decide it, its stored row does: a stored
  // prompt still marked notSent (a recovered turn) is deleted by its row, and
  // an unstored one not marked notSent (a turn that failed before committing
  // its input) sends no truncate.
  it.each([
    ["a stored prompt still marked unsent", { dbId: 20, notSent: true }, [`/api/conversations/${CONV}/truncate?mode=edit_last&row=20`, "/api/chat"]],
    ["an unstored prompt not marked unsent", {}, ["/api/chat"]],
  ] as const)("Retry and Edit of %s", async (_why, flags, want) => {
    const turn: Message[] = [
      ...earlier,
      { id: 3, role: "user", content: "Now in French", state: "done", ...flags },
      { id: 4, role: "assistant", content: "", state: "done", failed: true },
    ];
    for (const run of [
      (r: ReturnType<typeof useTurnStream>) => r.retryLastUserMessage(),
      (r: ReturnType<typeof useTurnStream>) => r.resendUserMessage(3, "Now in German"),
    ]) {
      const h = createTurnStreamHarness({ conversationId: CONV, initial: turn });
      const calls = recordFetches();
      const { result } = renderHook(() => useTurnStream(h.deps));

      await act(async () => {
        await run(result.current);
      });

      expect(resends(calls)).toEqual(want);
    }
  });
});

// A message steered into a running turn is part of that turn. Its re-send
// becomes a turn of its own after the turn's opening prompt: the opening
// prompt stays and the rest of its turn goes, on screen and on the server
// (&after=<opening row>), whichever way the turn is laid out and whether or
// not the steered row's own id ever arrived (a turn stopped or failed after
// the steer sends none).
describe("retrying or editing a steered message", () => {
  const earlier: Message[] = [
    { id: 1, role: "user", content: "Summarize the report", state: "done", dbId: 11 },
    { id: 2, role: "assistant", content: "Done.", state: "done", dbId: 13 },
  ];
  const opening: Message = { id: 3, role: "user", content: "Check pacing", state: "done", dbId: 14 };
  const afterOpening = `/api/conversations/${CONV}/truncate?mode=edit_last&after=14`;

  const layouts = [
    // Live: the steered bubble sits above the turn's one reply, which failed
    // after the steer, so neither carries a stored id.
    [
      "live, the steered row's id never sent",
      [
        ...earlier,
        opening,
        { id: 4, role: "user", content: "also check budget", steered: true, state: "done" },
        { id: 5, role: "assistant", content: "", state: "done", failed: true },
      ],
    ],
    // Reloaded: the reply's parts sit either side of the steered message.
    [
      "reloaded, the reply split around it",
      [
        ...earlier,
        opening,
        { id: 4, role: "assistant", content: "Ran a tool.", state: "done", dbId: 15 },
        { id: 5, role: "user", content: "also check budget", steered: true, state: "done", dbId: 16 },
        { id: 6, role: "assistant", content: "Budget is fine.", state: "done", dbId: 18 },
      ],
    ],
  ] as const;

  it.each(layouts)("Retry keeps the opening prompt and re-sends the steered text (%s)", async (_how, turn) => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: [...turn] });
    const calls = recordFetches();
    const bodies: string[] = [];
    const fetchMock = vi.mocked(globalThis.fetch);
    const base = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation(async (input, init) => {
      if (String(input) === "/api/chat") bodies.push(String(init?.body));
      return base(input, init);
    });
    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.retryLastUserMessage();
    });

    expect(resends(calls)).toEqual([afterOpening, "/api/chat"]);
    expect(JSON.parse(bodies[0]).message).toBe("also check budget");
    const users = h.store.get(CONV)?.filter((m) => m.role === "user").map((m) => m.content);
    expect(users).toEqual(["Summarize the report", "Check pacing", "also check budget"]);
    // Nothing of the steered turn's reply is left on screen: the server
    // deletes it too.
    expect(h.store.get(CONV)?.some((m) => m.content === "Ran a tool." || m.content === "Budget is fine.")).toBe(false);
  });

  it.each(layouts)("Edit does the same with the edited text (%s)", async (_how, turn) => {
    const h = createTurnStreamHarness({ conversationId: CONV, initial: [...turn] });
    const calls = recordFetches();
    const { result } = renderHook(() => useTurnStream(h.deps));
    const steeredId = turn.find((m) => "steered" in m && m.steered)!.id;

    await act(async () => {
      await result.current.resendUserMessage(steeredId, "also check spend");
    });

    expect(resends(calls)).toEqual([afterOpening, "/api/chat"]);
    const users = h.store.get(CONV)?.filter((m) => m.role === "user").map((m) => m.content);
    expect(users).toEqual(["Summarize the report", "Check pacing", "also check spend"]);
  });
});

// A steer into a turn that is not the owner's prompt (an administrator's
// message, a patrol run, an approval resume) is not re-sent: its re-send would
// delete that turn's reply and leave its prompt unanswered ahead of an
// ordinary owner turn, without the limits its kind carries.
describe("retrying a steer into a turn that is not the owner's", () => {
  it.each(["admin_message", "chat_patrol", "approval_resume"] as const)(
    "leaves a %s turn and the steer in place and sends nothing",
    async (kind) => {
      const turn: Message[] = [
        { id: 1, role: "user", kind, content: "Publish the log.", state: "done", dbId: 14 },
        { id: 2, role: "user", content: "also attach the CSV", steered: true, state: "done", dbId: 16 },
        { id: 3, role: "assistant", content: "Published.", state: "done", dbId: 18 },
      ];
      const h = createTurnStreamHarness({ conversationId: CONV, initial: turn });
      const calls = recordFetches();
      const { result } = renderHook(() => useTurnStream(h.deps));

      await act(async () => {
        await result.current.retryLastUserMessage();
      });
      await act(async () => {
        await result.current.resendUserMessage(2, "also attach the PDF");
      });

      expect(resends(calls)).toEqual([]);
      expect(h.store.get(CONV)).toEqual(turn);
    },
  );
});
