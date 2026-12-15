import { t as tr } from "@/app/lib/i18n";
import { useCallback, useId, useMemo, useRef, type CSSProperties } from "react";
import type { UsageReport } from "@/app/shared/lib/orchestratorApi";
import { ChartTip, ChartTipAnchor, useChartTips } from "./chartTips";
import { SlotDetailsView } from "./TimeColumns";
import { CacheNotRecorded } from "./usageCache";
import { fmtMeasure, usageBarRows, type BarSplit, type PreviousUsage, type UsageMeasure } from "./usageBars";

// UsageBars — Spend & Budgets' horizontal bars for the entity groupings
// (user, API key, project, model): sorted, longest first, the tail past
// MAX_BARS folded into "Other (n)" (the table below still lists every
// bucket). One hue; on the cost and tokens measures each bar is two stacked
// parts, tasks then chat, in two tones of it named by the legend above (so
// colour is never the only cue), with a 2px surface gap between them. The
// value at the tip is the row's total, with its share of the range's total
// (usageBars.ts says what each figure means).
//
// Each bar's details (change against the previous period, rank, an
// efficiency figure) show in a Flag tooltip on hover, a tap and keyboard
// focus, and are in its accessible name: the chart is a vertical listbox,
// one tab stop, the up and down arrow keys, Home and End, Escape to hide
// the details (chartTips.tsx, shared with the day/week columns).

export function UsageBars({
  report,
  measure,
  previous,
}: {
  report: UsageReport;
  measure: UsageMeasure;
  previous: PreviousUsage;
}) {
  const rows = useMemo(() => usageBarRows(report, measure, previous), [report, measure, previous]);
  const split = measure !== "cache";
  const max = measure === "cache" ? 100 : Math.max(...rows.map((r) => r.value), 0) || 1;
  const wrapRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const rowRefs = useRef<(HTMLElement | null)[]>([]);
  const n = rows.length;
  // slotAt maps a pointer to the bar under it: a bar's row and half the gap
  // to each neighbour, across the chart's width, so the gaps hold no dead
  // band.
  const slotAt = useCallback(
    (clientX: number, clientY: number): number | null => {
      const list = listRef.current?.getBoundingClientRect();
      if (!list || clientX < list.left || clientX > list.right || n === 0) return null;
      const boxes = rowRefs.current.slice(0, n).map((el) => el?.getBoundingClientRect());
      if (boxes.some((b) => b === undefined)) return null;
      const r = boxes as DOMRect[];
      if (clientY < r[0].top || clientY > r[n - 1].bottom) return null;
      for (let i = 0; i < n - 1; i++) if (clientY < (r[i].bottom + r[i + 1].top) / 2) return i;
      return n - 1;
    },
    [n],
  );
  const tips = useChartTips({
    count: n,
    // Another grouping, measure or range lays out other bars: nothing is
    // selected then.
    axisId: `${report.group_by}:${measure}:${rows.map((r) => r.id).join("\u0000")}`,
    firstStop: 0,
    slotAt,
    surfaceRef: listRef,
    wrapRef,
    orientation: "vertical",
  });
  const { active, stop } = tips;
  const legendId = useId();
  const measureLabel = measure === "cost" ? tr("Cost") : measure === "cache" ? tr("Cache hit %") : tr("Tokens");

  return (
    <div className="usage-bars-chart">
      {split ? (
        // The keys are for the eye; the listbox is described by the
        // sentence, whole in every language.
        <p className="usage-bars-legend" data-testid="usage-bars-legend">
          <span className="sr-only" id={legendId}>
            {tr("Each bar is split into tasks and chat")}
          </span>
          <span aria-hidden="true" className="usage-bars-legend-item">
            <span className="chart-key usage-split-task" />
            {tr("Tasks")}
          </span>{" "}
          <span aria-hidden="true" className="usage-bars-legend-item">
            <span className="chart-key usage-split-chat" />
            {tr("Chat")}
          </span>
        </p>
      ) : null}
      {/* The chart for closing the details: the bars, not the legend (a tap
          there is a tap outside). */}
      <div ref={wrapRef}>
        <ChartTip
          tips={tips}
          align="start"
          // The details start at the row's top edge, so the mouse goes from
          // the row straight onto them, over no other bar.
          sideOffset={0}
          content={active !== null ? <SlotDetailsView details={rows[active].details} /> : null}
        >
          <div
            ref={listRef}
            className="usage-bars"
            data-testid="usage-bars"
            role="listbox"
            aria-orientation="vertical"
            aria-label={tr("{0}, largest first", [measureLabel])}
            aria-describedby={split ? legendId : undefined}
            // Focusable for the listbox role; Tab reaches its options instead.
            tabIndex={-1}
            {...tips.surface}
          >
            {rows.map((r, i) => {
              const option = tips.option(i);
              const pct = (Math.max(0, r.value) / max) * 100;
              return (
                <div
                  key={r.id}
                  {...option}
                  ref={(el) => {
                    option.ref(el);
                    rowRefs.current[i] = el;
                  }}
                  role="option"
                  aria-selected={i === stop}
                  aria-label={r.label}
                  className="usage-bar-row"
                  data-testid="usage-bar-row"
                  data-row={r.id}
                  data-active={i === active ? "" : undefined}
                >
                  {/* The spaces between the parts keep the row's text apart for
                      a screen reader and a label-in-name check; a grid does not
                      lay them out. */}
                  <span className="usage-bar-name">
                    {r.name}
                  </span>{" "}
                  <span className="usage-bar-track">{r.value > 0 ? <BarFill pct={pct} split={r.split} /> : null}</span>{" "}
                  <span className="usage-bar-value" data-testid="usage-bar-value">
                    {r.notRecorded ? (
                      <CacheNotRecorded />
                    ) : (
                      <>
                        {fmtMeasure(r.value, measure)}
                        {r.share !== null ? <span className="usage-bar-share"> · {r.share}</span> : null}
                      </>
                    )}
                  </span>
                  {/* The details point at the bar's end from above its whole
                      row (name and value included, on a phone's two lines),
                      so they never cover the bar or its figures. */}
                  {i === active ? <ChartTipAnchor style={{ left: `${Math.min(pct, 100)}%`, top: 0, width: 0, height: "100%" }} /> : null}
                </div>
              );
            })}
          </div>
        </ChartTip>
      </div>
    </div>
  );
}

// BarFill is a bar's length: one part (the cache measure), or its tasks
// part then its chat part with a 2px surface gap between them. A part with
// a value keeps at least 1px, so a sliver stays visible.
function BarFill({ pct, split }: { pct: number; split: BarSplit | null }) {
  const parts = split
    ? ([
        ["task", split.task],
        ["chat", split.chat],
      ] as const).filter(([, v]) => v > 0)
    : [];
  const whole = parts.reduce((s, [, v]) => s + v, 0);
  // The parts and the gap between them need room even on the shortest bar.
  const least = parts.length > 1 ? 4 : 2;
  const style: CSSProperties = { width: `max(${least}px, ${pct}%)` };
  if (parts.length === 0) {
    return (
      <span className="usage-bar-stack" style={style}>
        <span className="usage-bar-seg usage-bar-single" data-testid="usage-bar-seg" />
      </span>
    );
  }
  return (
    <span className="usage-bar-stack" style={style}>
      {parts.map(([part, v]) => (
        <span
          key={part}
          className={`usage-bar-seg usage-split-${part}`}
          data-testid="usage-bar-seg"
          data-part={part}
          style={{ flexGrow: v / whole }}
        />
      ))}
    </span>
  );
}
