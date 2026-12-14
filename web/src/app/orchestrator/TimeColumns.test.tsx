import { afterEach, describe, expect, it } from "vitest";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { TimeColumns, slotSummary, type SlotDetails } from "./TimeColumns";

// TimeColumns is the day/week column chart of Spend & Budgets and Team
// Adoption. #2105 QA: a column's day could not be told from the axis, and
// its figures were only in a native title. Each slot's details now show in a
// Flag tooltip on mouse hover, a tap and keyboard focus; the chart is one
// tab stop and the arrow keys move between slots.

afterEach(() => cleanup());

const KEYS = ["2026-11-29", "2026-11-30", "2026-12-01", "2026-12-02"];
const DETAILS: SlotDetails[] = [
  { title: "Sun, Nov 29, 2026", figures: null },
  { title: "Mon, Nov 30, 2026", figures: [{ label: "Tokens", value: "1,200" }] },
  {
    title: "Tue, Dec 1, 2026",
    figures: [
      { label: "Tokens", value: "300", sub: "200 prompt · 100 completion" },
      { label: "Cache hit %", value: "—", spoken: "Not recorded", sub: "Counted for chat turns only" },
    ],
  },
  { title: "Wed, Dec 2, 2026", figures: null },
];

function chart(className: string, label: string, shift = 0) {
  // shift moves the window that many days later (a new axis).
  const keys = shift === 0 ? KEYS : [...KEYS.slice(shift), ...["2026-12-03", "2026-12-04"].slice(0, shift)];
  const values = [null, 1200, 300, null, 50, 60].slice(shift, shift + 4);
  const details = [...DETAILS, { title: "Thu, Dec 3, 2026", figures: null }, { title: "Fri, Dec 4, 2026", figures: null }].slice(
    shift,
    shift + 4,
  );
  return (
    <TimeColumns
      className={className}
      label={label}
      keys={keys}
      unit="day"
      values={values}
      details={details}
      max={1200}
      gridValues={[1200, 600]}
      gridLabel={(v) => String(v)}
      padLeft={40}
      height={150}
      padTop={12}
      maxBarWidth={18}
      fallbackWidth={440}
    />
  );
}

// jsdom lays nothing out: each chart is 440px wide at the page's left edge,
// so each of the four slots is 100px from x=40.
function laidOut(container: HTMLElement, className: string) {
  const svg = container.querySelector(`svg.${className}`) as SVGSVGElement;
  svg.getBoundingClientRect = () => ({ left: 0, top: 0, width: 440, height: 150, right: 440, bottom: 150, x: 0, y: 0, toJSON: () => ({}) });
  return svg;
}

function renderChart() {
  const result = render(chart("test-columns", "Tokens per day"));
  return { ...result, svg: laidOut(result.container, "test-columns") };
}

const slots = () => [...document.querySelectorAll<SVGRectElement>("rect.chart-slot-hit")];
const tip = () => screen.queryByTestId("chart-tip");
// The tooltip's body.
const tipText = () => screen.queryByTestId("chart-tip-body")?.textContent;

