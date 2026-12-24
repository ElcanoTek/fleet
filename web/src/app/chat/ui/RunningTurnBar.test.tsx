import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { formatClock, parseTurnProgress } from "./liveTurn";
import type { ToolCall } from "./history";
import { FinishTurnButton, RunningTurnBar } from "./RunningTurnBar";

const frame = (over: Record<string, unknown> = {}) =>
  parseTurnProgress(
    {
      elapsed_ms: 84_000,
      tool_calls: 141,
      tool_errors: 2,
      retries: 1,
      current_activity: "run_python",
      context_tokens: 180_000,
      context_limit: 1_000_000,
      cumulative_input_tokens: 28_000_000,
      cumulative_output_tokens: 40_000,
      cached_tokens: 26_000_000,
      cost_usd: 17.83,
      budget_usd: 50,
      soft_budget_usd: 5,
      ...over,
    },
    performance.now(),
  ).progress;

describe("liveTurn", () => {
  it("reads a clock", () => {
    expect([0, 84_999, 3_723_000].map(formatClock)).toEqual(["00:00", "01:24", "1:02:03"]);
  });
  it("reads the first, empty snapshot and junk as nothing yet", () => {
    const { progress, finishing } = parseTurnProgress({ elapsed_ms: 10, cost_usd: "x", budget_usd: 0 }, 5);
    expect(finishing).toBe(false);
    expect(progress).toMatchObject({ elapsedMs: 10, receivedAt: 5, toolCalls: 0, costUsd: 0, currentTool: "" });
    expect(progress.budgetUsd).toBeUndefined();
    expect(parseTurnProgress(null, 0).progress.toolCalls).toBe(0);
  });
});

describe("RunningTurnBar", () => {
  beforeEach(() => vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "performance"] }));
  afterEach(() => vi.useRealTimers());

  it("shows the turn's time, activity, calls, context and credits, and keeps time between frames", () => {
    render(<RunningTurnBar progress={frame()} finishing={false} />);
    expect(screen.getByTestId("running-turn-elapsed").textContent).toBe("01:24");
    expect(screen.getByTestId("running-turn-activity").textContent).toBe("Running Python");
    expect(screen.getByTestId("running-turn-tools").textContent).toBe("141 tool calls · 2 errors · 1 retry");
    expect(screen.getByTestId("running-turn-context").textContent).toBe("Context 18%");
    expect(screen.getByTestId("running-turn-credits").textContent).toBe("17.83 of 50.00 credits");
    act(() => vi.advanceTimersByTime(3000));
    expect(screen.getByTestId("running-turn-elapsed").textContent).toBe("01:27");
  });

  it("says what the transcript's calls are on, and Answering now… once asked to", () => {
    const activity = () => screen.getByTestId("running-turn-activity").textContent;
    const call = (id: string, name: string, input = "{}", state: ToolCall["state"] = "pending"): ToolCall => ({ id, name, input, state });
    const at = (calls: ToolCall[], finishing = false) => <RunningTurnBar progress={frame()} finishing={finishing} calls={calls} />;
    const search = call("a", "tool_call", '{"name":"mcp_explorer_search_emails","arguments":{"query":"Amazon"}}');
    const { rerender } = render(at([search]));
    expect(activity()).toBe("Searching inbox for “Amazon”");
    rerender(at([search, call("b", "view_file")]));
    expect(activity()).toBe("Searching inbox · Reading file");
    rerender(at([{ ...search, state: "done" }]));
    expect(activity()).toBe("Searching inbox for “Amazon”");
    rerender(at([search], true));
    expect(activity()).toBe("Answering now…");
    // No calls in the transcript: the snapshot's own tool.
    rerender(at([]));
    expect(activity()).toBe("Running Python");
  });

  it("tells the context window from the turn's added-up tokens", () => {
    render(<RunningTurnBar progress={frame()} finishing={false} />);
    expect(screen.getByTestId("running-turn-bar").textContent).not.toContain("28.00M");
    fireEvent.click(screen.getByTestId("running-turn-context"));
    const detail = screen.getByRole("dialog").textContent;
    expect(detail).toContain("In the context window now180.0k of 1.00M tokens");
    expect(detail).toContain("Sent to the model this turn28.00M tokens");
    expect(detail).toContain("Of that, read from cache26.00M tokens");
    expect(detail).toContain("Pauses to ask you at5.00 credits");
  });

  it("leaves out what there is nothing to say about", () => {
    render(<RunningTurnBar progress={parseTurnProgress({}, performance.now()).progress} finishing={false} />);
    expect(screen.queryByTestId("running-turn-tools")).toBeNull();
    expect(screen.queryByTestId("running-turn-context")).toBeNull();
    expect(screen.getByTestId("running-turn-activity").textContent).toBe("Thinking");
    expect(screen.getByTestId("running-turn-credits").textContent).toBe("0.00 credits");
  });
});

describe("FinishTurnButton", () => {
  it("is disabled until the server has named the turn", () => {
    const onFinish = vi.fn();
    render(<FinishTurnButton ready={false} finishing={false} onFinish={onFinish} />);
    const button = screen.getByRole<HTMLButtonElement>("button", { name: "Answer now" });
    expect(button).toHaveAttribute("aria-disabled", "true");
    // Not `disabled`: it still takes focus, so its tooltip can explain it.
    expect(button.disabled).toBe(false);
    fireEvent.click(button);
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("asks once, then says the turn is finishing", () => {
    const onFinish = vi.fn();
    const { rerender } = render(<FinishTurnButton ready finishing={false} onFinish={onFinish} />);
    fireEvent.click(screen.getByRole("button", { name: "Answer now" }));
    expect(onFinish).toHaveBeenCalledTimes(1);
    rerender(<FinishTurnButton ready finishing onFinish={onFinish} />);
    const button = screen.getByRole("button", { name: "Answering now…" });
    expect(button.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(button);
    expect(onFinish).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("status").textContent).toBe("Answering now…");
  });

  it.each([
    ["before the turn is named", false, false, "Stop using tools and answer now with what's already gathered."],
    ["while the turn runs", true, false, "Stop using tools and answer now with what's already gathered."],
    ["once pressed", true, true, "Wrapping up now without running any more tools."],
  ])("says what it does on focus, %s", async (_when, ready, finishing, text) => {
    render(<FinishTurnButton ready={ready} finishing={finishing} onFinish={() => {}} />);
    expect(screen.queryByRole("tooltip")).toBeNull();
    act(() => screen.getByTestId("finish-turn").focus());
    expect(await screen.findByRole("tooltip")).toHaveTextContent(text);
    expect(screen.getByTestId("finish-turn")).toHaveAccessibleDescription(text);
  });

  it("says what it does on hover", async () => {
    const user = userEvent.setup();
    render(<FinishTurnButton ready={false} finishing={false} onFinish={() => {}} />);
    await user.hover(screen.getByTestId("finish-turn"));
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Stop using tools and answer now");
  });

  it("writes its label out at every width", () => {
    render(<FinishTurnButton ready finishing={false} onFinish={() => {}} />);
    expect(screen.getByText("Answer now")).not.toHaveClass("hidden");
  });
});
