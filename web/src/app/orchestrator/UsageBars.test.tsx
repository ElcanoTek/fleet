import { afterEach, describe, expect, it } from "vitest";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import type { UsageBucket, UsageReport } from "@/app/shared/lib/orchestratorApi";
import { TimeColumns } from "./TimeColumns";
import { UsageBars } from "./UsageBars";
import type { PreviousUsage } from "./usageBars";

// Spend & Budgets' bars (#2105 QA): each split into its tasks and chat parts
// with a text legend, the share beside the value, and each bar's details on
// hover, a tap and keyboard focus, as the day/week columns do (the two share
// chartTips.tsx).

afterEach(() => cleanup());

function bucket(overrides: Partial<UsageBucket>): UsageBucket {
  return {
    key: "",
    cost_usd: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    cached_tokens: 0,
    uncached_tokens: 0,
    cache_hit_rate_pct: 0,
    task_cost_usd: 0,
    chat_cost_usd: 0,
    task_iterations: 0,
    chat_turns: 0,
    ...overrides,
  };
}

const REPORT: UsageReport = {
  group_by: "user",
  from: "2026-06-01T00:00:00Z",
  to: "2026-07-01T00:00:00Z",
  buckets: [
    bucket({
      key: "alice@example.com",
      cost_usd: 6,
      task_cost_usd: 4.5,
      chat_cost_usd: 1.5,
      prompt_tokens: 900,
      chat_prompt_tokens: 300,
      cached_tokens: 100,
      cache_hit_rate_pct: 100 / 3,
      task_iterations: 3,
      chat_turns: 3,
    }),
    bucket({ key: "bob@example.com", cost_usd: 3, task_cost_usd: 3, prompt_tokens: 600, task_iterations: 6 }),
    bucket({ key: "carol@example.com", cost_usd: 1, chat_cost_usd: 1, prompt_tokens: 100, chat_prompt_tokens: 100, chat_turns: 2 }),
  ],
  totals: bucket({}),
  sources: ["tasks", "chat"],
  note: "",
};

const PREVIOUS: PreviousUsage = {
  state: "ready",
  report: { ...REPORT, from: "2026-05-02T00:00:00Z", to: "2026-06-01T00:00:00Z", buckets: [bucket({ key: "alice@example.com", cost_usd: 4 })] },
};

// jsdom lays nothing out: the bars sit 20px apart from the top, 16px tall,
// in a 400px wide chart.
function layOut(container: HTMLElement) {
  const list = within(container).getByRole("listbox");
  const rect = (top: number, height: number) => () =>
    ({ left: 0, right: 400, top, bottom: top + height, width: 400, height, x: 0, y: top, toJSON: () => ({}) }) as DOMRect;
  list.getBoundingClientRect = rect(0, 56);
  within(list)
    .getAllByRole("option")
    .forEach((row, i) => {
      row.getBoundingClientRect = rect(i * 20, 16);
    });
  return list;
}

function renderBars(measure: "cost" | "tokens" | "cache" = "cost", previous: PreviousUsage = PREVIOUS) {
  const result = render(<UsageBars report={REPORT} measure={measure} previous={previous} />);
  return { ...result, list: layOut(result.container) };
}

const bars = () => screen.getAllByRole("option");
const tip = () => screen.queryByTestId("chart-tip");
const tipTitle = () => tip()?.querySelector(".chart-tip-title")?.textContent;

