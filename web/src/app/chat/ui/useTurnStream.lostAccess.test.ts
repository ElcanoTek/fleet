import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useTurnStream } from "./useTurnStream";
import { createTurnStreamHarness } from "./turnStreamTestHarness";

// QA #2101: a participant whose owner removed them still has the chat open.
// Their next message is refused with 404, and the failed turn used to show
// the server's own "conversation not found" over a chat they were looking at.
describe("useTurnStream: a message to a chat this person can no longer open", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  const send = async (body: string) => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url === "/api/chat") return new Response(body, { status: 404 });
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    const harness = createTurnStreamHarness({ conversationId: "conv-1" });
    const { result } = renderHook((deps) => useTurnStream(deps), { initialProps: harness.deps });
    await act(async () => {
      await result.current.submitPrompt("are you there?");
    });
    return JSON.stringify([...(harness.deps.messagesByConvRef.current.get("conv-1") ?? [])]);
  };

  it("says the chat was deleted or access ended", async () => {
    const shown = await send("conversation not found\n");
    expect(shown).toContain(
      "You can no longer send messages in this chat. It was deleted, or you no longer have access to it.",
    );
    expect(shown).not.toContain("conversation not found");
  });

  it("keeps any other 404's own reason", async () => {
    expect(await send("project not found\n")).toContain("project not found");
  });
});
