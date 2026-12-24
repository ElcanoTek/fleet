import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { describeSubmitFailure } from "./ApprovalCards";

// A card left open past the session's lifetime (ADR-0064) answered every
// click with "HTTP 401 … Try again", which no retry could fix. A 401 now
// starts the sign-in navigation; any other failure keeps its message. The
// memory suggestions' own 401 is in MemoryProposalGroup.test.tsx.

const assign = vi.fn();

beforeEach(() => {
  vi.stubGlobal("location", { ...window.location, assign });
});

afterEach(() => {
  assign.mockReset();
  vi.unstubAllGlobals();
});

describe("describeSubmitFailure", () => {
  it("sends an expired session to sign-in", async () => {
    const text = await describeSubmitFailure(
      new Response(JSON.stringify({ error: "Unauthorized" }), { status: 401 }),
    );
    expect(assign).toHaveBeenCalledWith("/login");
    expect(text).toMatch(/sign-in expired/);
    expect(text).not.toMatch(/HTTP 401/);
  });

  it("keeps the status line for any other failure", async () => {
    const text = await describeSubmitFailure(new Response("approval expired", { status: 409 }));
    expect(assign).not.toHaveBeenCalled();
    expect(text).toBe("Couldn't submit your decision (HTTP 409): approval expired");
  });
});