describe("UsageBars", () => {
  it("splits each bar into tasks then chat, names the parts in a legend and writes the share at the tip", () => {
    renderBars();
    const legend = screen.getByTestId("usage-bars-legend");
    // The keys for the eye, a whole sentence for a screen reader.
    expect([...legend.querySelectorAll("[aria-hidden='true']")].map((k) => k.textContent)).toEqual(["Tasks", "Chat"]);
    const described = document.getElementById(screen.getByRole("listbox").getAttribute("aria-describedby") ?? "");
    expect(described?.textContent).toBe("Each bar is split into tasks and chat");
    expect(legend.contains(described)).toBe(true);
    const parts = bars().map((b) => [...b.querySelectorAll<HTMLElement>("[data-testid=usage-bar-seg]")].map((s) => s.dataset.part));
    expect(parts).toEqual([["task", "chat"], ["task"], ["chat"]]);
    // Each part's length is its share of the bar.
    const alice = bars()[0].querySelectorAll<HTMLElement>("[data-testid=usage-bar-seg]");
    expect([...alice].map((s) => s.style.flexGrow)).toEqual(["0.75", "0.25"]);
    // The bars share one scale: the longest is the whole track.
    expect(bars().map((b) => b.querySelector<HTMLElement>(".usage-bar-stack")?.style.width)).toEqual([
      "max(4px, 100%)",
      "max(2px, 50%)",
      "max(2px, 16.6667%)",
    ]);
    expect(screen.getAllByTestId("usage-bar-value").map((v) => v.textContent)).toEqual([
      "6.00 credits · 60%",
      "3.00 credits · 30%",
      "1.00 credits · 10%",
    ]);
  });

  it("draws a rate as one part, with no legend and no share", () => {
    renderBars("cache");
    expect(screen.queryByTestId("usage-bars-legend")).toBeNull();
    expect([...bars()[0].querySelectorAll("[data-testid=usage-bar-seg]")].map((s) => s.className)).toEqual([
      "usage-bar-seg usage-bar-single",
    ]);
    // Bob's spend was tasks only: no cache figures, so no 0.0% bar.
    expect(screen.getAllByTestId("usage-bar-value").map((v) => v.textContent)).toEqual(["33.3%", "0.0%", "—Not recorded"]);
  });

  it("is one tab stop, on the first bar, and moves with the up and down arrow keys, Home and End", () => {
    renderBars();
    expect(screen.getByRole("listbox").getAttribute("aria-orientation")).toBe("vertical");
    expect(bars().map((b) => b.getAttribute("tabindex"))).toEqual(["0", "-1", "-1"]);
    expect(bars().map((b) => b.getAttribute("aria-selected"))).toEqual(["true", "false", "false"]);
    act(() => bars()[0].focus());
    expect(tipTitle()).toBe("alice@example.com");
    expect(tip()?.textContent).toContain("▲ 50%");

    fireEvent.keyDown(bars()[0], { key: "ArrowDown" });
    expect(document.activeElement).toBe(bars()[1]);
    expect(tipTitle()).toBe("bob@example.com");
    expect(bars().map((b) => b.getAttribute("tabindex"))).toEqual(["-1", "0", "-1"]);
    // Left and right are not this chart's keys.
    fireEvent.keyDown(bars()[1], { key: "ArrowRight" });
    expect(document.activeElement).toBe(bars()[1]);
    fireEvent.keyDown(bars()[1], { key: "End" });
    expect(document.activeElement).toBe(bars()[2]);
    fireEvent.keyDown(bars()[2], { key: "ArrowDown" });
    expect(document.activeElement).toBe(bars()[2]);
    fireEvent.keyDown(bars()[2], { key: "ArrowUp" });
    expect(tipTitle()).toBe("bob@example.com");
    fireEvent.keyDown(bars()[1], { key: "Home" });
    expect(document.activeElement).toBe(bars()[0]);

    fireEvent.keyDown(bars()[0], { key: "Escape" });
    expect(tip()).toBeNull();
    fireEvent.keyDown(bars()[0], { key: "ArrowDown" });
    expect(tipTitle()).toBe("bob@example.com");
    act(() => bars()[1].blur());
    expect(tip()).toBeNull();
  });

  it("goes from the chart itself to the tab stop on the first arrow key", () => {
    const { list } = renderBars();
    act(() => list.focus());
    fireEvent.keyDown(list, { key: "ArrowDown" });
    expect(document.activeElement).toBe(bars()[0]);
    expect(tipTitle()).toBe("alice@example.com");
  });

  it("keeps a tapped bar's details after the finger lifts, until a tap elsewhere", async () => {
    const { list } = renderBars();
    fireEvent.pointerDown(list, { pointerType: "touch", clientX: 100, clientY: 28 });
    fireEvent.pointerUp(list, { pointerType: "touch", clientX: 100, clientY: 28 });
    fireEvent.pointerLeave(list, { pointerType: "touch" });
    expect(tipTitle()).toBe("bob@example.com");
    // The gap between two bars belongs half to each.
    fireEvent.pointerDown(list, { pointerType: "touch", clientX: 100, clientY: 17 });
    expect(tipTitle()).toBe("alice@example.com");
    fireEvent.pointerDown(list, { pointerType: "touch", clientX: 100, clientY: 19 });
    expect(tipTitle()).toBe("bob@example.com");
    // A tap outside the chart closes them (Radix listens for it from the
    // next task on).
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    fireEvent.pointerDown(document.body, { pointerType: "touch" });
    expect(tip()).toBeNull();
    fireEvent.pointerDown(list, { pointerType: "touch", clientX: 100, clientY: 50 });
    expect(tipTitle()).toBe("carol@example.com");
    // Below the last bar is outside every bar.
    fireEvent.pointerDown(list, { pointerType: "touch", clientX: 100, clientY: 70 });
    expect(tip()).toBeNull();
  });

  it("closes a tapped bar's details on a tap on the legend, which is outside the bars", async () => {
    const { list } = renderBars();
    fireEvent.pointerDown(list, { pointerType: "touch", clientX: 100, clientY: 5 });
    expect(tipTitle()).toBe("alice@example.com");
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    fireEvent.pointerDown(screen.getByTestId("usage-bars-legend"), { pointerType: "touch" });
    expect(tip()).toBeNull();
  });

  it("follows the mouse from bar to bar and hides when it leaves", () => {
    const { list } = renderBars();
    fireEvent.pointerMove(list, { pointerType: "mouse", clientX: 300, clientY: 5 });
    expect(tipTitle()).toBe("alice@example.com");
    expect(bars()[0].hasAttribute("data-active")).toBe(true);
    fireEvent.pointerMove(list, { pointerType: "mouse", clientX: 300, clientY: 45 });
    expect(tipTitle()).toBe("carol@example.com");
    expect(bars()[0].hasAttribute("data-active")).toBe(false);
    fireEvent.pointerLeave(list, { pointerType: "mouse", relatedTarget: document.body });
    expect(tip()).toBeNull();
  });

  it("names each bar with its value, share and details", () => {
    renderBars();
    expect(bars()[0].getAttribute("aria-label")).toBe(
      "alice@example.com, 6.00 credits, 60% of the total: Tasks and chat Tasks 75% · chat 25%; " +
        "Change up by 50% (vs the previous 30 days (4.00 credits)); Rank #1 of 3; " +
        "Cost per work unit 1.00 credits (across users with a cost: 0.71 credits)",
    );
    expect(bars()[2].getAttribute("aria-label")).toContain("Change up from zero (no usage in the previous 30 days)");
  });

  it("shows one chart's details at a time across the bars and the day/week columns", () => {
    const { container } = render(
      <>
        <UsageBars report={REPORT} measure="cost" previous={PREVIOUS} />
        <TimeColumns
          className="test-columns"
          label="Tokens per day"
          keys={["2026-06-01", "2026-06-02"]}
          unit="day"
          values={[10, 20]}
          details={[
            { title: "Mon, Jun 1, 2026", figures: null },
            { title: "Tue, Jun 2, 2026", figures: null },
          ]}
          max={20}
          gridValues={[20, 10]}
          gridLabel={(v) => String(v)}
          padLeft={40}
          height={150}
          padTop={12}
          maxBarWidth={18}
          fallbackWidth={440}
        />
      </>,
    );
    const list = layOut(container.querySelector(".usage-bars-chart") as HTMLElement);
    fireEvent.pointerDown(list, { pointerType: "touch", clientX: 100, clientY: 5 });
    expect(screen.getAllByTestId("chart-tip")).toHaveLength(1);
    const column = container.querySelectorAll<SVGRectElement>("rect.chart-slot-hit")[1];
    act(() => column.focus());
    expect(screen.getAllByTestId("chart-tip")).toHaveLength(1);
    expect(tipTitle()).toBe("Tue, Jun 2, 2026");
    expect(bars().some((b) => b.hasAttribute("data-active"))).toBe(false);
  });
});
