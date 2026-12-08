import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { AGENT_CAPACITY_POLL_MS, _resetAgentCapacityForTests } from "@/app/shared/lib/agentCapacity";
import { AgentCapacityIndicator } from "./AgentCapacityIndicator";

afterEach(() => {
  cleanup();
  _resetAgentCapacityForTests();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function body(inUse: number, scheduled = 0) {
  return { total: 8, in_use: inUse, available: 8 - inUse, scheduled, interactive: inUse - scheduled, scheduled_max: 6 };
}

function stubFetch(impl: () => Promise<Response>) {
  const fn = vi.fn(impl);
  vi.stubGlobal("fetch", fn);
  return fn;
}

describe("AgentCapacityIndicator", () => {
  it("shows how many agents are busy and how many are free", async () => {
    stubFetch(async () => Response.json(body(5, 4)));
    render(<AgentCapacityIndicator collapsed={false} />);
    const button = await screen.findByTestId("agent-capacity");
    expect(button.textContent).toContain("5 of 8 agents busy");
    expect(button.textContent).toContain("3 free");
    expect(button.getAttribute("data-tone")).toBe("ok");
  });

  it("turns red and says so when every agent is busy", async () => {
    stubFetch(async () => Response.json(body(8, 6)));
    render(<AgentCapacityIndicator collapsed={false} />);
    const button = await screen.findByTestId("agent-capacity");
    expect(button.textContent).toContain("All 8 agents busy");
    expect(button.getAttribute("data-tone")).toBe("full");
  });

  it("opens the breakdown: background tasks, chats, free, and what to do", async () => {
    const fetchMock = stubFetch(async () => Response.json(body(8, 6)));
    render(<AgentCapacityIndicator collapsed={false} />);
    fireEvent.click(await screen.findByTestId("agent-capacity"));
    const details = await screen.findByTestId("agent-capacity-details");
    expect(details.textContent).toContain("Background tasks6");
    expect(details.textContent).toContain("Chats and patrols2");
    expect(details.textContent).toContain("Free now0");
    expect(details.textContent).toContain("Background tasks can use up to 6");
    expect(details.textContent).toContain("Wait a minute and send it again");
    // Opening re-reads, so the breakdown is current.
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
  });

  it("names the strip's square with the full sentence", async () => {
    stubFetch(async () => Response.json(body(6, 5)));
    render(<AgentCapacityIndicator collapsed />);
    const button = await screen.findByTestId("agent-capacity");
    // Named by its own text (no aria-label), so "6/8" is in the name.
    expect(button.hasAttribute("aria-label")).toBe(false);
    expect(button.textContent).toContain("6 of 8 agents busy");
    expect(button.textContent).toContain("6/8");
    expect(button.getAttribute("title")).toBe("6 of 8 agents busy");
    expect(button.getAttribute("data-tone")).toBe("busy");
  });

  it("draws nothing on a server that does not report its pool, and stops asking", async () => {
    vi.useFakeTimers();
    const fetchMock = stubFetch(async () => Response.json({ error: "agent_capacity_unavailable" }, { status: 501 }));
    const { container } = render(<AgentCapacityIndicator collapsed={false} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(AGENT_CAPACITY_POLL_MS * 3);
    });
    expect(container.innerHTML).toBe("");
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("re-reads on the poll while the tab is visible", async () => {
    vi.useFakeTimers();
    const fetchMock = stubFetch(async () => Response.json(body(1)));
    render(<AgentCapacityIndicator collapsed={false} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    fetchMock.mockImplementation(async () => Response.json(body(7, 6)));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(AGENT_CAPACITY_POLL_MS);
    });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(screen.getByTestId("agent-capacity").textContent).toContain("7 of 8 agents busy");
  });
});