describe("TimeColumns", () => {
  it("is one tab stop, on the first slot with a value, and names every slot", () => {
    renderChart();
    expect(screen.getByRole("listbox", { name: "Tokens per day" })).toBeTruthy();
    expect(slots().map((s) => s.getAttribute("tabindex"))).toEqual(["-1", "0", "-1", "-1"]);
    expect(slots().map((s) => s.getAttribute("aria-label"))).toEqual(DETAILS.map(slotSummary));
    expect(tip()).toBeNull();
  });

  it("shows a slot's details on keyboard focus and moves with the arrow keys, Home and End", () => {
    renderChart();
    act(() => slots()[1].focus());
    expect(tipText()).toContain("Mon, Nov 30, 2026");
    expect(tipText()).toContain("1,200");

    fireEvent.keyDown(slots()[1], { key: "ArrowRight" });
    expect(document.activeElement).toBe(slots()[2]);
    expect(tipText()).toContain("Tue, Dec 1, 2026");
    // The tab stop follows, so Tab leaves the chart and Shift+Tab returns here.
    expect(slots().map((s) => s.getAttribute("tabindex"))).toEqual(["-1", "-1", "0", "-1"]);

    fireEvent.keyDown(slots()[2], { key: "End" });
    expect(document.activeElement).toBe(slots()[3]);
    expect(tipText()).toContain("Wed, Dec 2, 2026");
    expect(tipText()).toContain("No usage");
    fireEvent.keyDown(slots()[3], { key: "ArrowRight" });
    expect(document.activeElement).toBe(slots()[3]);

    fireEvent.keyDown(slots()[3], { key: "Home" });
    expect(document.activeElement).toBe(slots()[0]);
    expect(tipText()).toContain("Sun, Nov 29, 2026");

    fireEvent.keyDown(slots()[0], { key: "Escape" });
    expect(tip()).toBeNull();
    fireEvent.keyDown(slots()[0], { key: "ArrowRight" });
    expect(tipText()).toContain("Mon, Nov 30, 2026");

    act(() => slots()[1].blur());
    expect(tip()).toBeNull();
  });

  it("is a horizontal listbox whose first arrow key from the chart itself goes to the tab stop", () => {
    const { svg } = renderChart();
    expect(svg.getAttribute("role")).toBe("listbox");
    expect(svg.getAttribute("aria-orientation")).toBe("horizontal");
    expect(slots().map((s) => s.getAttribute("role"))).toEqual(["option", "option", "option", "option"]);
    expect(slots().map((s) => s.getAttribute("aria-selected"))).toEqual(["false", "true", "false", "false"]);
    // A click focuses the chart, not an option.
    act(() => svg.focus());
    fireEvent.keyDown(svg, { key: "ArrowRight" });
    expect(document.activeElement).toBe(slots()[1]);
    expect(tipText()).toContain("Mon, Nov 30, 2026");
  });

  it("follows the mouse across slots, including empty ones, and hides when it leaves", () => {
    const { svg } = renderChart();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
    expect(tipText()).toContain("Tue, Dec 1, 2026");
    expect(screen.getByTestId("chart-slot-band").getAttribute("x")).toBe("240");
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 60 });
    expect(tipText()).toContain("Sun, Nov 29, 2026");
    expect(tipText()).toContain("No usage");
    // The gutter holds no slot.
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 20 });
    expect(tip()).toBeNull();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 150 });
    expect(tipText()).toContain("Mon, Nov 30, 2026");
    fireEvent.pointerLeave(svg, { pointerType: "mouse" });
    expect(tip()).toBeNull();
  });

  it("lets the mouse move onto the details, and hides them when it leaves them", () => {
    const { svg } = renderChart();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
    const content = tip() as HTMLElement;
    fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: content });
    expect(tipText()).toContain("Tue, Dec 1, 2026");
    // Back onto the chart: the slot under the mouse shows.
    fireEvent.pointerLeave(content, { pointerType: "mouse", relatedTarget: svg });
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 350 });
    expect(tipText()).toContain("Wed, Dec 2, 2026");
    fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: tip() });
    fireEvent.pointerLeave(tip() as HTMLElement, { pointerType: "mouse", relatedTarget: document.body });
    expect(tip()).toBeNull();
  });

  it("keeps details closed by Escape until the mouse moves to another slot", () => {
    const { svg } = renderChart();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
    expect(tipText()).toContain("Tue, Dec 1, 2026");
    // Radix's Escape, with focus anywhere on the page.
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(tip()).toBeNull();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 251 });
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 290 });
    expect(tip()).toBeNull();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 350 });
    expect(tipText()).toContain("Wed, Dec 2, 2026");
  });

  it("does not bring back a keyboard slot's details closed with Escape when the mouse passes over", () => {
    const { svg } = renderChart();
    act(() => slots()[1].focus());
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 350 });
    expect(tipText()).toContain("Wed, Dec 2, 2026");
    fireEvent.keyDown(slots()[1], { key: "Escape" });
    expect(tip()).toBeNull();
    // Through the gutter and off the chart: nothing reopens.
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 20 });
    expect(tip()).toBeNull();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
    expect(tipText()).toContain("Tue, Dec 1, 2026");
    fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: document.body });
    expect(tip()).toBeNull();
    // The next key does.
    fireEvent.keyDown(slots()[1], { key: "ArrowRight" });
    expect(tipText()).toContain("Tue, Dec 1, 2026");
  });

  it("closes the details when the mouse goes from them into the gutter", () => {
    const { svg } = renderChart();
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
    fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: tip() });
    fireEvent.pointerLeave(tip() as HTMLElement, { pointerType: "mouse", relatedTarget: svg });
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 20 });
    expect(tip()).toBeNull();
  });

  describe("Escape with the mouse on the details", () => {
    const original = document.elementsFromPoint;
    afterEach(() => {
      document.elementsFromPoint = original;
    });

    it("keeps the slot closed when the chart is beneath the mouse", () => {
      const { svg } = renderChart();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
      fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: tip() });
      fireEvent.pointerMove(tip() as HTMLElement, { pointerType: "mouse", clientX: 250, clientY: 3 });
      document.elementsFromPoint = () => [svg];
      fireEvent.keyDown(document.body, { key: "Escape" });
      expect(tip()).toBeNull();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 251, clientY: 4 });
      expect(tip()).toBeNull();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 350, clientY: 4 });
      expect(tipText()).toContain("Wed, Dec 2, 2026");
    });

    it("keeps the slot beneath closed when the mouse came from another column", () => {
      const { svg } = renderChart();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
      fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: tip() });
      // The tooltip's edge reaches over the next column.
      fireEvent.pointerMove(tip() as HTMLElement, { pointerType: "mouse", clientX: 350, clientY: 3 });
      document.elementsFromPoint = () => [svg];
      fireEvent.keyDown(document.body, { key: "Escape" });
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 351, clientY: 4 });
      expect(tip()).toBeNull();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250, clientY: 4 });
      expect(tipText()).toContain("Tue, Dec 1, 2026");
    });

    it("forgets the mouse on the details once they close another way", () => {
      const { svg } = renderChart();
      act(() => slots()[1].focus());
      fireEvent.pointerMove(tip() as HTMLElement, { pointerType: "mouse", clientX: 150, clientY: -20 });
      // Tab away: the details close under the mouse.
      act(() => slots()[1].blur());
      expect(tip()).toBeNull();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 350 });
      document.elementsFromPoint = () => [document.body];
      fireEvent.keyDown(document.body, { key: "Escape" });
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 351 });
      expect(tip()).toBeNull();
    });

    it("keeps the other chart's slot beneath closed too", () => {
      const { container } = render(
        <>
          {chart("tokens-chart", "Tokens per day")}
          {chart("users-chart", "Active users per day")}
        </>,
      );
      const tokens = laidOut(container, "tokens-chart");
      const users = laidOut(container, "users-chart");
      // The lower chart's details reach over the upper one.
      fireEvent.pointerMove(users, { pointerType: "mouse", clientX: 250 });
      fireEvent.pointerLeave(users, { pointerType: "mouse", relatedTarget: tip() });
      fireEvent.pointerMove(tip() as HTMLElement, { pointerType: "mouse", clientX: 350, clientY: 3 });
      document.elementsFromPoint = () => [tokens];
      fireEvent.keyDown(document.body, { key: "Escape" });
      fireEvent.pointerMove(tokens, { pointerType: "mouse", clientX: 351, clientY: 4 });
      expect(tip()).toBeNull();
      fireEvent.pointerMove(tokens, { pointerType: "mouse", clientX: 150, clientY: 4 });
      expect(tipText()).toContain("Mon, Nov 30, 2026");
    });

    it("forgets the slot when Tab closes the details under the mouse", () => {
      const { svg } = renderChart();
      act(() => slots()[0].focus());
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 150 });
      // The arrow key moves focus to the slot already showing.
      fireEvent.keyDown(slots()[0], { key: "ArrowRight" });
      fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: tip() });
      fireEvent.pointerMove(tip() as HTMLElement, { pointerType: "mouse", clientX: 150, clientY: -20 });
      document.elementsFromPoint = () => [document.body];
      act(() => slots()[1].blur());
      expect(tip()).toBeNull();
      // Back down onto the same column.
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 150 });
      expect(tipText()).toContain("Mon, Nov 30, 2026");
    });

    it("opens the slot again on a click", () => {
      const { svg } = renderChart();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
      fireEvent.keyDown(document.body, { key: "Escape" });
      expect(tip()).toBeNull();
      fireEvent.pointerDown(svg, { pointerType: "mouse", clientX: 250 });
      expect(tipText()).toContain("Tue, Dec 1, 2026");
    });

    it("opens the slot again when the mouse comes back to the chart", () => {
      const { svg } = renderChart();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250 });
      fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: tip() });
      fireEvent.pointerMove(tip() as HTMLElement, { pointerType: "mouse", clientX: 250, clientY: -20 });
      document.elementsFromPoint = () => [document.body];
      fireEvent.keyDown(document.body, { key: "Escape" });
      expect(tip()).toBeNull();
      fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 250, clientY: 60 });
      expect(tipText()).toContain("Tue, Dec 1, 2026");
    });
  });

  it("leaves Alt, Ctrl and Meta arrow keys to the browser", () => {
    renderChart();
    act(() => slots()[1].focus());
    for (const mod of [{ altKey: true }, { ctrlKey: true }, { metaKey: true }]) {
      const notCancelled = fireEvent.keyDown(slots()[1], { key: "ArrowRight", ...mod });
      expect(notCancelled).toBe(true);
      expect(document.activeElement).toBe(slots()[1]);
    }
  });

  it("goes back to the focused slot's details when the mouse leaves", () => {
    const { svg } = renderChart();
    act(() => slots()[1].focus());
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 350 });
    expect(tipText()).toContain("Wed, Dec 2, 2026");
    fireEvent.pointerLeave(svg, { pointerType: "mouse", relatedTarget: document.body });
    expect(tipText()).toContain("Mon, Nov 30, 2026");
  });

  it("moves with the arrow keys from the focused slot after the axis changes", () => {
    const { rerender } = render(chart("test-columns", "Tokens per day"));
    act(() => slots()[2].focus());
    // A day later: the focused day (Dec 1) is now the second slot, after the
    // first slot with a value.
    rerender(chart("test-columns", "Tokens per day", 1));
    expect(document.activeElement).toBe(slots()[1]);
    expect(tip()).toBeNull();
    // It keeps the tab stop.
    expect(slots().map((s) => s.getAttribute("tabindex"))).toEqual(["-1", "0", "-1", "-1"]);
    expect(slots()[1].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(slots()[1], { key: "ArrowRight" });
    expect(document.activeElement).toBe(slots()[2]);
    expect(tipText()).toContain("Wed, Dec 2, 2026");
  });

  it("keeps a tapped slot's details after the finger lifts, until another tap", () => {
    const { svg } = renderChart();
    fireEvent.pointerDown(svg, { pointerType: "touch", clientX: 350 });
    fireEvent.pointerUp(svg, { pointerType: "touch", clientX: 350 });
    fireEvent.pointerLeave(svg, { pointerType: "touch" });
    expect(tipText()).toContain("Wed, Dec 2, 2026");
    fireEvent.pointerDown(svg, { pointerType: "touch", clientX: 250 });
    expect(tipText()).toContain("Tue, Dec 1, 2026");
    // A finger dragged sideways moves along the slots.
    fireEvent.pointerMove(svg, { pointerType: "touch", buttons: 1, clientX: 150 });
    expect(tipText()).toContain("Mon, Nov 30, 2026");
    // A tap on the gutter closes them.
    fireEvent.pointerDown(svg, { pointerType: "touch", clientX: 20 });
    expect(tip()).toBeNull();
  });

  it("shows a not-recorded figure as a dash that reads as its reason", () => {
    renderChart();
    act(() => slots()[2].focus());
    const body = screen.getByTestId("chart-tip-body");
    expect(body.textContent).toContain("Cache hit %—Not recorded");
    expect(body.textContent).toContain("Counted for chat turns only");
    expect(body.querySelector("[aria-hidden='true']")?.textContent).toBe("—");
    expect(slots()[2].getAttribute("aria-label")).toBe(
      "Tue, Dec 1, 2026: Tokens 300 (200 prompt · 100 completion); Cache hit % Not recorded (Counted for chat turns only)",
    );
  });

  it("shows one chart's details at a time", () => {
    const { container } = render(
      <>
        {chart("tokens-chart", "Tokens per day")}
        {chart("users-chart", "Active users per day")}
      </>,
    );
    const tokens = laidOut(container, "tokens-chart");
    const users = laidOut(container, "users-chart");
    const userSlots = [...users.querySelectorAll<SVGRectElement>("rect.chart-slot-hit")];
    // A tapped day stays open until a tap elsewhere, but focusing the other
    // chart closes it.
    fireEvent.pointerDown(tokens, { pointerType: "touch", clientX: 150 });
    expect(screen.getAllByTestId("chart-tip-body")).toHaveLength(1);
    act(() => userSlots[2].focus());
    expect(screen.getAllByTestId("chart-tip-body").map((b) => b.textContent?.slice(0, 16))).toEqual(["Tue, Dec 1, 2026"]);
    // Hovering the first chart closes the focused one's until a key moves it.
    fireEvent.pointerMove(tokens, { pointerType: "mouse", clientX: 150 });
    expect(screen.getAllByTestId("chart-tip-body").map((b) => b.textContent?.slice(0, 17))).toEqual(["Mon, Nov 30, 2026"]);
    fireEvent.keyDown(userSlots[2], { key: "ArrowLeft" });
    expect(screen.getAllByTestId("chart-tip-body").map((b) => b.textContent?.slice(0, 17))).toEqual(["Mon, Nov 30, 2026"]);
    expect(document.activeElement).toBe(userSlots[1]);
    expect(within(users.parentElement as HTMLElement).queryByTestId("chart-slot-band")).not.toBeNull();
    expect(within(tokens.parentElement as HTMLElement).queryByTestId("chart-slot-band")).toBeNull();
  });
});

