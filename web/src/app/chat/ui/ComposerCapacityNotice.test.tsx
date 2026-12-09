import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import { AGENT_CAPACITY_POLL_MS, _resetAgentCapacityForTests } from "@/app/shared/lib/agentCapacity";
import { AgentCapacityIndicator } from "@/app/shared/ui/AgentCapacityIndicator";
import { ComposerCapacityNotice } from "./ComposerCapacityNotice";

afterEach(() => {
  cleanup();
  _resetAgentCapacityForTests();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function body(inUse: number) {
  return { total: 8, in_use: inUse, available: 8 - inUse, scheduled: 0, interactive: inUse, scheduled_max: 6 };
}

function stubFetch(impl: () => Promise<Response>) {
  const fn = vi.fn(impl);
  vi.stubGlobal("fetch", fn);
  return fn;
}

async function settle() {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
}

describe("ComposerCapacityNotice", () => {
  it("warns that a message may be turned away while every agent is busy", async () => {
    vi.useFakeTimers();
    stubFetch(async () => Response.json(body(8)));
    render(<ComposerCapacityNotice isStreaming={false} atTop />);
    await settle();
    const warning = screen.getByTestId("composer-capacity-warning");
    expect(warning.textContent).toBe(
      "All 8 agents are busy, so a message sent now may be turned away. If it is, wait a minute and send it again.",
    );
    // Inside the always-mounted live region, so it is announced on arrival.
    expect(warning.closest('[role="status"]')).not.toBeNull();
    expect(warning.className).toContain("rounded-t-");
  });

  it("draws nothing while an agent is free, but keeps the live region mounted", async () => {
    vi.useFakeTimers();
    stubFetch(async () => Response.json(body(7)));
    render(<ComposerCapacityNotice isStreaming={false} atTop />);
    await settle();
    expect(screen.queryByTestId("composer-capacity-warning")).toBeNull();
    expect(screen.getByRole("status").textContent).toBe("");
  });

  it("sits square under the sealed strip", async () => {
    vi.useFakeTimers();
    stubFetch(async () => Response.json(body(8)));
    render(<ComposerCapacityNotice isStreaming={false} atTop={false} />);
    await settle();
    expect(screen.getByTestId("composer-capacity-warning").className).not.toContain("rounded-t-");
  });

  it("re-reads when a turn starts and ends, so a turned-away message shows it at once", async () => {
    vi.useFakeTimers();
    const fetchMock = stubFetch(async () => Response.json(body(6)));
    const { rerender } = render(<ComposerCapacityNotice isStreaming={false} atTop />);
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockImplementation(async () => Response.json(body(8)));
    rerender(<ComposerCapacityNotice isStreaming atTop />);
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(screen.getByTestId("composer-capacity-warning")).toBeTruthy();

    fetchMock.mockImplementation(async () => Response.json(body(5)));
    rerender(<ComposerCapacityNotice isStreaming={false} atTop />);
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(3);
    expect(screen.queryByTestId("composer-capacity-warning")).toBeNull();
  });

  it("shares the sidebar's poll: one read per tick, and both change together", async () => {
    vi.useFakeTimers();
    const fetchMock = stubFetch(async () => Response.json(body(3)));
    render(
      <>
        <AgentCapacityIndicator collapsed={false} />
        <ComposerCapacityNotice isStreaming={false} atTop />
      </>,
    );
    await settle();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(screen.queryByTestId("composer-capacity-warning")).toBeNull();

    fetchMock.mockImplementation(async () => Response.json(body(8)));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(AGENT_CAPACITY_POLL_MS);
    });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(screen.getByTestId("agent-capacity").getAttribute("data-tone")).toBe("full");
    expect(screen.getByTestId("composer-capacity-warning")).toBeTruthy();
  });
});
