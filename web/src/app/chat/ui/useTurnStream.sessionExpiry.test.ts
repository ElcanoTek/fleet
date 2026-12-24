import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  __resetSessionExpiryForTests,
  isSessionExpired,
} from "@/app/shared/sessionExpiry";
import type { Message } from "./history";
import { createTurnStreamHarness } from "./turnStreamTestHarness";
import { useTurnStream } from "./useTurnStream";
import type { PendingAttachment } from "./ChatChips";

const CONV = "conv-1";

function unauthorized() {
  return new Response(JSON.stringify({ error: "Unauthorized" }), {
    status: 401,
    headers: { "Content-Type": "application/json" },
  });
}

describe("useTurnStream session expiry (401)", () => {
  beforeEach(() => {
    __resetSessionExpiryForTests();
  });

  afterEach(() => {
    __resetSessionExpiryForTests();
    vi.unstubAllGlobals();
  });

  it("preserves draft text, preserves pending attachments, rolls back optimistic bubbles, and notifies expiry on POST /api/chat 401", async () => {
    const prompts = new Map<string, string>([[CONV, "Check Q4 pacing"]]);
    const attachmentErrors = new Map<string, string | null>();
    const existing: Message[] = [
      { id: 1, role: "user", content: "Earlier prompt", state: "done" },
      { id: 2, role: "assistant", content: "Earlier answer", state: "done" },
    ];
    const h = createTurnStreamHarness({
      conversationId: CONV,
      initial: existing,
      overrides: {
        setPromptForKey: (k, v) => {
          prompts.set(k, v);
        },
        setAttachmentErrorForKey: (k, err) => {
          attachmentErrors.set(k, err);
        },
      },
    });

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        if (String(input) === "/api/chat") return unauthorized();
        return new Response("{}", { status: 200 });
      }),
    );

    const { result } = renderHook(() => useTurnStream(h.deps));

    let ok = true;
    await act(async () => {
      ok = await result.current.submitPrompt("Check Q4 pacing");
    });

    expect(ok).toBe(false);
    expect(isSessionExpired()).toBe(true);
    // Draft text restored in composer.
    expect(prompts.get(CONV)).toBe("Check Q4 pacing");
    // Optimistic user/assistant bubbles rolled back — no cryptic "Unauthorized" failure bubble.
    expect(h.store.get(CONV)).toEqual(existing);
    expect(h.streaming.has(CONV)).toBe(false);
  });

  it("preserves draft text and attachments with no raw error banner when attachment reuse returns 401", async () => {
    const file = new File(["spreadsheet-bytes"], "pacing.xlsx", {
      type: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
    });
    const initialAttachment: PendingAttachment = {
      clientId: "att-1",
      file,
      name: "pacing.xlsx",
      size: file.size,
      mime: file.type,
      status: "pending",
    };
    const prompts = new Map<string, string>([[CONV, "Analyze this sheet"]]);
    const attachments = new Map<string, PendingAttachment[]>([[CONV, [initialAttachment]]]);
    const attachmentErrors = new Map<string, string | null>([[CONV, "stale error"]]);

    const h = createTurnStreamHarness({
      conversationId: CONV,
      initial: [],
      overrides: {
        setPromptForKey: (k, v) => {
          prompts.set(k, v);
        },
        getPendingAttachmentsForKey: (k) => attachments.get(k) ?? [],
        setPendingAttachmentsForKey: (k, v) => {
          attachments.set(k, v);
        },
        setAttachmentErrorForKey: (k, err) => {
          attachmentErrors.set(k, err);
        },
      },
    });

    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) === "/api/attachments/reuse") return unauthorized();
      return new Response("{}", { status: 200 });
    });
    vi.stubGlobal("fetch", fetchMock);

    const { result } = renderHook(() => useTurnStream(h.deps));

    let ok = true;
    await act(async () => {
      ok = await result.current.submitPrompt("Analyze this sheet");
    });

    expect(ok).toBe(false);
    expect(isSessionExpired()).toBe(true);
    // Draft text & attachment chip stay intact; no raw "Attachment upload failed" error banner.
    expect(prompts.get(CONV)).toBe("Analyze this sheet");
    expect(attachments.get(CONV)).toEqual([initialAttachment]);
    expect(attachmentErrors.get(CONV)).toBeNull();
    // Never proceeded to POST /api/chat.
    expect(fetchMock.mock.calls.map(([u]) => String(u))).toEqual(["/api/attachments/reuse"]);
  });

  it("restores draft text and notifies expiry when a busy/queued POST /api/chat returns 401", async () => {
    const prompts = new Map<string, string>([[CONV, "Follow-up question"]]);
    const streamingConvsRef = { current: new Set<string>([CONV]) };

    const h = createTurnStreamHarness({
      conversationId: CONV,
      initial: [],
      overrides: {
        streamingConvsRef,
        setPromptForKey: (k, v) => {
          prompts.set(k, v);
        },
      },
    });

    vi.stubGlobal(
      "fetch",
      vi.fn(async () => unauthorized()),
    );

    const { result } = renderHook(() => useTurnStream(h.deps));

    let ok = true;
    await act(async () => {
      ok = await result.current.submitPrompt("Follow-up question");
    });

    expect(ok).toBe(false);
    expect(isSessionExpired()).toBe(true);
    expect(prompts.get(CONV)).toBe("Follow-up question");
  });

  it("restores transcript and notifies expiry without calling /api/chat when /truncate returns 401", async () => {
    const turn: Message[] = [
      { id: 1, role: "user", content: "Original prompt", state: "done", dbId: 1 },
      { id: 2, role: "assistant", content: "Original reply", state: "done" },
    ];
    const h = createTurnStreamHarness({ conversationId: CONV, initial: turn });

    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        calls.push(url);
        if (url.includes("/truncate")) return unauthorized();
        return new Response("{}", { status: 200 });
      }),
    );

    const { result } = renderHook(() => useTurnStream(h.deps));

    await act(async () => {
      await result.current.resendUserMessage(1, "Edited prompt");
    });

    expect(isSessionExpired()).toBe(true);
    expect(h.store.get(CONV)).toEqual(turn);
    expect(calls).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=1`]);

    __resetSessionExpiryForTests();
    calls.length = 0;

    await act(async () => {
      await result.current.retryLastUserMessage();
    });

    expect(isSessionExpired()).toBe(true);
    expect(h.store.get(CONV)).toEqual(turn);
    expect(calls).toEqual([`/api/conversations/${CONV}/truncate?mode=edit_last&row=1`]);
  });
});
