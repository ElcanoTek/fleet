import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import {
  RUNNING_REPLIES_DEADLINE_MS,
  fetchRunningReplies,
  isReplying,
  participantReplyStopsText,
  participantReplying,
  useRunningReplies,
} from "./runningReplies";

// The confirmations of the actions that stop a reply ask the server which of
// the owner's chats are replying (GET /conversations/inflight) when they open
// (QA #2102): a delete names a reply this page is not following, and
// archiving, stopping sharing and a move name the Multiplayer participant
// whose reply stops. One read answers a selection of any size; it is bounded
// by a deadline, and the server's answer wins over what this page follows.

const locale = vi.hoisted(() => ({ current: "en" as "en" | "es" | "pt" }));
vi.mock("@/app/lib/i18n", async (original) => {
  const i18n = await original<typeof import("@/app/lib/i18n")>();
  return {
    ...i18n,
    t: (source: string, values?: readonly unknown[]) => i18n.translate(locale.current, source, values),
  };
});

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

beforeEach(() => {
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  locale.current = "en";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("fetchRunningReplies", () => {
  it("reads the caller's chats with a reply running, and whose turn each is, in one request", async () => {
    const fetchMock = vi.fn(async () =>
      json({ conversations: [{ id: "c1", started_by: " ana@example.com " }, { id: "c2" }] }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const running = await fetchRunningReplies();
    expect(running && [...running]).toEqual([
      ["c1", "ana@example.com"],
      ["c2", ""],
    ]);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledWith("/api/conversations/inflight", expect.objectContaining({ cache: "no-store" }));
  });

  it("reads an empty list as nothing replying", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ conversations: [] })));
    const running = await fetchRunningReplies();
    expect(running?.size).toBe(0);
  });

  it("has no answer for a refusal, a malformed body or a network error", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({}, 404)));
    await expect(fetchRunningReplies()).resolves.toBeNull();
    vi.stubGlobal("fetch", vi.fn(async () => json({ inflight: true })));
    await expect(fetchRunningReplies()).resolves.toBeNull();
    vi.stubGlobal("fetch", vi.fn(async () => json({ conversations: [{ started_by: "ana@example.com" }] })));
    await expect(fetchRunningReplies()).resolves.toBeNull();
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("offline"); }));
    await expect(fetchRunningReplies()).resolves.toBeNull();
  });
});

describe("useRunningReplies", () => {
  it("asks once when a confirmation opens, and is settled with the answer", async () => {
    const fetchMock = vi.fn(async () => json({ conversations: [{ id: "c1", started_by: "ana@example.com" }] }));
    vi.stubGlobal("fetch", fetchMock);
    const { result } = renderHook(() => useRunningReplies(true));
    expect(result.current).toEqual({ running: null, settled: false });
    await waitFor(() => expect(result.current.settled).toBe(true));
    expect(result.current.running?.get("c1")).toBe("ana@example.com");
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("stops waiting at the deadline, with no answer", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) =>
      // A read that never answers on its own: only the deadline ends it.
      new Promise<Response>((_, reject) => {
        init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
      }),
    ));
    const { result } = renderHook(() => useRunningReplies(true));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(RUNNING_REPLIES_DEADLINE_MS - 1);
    });
    expect(result.current.settled).toBe(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(result.current).toEqual({ running: null, settled: true });
  });

  it("asks again when a confirmation opens again, and does not show the earlier answer meanwhile", async () => {
    let replying = true;
    const fetchMock = vi.fn(async () => json({ conversations: replying ? [{ id: "c1" }] : [] }));
    vi.stubGlobal("fetch", fetchMock);
    const { result, rerender } = renderHook(({ open }) => useRunningReplies(open), {
      initialProps: { open: true },
    });
    await waitFor(() => expect(result.current.running?.has("c1")).toBe(true));
    rerender({ open: false });
    replying = false;
    rerender({ open: true });
    expect(result.current).toEqual({ running: null, settled: false });
    await waitFor(() => expect(result.current.settled).toBe(true));
    expect(result.current.running?.has("c1")).toBe(false);
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("asks nothing while closed and is settled at once", () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    const { result } = renderHook(() => useRunningReplies(false));
    expect(result.current).toEqual({ running: null, settled: true });
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("isReplying", () => {
  const following = new Set(["followed"]);

  it("takes the server's answer over what this page follows, both ways", () => {
    const running = new Map([["remote", ""]]);
    expect(isReplying("followed", running, following)).toBe(false);
    expect(isReplying("remote", running, following)).toBe(true);
  });

  it("falls back to what this page follows when the server gave no answer", () => {
    expect(isReplying("followed", null, following)).toBe(true);
    expect(isReplying("remote", null, following)).toBe(false);
  });
});

describe("the participant's line", () => {
  const running = new Map([
    ["mp", "Ana@Example.com"],
    ["own", "owner@example.com"],
    ["hook", ""],
  ]);

  it("names a participant's reply, never the owner's own or a turn with no sender", () => {
    expect(participantReplying(running, "mp", "owner@example.com")).toBe("Ana@Example.com");
    expect(participantReplying(running, "own", "OWNER@example.com")).toBe("");
    expect(participantReplying(running, "hook", "owner@example.com")).toBe("");
    expect(participantReplying(running, "idle", "owner@example.com")).toBe("");
    expect(participantReplying(null, "mp", "owner@example.com")).toBe("");
    // Without the owner's address it cannot tell, so it names nobody.
    expect(participantReplying(running, "mp", "")).toBe("");
  });

  it("say whose reply stops when they lose access", () => {
    expect(participantReplyStopsText("ana@example.com")).toBe(
      "This chat is still replying to ana@example.com, and that reply stops when they lose access.",
    );
    expect(participantReplyStopsText("")).toBe("");
    locale.current = "es";
    expect(participantReplyStopsText("ana@example.com")).toBe(
      "Este chat aún está respondiendo a ana@example.com; esa respuesta se detiene cuando esa persona pierda el acceso.",
    );
    locale.current = "pt";
    expect(participantReplyStopsText("ana@example.com")).toBe(
      "Este chat ainda está a responder a ana@example.com; essa resposta é interrompida quando essa pessoa perder o acesso.",
    );
  });
});