// The model mix on Models & Cost (#2105 QA) gives TimeColumns stacks: each
// slot's column is its segments, bottom first.
describe("TimeColumns with stacked columns", () => {
  const STACKS = [
    null,
    [
      { series: "a", value: 600, className: "fill-a" },
      { series: "b", value: 300, className: "fill-b" },
      { series: "other", value: 300, className: "fill-other" },
    ],
    [
      { series: "a", value: 0, className: "fill-a" },
      { series: "b", value: 300, className: "fill-b" },
    ],
    null,
  ];
  const STACK_DETAILS: SlotDetails[] = [
    { title: "Sun, Nov 29, 2026", figures: null },
    {
      title: "Mon, Nov 30, 2026",
      figures: [
        { label: "model-a", value: "600 tokens", sub: "50.0% · 1.00 credits", swatch: "fill-a" },
        { label: "model-b", value: "300 tokens", sub: "25.0% · 0.50 credits", swatch: "fill-b" },
        { label: "Other (2)", value: "300 tokens", sub: "25.0% · 0.10 credits", swatch: "fill-other" },
        { label: "Total", value: "1,200 tokens" },
      ],
    },
    {
      title: "Tue, Dec 1, 2026",
      figures: [
        { label: "model-b", value: "300 tokens", sub: "100.0% · 0.50 credits", swatch: "fill-b" },
        { label: "Total", value: "300 tokens" },
      ],
    },
    { title: "Wed, Dec 2, 2026", figures: null },
  ];

  function renderStacked() {
    const result = render(
      <>
        <p id="stack-description">Each column stacks the models.</p>
        <TimeColumns
          className="stacked-columns"
          label="Tokens per day by model"
          describedBy="stack-description"
          keys={KEYS}
          unit="day"
          values={[null, 1200, 300, null]}
          segments={STACKS}
          details={STACK_DETAILS}
          max={1200}
          gridValues={[1200, 600]}
          gridLabel={(v) => String(v)}
          padLeft={40}
          height={150}
          padTop={12}
          maxBarWidth={18}
          fallbackWidth={440}
          defs={<pattern id="test-hatch" />}
        />
      </>,
    );
    return { ...result, svg: laidOut(result.container, "stacked-columns") };
  }

  // A segment's path: its top and bottom y and its corner radius.
  function extent(path: Element) {
    const d = path.getAttribute("d") ?? "";
    const bottom = Number(/^M[\d.]+,([\d.]+)/.exec(d)?.[1]);
    const top = Math.min(...[...d.matchAll(/V([\d.]+)/g)].map((m) => Number(m[1])), ...[...d.matchAll(/A[\d.]+,[\d.]+ 0 0 1 [\d.]+,([\d.]+)/g)].map((m) => Number(m[1])));
    const r = Number(/A([\d.]+),/.exec(d)?.[1] ?? 0);
    return { top, bottom, r };
  }

  it("stacks each slot's segments bottom first, scaled to the column, with a 2px gap and only the top rounded", () => {
    const { svg } = renderStacked();
    const stacks = svg.querySelectorAll('[data-testid="chart-stack"]');
    expect(stacks).toHaveLength(2);
    const first = [...stacks[0].querySelectorAll('[data-testid="chart-segment"]')];
    expect(first.map((p) => p.getAttribute("data-series"))).toEqual(["a", "b", "other"]);
    expect(first.map((p) => p.getAttribute("class"))).toEqual(["fill-a", "fill-b", "fill-other"]);
    // 150px tall, 12px above the plot and 22px under it: the plot is 116px
    // and its baseline at y=128. The 1200 column fills it: a 600 segment is
    // 58px, the 300 ones 29px each.
    const [a, b, other] = first.map(extent);
    expect(a.bottom).toBeCloseTo(128);
    expect(a.top).toBeCloseTo(128 - 58 + 2);
    expect(b.bottom).toBeCloseTo(128 - 58);
    expect(b.top).toBeCloseTo(128 - 87 + 2);
    expect(other.bottom).toBeCloseTo(128 - 87);
    expect(other.top).toBeCloseTo(12);
    expect([a.r, b.r, other.r]).toEqual([0, 0, 4]);
    // A zero segment draws nothing; the one left is the top, rounded.
    const second = [...stacks[1].querySelectorAll('[data-testid="chart-segment"]')];
    expect(second.map((p) => p.getAttribute("data-series"))).toEqual(["b"]);
    expect(extent(second[0])).toMatchObject({ bottom: 128, r: 4 });
    expect(extent(second[0]).top).toBeCloseTo(128 - 29);
    // No single column is drawn under a stack.
    expect(svg.querySelectorAll("rect.usage-bar-fill")).toHaveLength(0);
    expect(svg.querySelector("defs pattern#test-hatch")).not.toBeNull();
  });

  it("describes the chart and names each slot with its segments, in stack order", () => {
    const { svg } = renderStacked();
    expect(screen.getByRole("listbox", { name: "Tokens per day by model" })).toBe(svg);
    expect(svg.getAttribute("aria-describedby")).toBe("stack-description");
    expect(slots()[1].getAttribute("aria-label")).toBe(
      "Mon, Nov 30, 2026: model-a 600 tokens (50.0% · 1.00 credits); model-b 300 tokens (25.0% · 0.50 credits); Other (2) 300 tokens (25.0% · 0.10 credits); Total 1,200 tokens",
    );
    expect(slots()[0].getAttribute("aria-label")).toBe("Sun, Nov 29, 2026: No usage");
  });

  it("shows a slot's segments with their colour keys on keyboard focus, hover and a tap, one tooltip at a time", () => {
    const { svg } = renderStacked();
    // The tab stop is the first slot with a value.
    expect(slots().map((s) => s.getAttribute("tabindex"))).toEqual(["-1", "0", "-1", "-1"]);
    act(() => slots()[1].focus());
    const body = () => screen.getByTestId("chart-tip-body");
    expect([...body().querySelectorAll("dt")].map((dt) => dt.textContent)).toEqual(["model-a", "model-b", "Other (2)", "Total"]);
    expect([...body().querySelectorAll("dt .chart-key")].map((k) => k.getAttribute("class"))).toEqual([
      "chart-key fill-a",
      "chart-key fill-b",
      "chart-key fill-other",
    ]);
    expect(body().querySelector(".chart-key")?.getAttribute("aria-hidden")).toBe("true");
    fireEvent.keyDown(slots()[1], { key: "ArrowRight" });
    expect(document.activeElement).toBe(slots()[2]);
    expect(screen.getAllByTestId("chart-tip-body")).toHaveLength(1);
    expect(tipText()).toContain("Tue, Dec 1, 2026");
    fireEvent.keyDown(slots()[2], { key: "ArrowRight" });
    expect(tipText()).toContain("No usage");
    act(() => slots()[3].blur());
    // Hover and a tap show the slot under the pointer.
    fireEvent.pointerMove(svg, { pointerType: "mouse", clientX: 150 });
    expect(screen.getAllByTestId("chart-tip-body")).toHaveLength(1);
    expect(tipText()).toContain("Mon, Nov 30, 2026");
    fireEvent.pointerLeave(svg, { pointerType: "mouse" });
    fireEvent.pointerDown(svg, { pointerType: "touch", clientX: 250 });
    expect(tipText()).toContain("Tue, Dec 1, 2026");
  });

  it("leaves a single-series chart as it was: one rounded column per slot, no stacks", () => {
    const { container } = render(chart("single-columns", "Tokens per day"));
    const svg = laidOut(container, "single-columns");
    expect(svg.querySelectorAll('[data-testid="chart-stack"]')).toHaveLength(0);
    expect(svg.querySelectorAll("rect.usage-bar-fill")).toHaveLength(2);
    expect(svg.querySelector("defs")).toBeNull();
    expect(svg.hasAttribute("aria-describedby")).toBe(false);
  });
});
