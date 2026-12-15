import { t as tr } from "@/app/lib/i18n";
import { useCallback, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { GRID_LABEL_GAP, dateTicks, type TimeUnit } from "./chartAxis";
import { ChartTip, ChartTipAnchor, useChartTips } from "./chartTips";

// TimeColumns — the day/week column chart shared by Spend & Budgets (grouped
// by day or week), Team Adoption's two daily trends and the Models & Cost
// model mix: one thin column per slot from a zero baseline, gridline values
// in a left gutter, and date labels under the axis. Given `segments`, a
// column is a stack of them (the model mix): bottom first, each in its own
// fill, a 2px surface gap between two, and only the top one rounded.
//
// It draws at one viewBox unit per CSS pixel: the chart measures its own
// width, so axis text stays one size, and dateTicks fits as many date labels
// as that width holds in the interface language (#2105 QA: the axis had only
// the window's first and last dates, so a column's day could not be read).
//
// Every slot has details (its date and figures, or "No usage") in a Flag
// tooltip: on mouse hover, on a tap, and on keyboard focus. For the keyboard
// and screen readers the chart is a horizontal listbox of its slots (the
// APG pattern with a roving tabindex): one tab stop, the left and right
// arrow keys, Home and End move between slots, each an option whose
// accessible name carries the same details, and Escape hides the tooltip.
// Picking a slot only shows its details. The tooltip only repeats what the
// page's table (Spend & Budgets) or the slot's accessible name already
// gives. How a slot's details open and close is chartTips.tsx, shared with
// Spend & Budgets' bars.

export type SlotFigure = {
  label: string;
  value: string;
  // What a screen reader says for the value when the visible text is a
  // symbol (the "—" of a figure that was not recorded).
  spoken?: string;
  // A short line under the value: a split of it, or why it is missing.
  sub?: string;
  // The class of a colour key drawn before the label: the figure's segment
  // in a stacked column, so the tooltip ties each row to its fill.
  swatch?: string;
};

// ColumnSegment is one part of a stacked column: its value, the class that
// fills it, and the series it belongs to (stable across slots; tests and
// the page's legend name it).
export type ColumnSegment = {
  series: string;
  value: number;
  className: string;
};

export type SlotDetails = {
  // The slot's day, or its week as a range.
  title: string;
  // null: nothing was recorded in this slot.
  figures: SlotFigure[] | null;
};

// slotSummary is a slot's accessible name: its date and every figure, in
// the order the tooltip shows them.
export function slotSummary(d: SlotDetails): string {
  if (d.figures === null) return `${d.title}: ${tr("No usage")}`;
  const parts = d.figures.map((f) => {
    const value = `${f.label} ${f.spoken ?? f.value}`;
    return f.sub ? `${value} (${f.sub})` : value;
  });
  return `${d.title}: ${parts.join("; ")}`;
}

// SlotDetailsView is the tooltip body: the date, then each figure with its
// value leading.
export function SlotDetailsView({ details }: { details: SlotDetails }) {
  return (
    <div className="chart-tip-body" data-testid="chart-tip-body">
      <p className="chart-tip-title">{details.title}</p>
      {details.figures === null ? (
        <p className="chart-tip-empty">{tr("No usage")}</p>
      ) : (
        <dl className="chart-tip-figures">
          {details.figures.map((f) => (
            <div key={f.label} className="chart-tip-figure">
              {f.swatch ? (
                <dt className="chart-tip-keyed">
                  <span aria-hidden="true" className={`chart-key ${f.swatch}`} />
                  <span>{f.label}</span>
                </dt>
              ) : (
                <dt>{f.label}</dt>
              )}
              <dd className="chart-tip-value">
                {f.spoken ? (
                  <>
                    <span aria-hidden="true">{f.value}</span>
                    <span className="sr-only">{f.spoken}</span>
                  </>
                ) : (
                  f.value
                )}
              </dd>
              {f.sub ? <dd className="chart-tip-sub">{f.sub}</dd> : null}
            </div>
          ))}
        </dl>
      )}
    </div>
  );
}

// useMeasuredWidth is the element's content width in whole px, kept current
// as it resizes; `fallback` until it has one (before layout, and in jsdom).
function useMeasuredWidth(ref: RefObject<HTMLElement | null>, fallback: number): number {
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const measure = () => setWidth(Math.floor(el.clientWidth));
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [ref]);
  return width > 0 ? width : fallback;
}

// The surface gap between two segments of a stacked column.
const SEGMENT_GAP = 2;

// topRoundedBar is the path of a bar rounded r at its two top corners and
// square at the baseline.
function topRoundedBar(x: number, top: number, w: number, bottom: number, r: number): string {
  return `M${x},${bottom}V${top + r}A${r},${r} 0 0 1 ${x + r},${top}H${x + w - r}A${r},${r} 0 0 1 ${x + w},${top + r}V${bottom}Z`;
}

// StackedColumn draws one slot's segments bottom first, scaled to the
// column's height: a column with a value is at least 1px tall, as a single
// column is. Each segment but the top one gives its top 2px to the gap; a
// segment smaller than that leaves only the gap (its figures stay in the
// slot's details).
function StackedColumn({
  segments,
  x,
  width,
  baseline,
  height,
}: {
  segments: readonly ColumnSegment[];
  x: number;
  width: number;
  baseline: number;
  height: number;
}) {
  const parts = segments.filter((seg) => seg.value > 0);
  const total = parts.reduce((sum, seg) => sum + seg.value, 0);
  if (!(total > 0) || !(height > 0)) return null;
  // Each part's extent, bottom up: it starts where the one below ends.
  const below = parts.map((_, k) => parts.slice(0, k).reduce((sum, seg) => sum + seg.value, 0));
  return (
    <g className="chart-stack" data-testid="chart-stack">
      {parts.map((seg, k) => {
        const segBottom = baseline - (below[k] / total) * height;
        const segTop = baseline - ((below[k] + seg.value) / total) * height;
        const last = k === parts.length - 1;
        const drawnTop = last ? segTop : segTop + SEGMENT_GAP;
        if (segBottom - drawnTop <= 0) return null;
        const r = last ? Math.min(4, width / 2, segBottom - drawnTop) : 0;
        return (
          <path
            key={seg.series}
            d={topRoundedBar(x, drawnTop, width, segBottom, r)}
            className={seg.className}
            data-testid="chart-segment"
            data-series={seg.series}
          />
        );
      })}
    </g>
  );
}

export function TimeColumns({
  className,
  label,
  keys,
  unit,
  values,
  details,
  max,
  gridValues,
  gridLabel,
  padLeft,
  height,
  padTop,
  maxBarWidth,
  fallbackWidth,
  segments,
  defs,
  describedBy,
}: {
  // The <svg>'s class (its CSS and the tests find the chart by it).
  className: string;
  // The chart's accessible name: what it shows, over which dates.
  label: string;
  // One per slot, in order: the slot's UTC day, or the Monday of its week.
  keys: readonly string[];
  unit: TimeUnit;
  // Each slot's charted value; null draws no column (an empty slot).
  values: readonly (number | null)[];
  details: readonly SlotDetails[];
  // The value at the top of the plot.
  max: number;
  gridValues: readonly number[];
  gridLabel: (v: number) => string;
  // The gutter left of the first slot that holds the gridline values.
  padLeft: number;
  height: number;
  // Room above the plot for the top gridline's value.
  padTop: number;
  maxBarWidth: number;
  fallbackWidth: number;
  // Each slot's stack, bottom first (null or absent: the single column of
  // `values`). A slot's value is then its stack's total.
  segments?: readonly (readonly ColumnSegment[] | null)[];
  // <defs> a segment's fill refers to (a hatch pattern).
  defs?: ReactNode;
  // The id of the element that describes the chart (what a stack holds).
  describedBy?: string;
}) {
  const wrapRef = useRef<HTMLDivElement>(null);
  const svgRef = useRef<SVGSVGElement>(null);
  const W = useMeasuredWidth(wrapRef, fallbackWidth);
  const H = height;
  const n = keys.length;
  // Under the baseline: a 4px tick mark, then the date labels.
  const padBottom = 22;
  const plotH = H - padTop - padBottom;
  const band = (W - padLeft) / Math.max(n, 1);
  const barW = Math.min(Math.max(band - 2, 1), maxBarWidth); // 2px surface gap
  const y = (v: number) => padTop + plotH - (v / max) * plotH;
  const baseline = y(0);
  const ticks = useMemo(() => dateTicks({ keys, unit, plotLeft: padLeft, band, width: W }), [keys, unit, padLeft, band, W]);
  const summaries = useMemo(() => details.map(slotSummary), [details]);

  // The slots' details: hover, tap and keyboard (chartTips.tsx).
  const firstWithValue = values.findIndex((v) => v !== null && v > 0);
  // slotAtX maps a pointer's x to the slot under it: the whole band of a
  // slot, over the chart's full height, is its target, however thin its
  // column.
  const slotAtX = useCallback(
    (clientX: number): number | null => {
      const r = svgRef.current?.getBoundingClientRect();
      if (!r || !(r.width > 0) || n === 0) return null;
      const x = ((clientX - r.left) * W) / r.width;
      if (x < padLeft || x > W) return null;
      return Math.min(n - 1, Math.max(0, Math.floor((x - padLeft) / band)));
    },
    [W, padLeft, band, n],
  );
  const tips = useChartTips({
    count: n,
    // A new axis (another range or grouping) starts with nothing selected.
    axisId: `${unit}:${keys[0] ?? ""}:${n}`,
    firstStop: Math.max(firstWithValue, 0),
    slotAt: slotAtX,
    surfaceRef: svgRef,
    wrapRef,
    orientation: "horizontal",
  });
  const { active, stop } = tips;

  return (
    <div className="time-columns" ref={wrapRef}>
      <svg
        ref={svgRef}
        className={className}
        role="listbox"
        aria-orientation="horizontal"
        aria-label={label}
        aria-describedby={describedBy}
        // Focusable for the listbox role; Tab reaches its options instead.
        tabIndex={-1}
        viewBox={`0 0 ${W} ${H}`}
        width="100%"
        height={H}
        {...tips.surface}
      >
        {defs ? <defs>{defs}</defs> : null}
        <g aria-hidden="true">
          {/* Gridline values sit in the gutter left of the plot: drawn at the
              right edge they covered the newest columns. */}
          {gridValues.map((v) => (
            <g key={v}>
              <line x1={padLeft} y1={y(v)} x2={W} y2={y(v)} className="usage-grid" />
              <text
                x={padLeft - GRID_LABEL_GAP}
                y={y(v)}
                textAnchor="end"
                dominantBaseline="middle"
                className="usage-axis-text"
                data-testid="usage-grid-label"
              >
                {gridLabel(v)}
              </text>
            </g>
          ))}
          {active !== null ? (
            <rect
              x={padLeft + active * band}
              y={padTop}
              width={band}
              height={plotH}
              className="chart-slot-band"
              data-testid="chart-slot-band"
            />
          ) : null}
          <line x1={padLeft} y1={baseline} x2={W} y2={baseline} className="usage-grid usage-grid-baseline" />
          {values.map((v, i) => {
            if (v === null) return null;
            const h = Math.max((v / max) * plotH, v > 0 ? 1 : 0);
            const stack = segments?.[i];
            if (stack) {
              return (
                <StackedColumn
                  key={keys[i]}
                  segments={stack}
                  x={padLeft + i * band + (band - barW) / 2}
                  width={barW}
                  baseline={baseline}
                  height={h}
                />
              );
            }
            return (
              <rect
                key={keys[i]}
                x={padLeft + i * band + (band - barW) / 2}
                y={baseline - h}
                width={barW}
                height={h}
                rx={Math.min(4, barW / 2, h)}
                className="usage-bar-fill"
              />
            );
          })}
          {ticks.map((tick) => {
            const center = padLeft + (tick.index + 0.5) * band;
            return (
              <g key={keys[tick.index]}>
                <line x1={center} y1={baseline} x2={center} y2={baseline + 4} className="usage-tick" />
                <text
                  x={tick.x}
                  y={H - 4}
                  textAnchor="middle"
                  className="usage-axis-text"
                  data-testid="chart-x-tick"
                  data-slot={keys[tick.index]}
                >
                  {tick.label}
                </text>
              </g>
            );
          })}
        </g>
        {keys.map((key, i) => (
          <rect
            key={key}
            {...tips.option(i)}
            x={padLeft + i * band}
            y={padTop}
            width={band}
            height={plotH}
            className="chart-slot-hit"
            role="option"
            aria-selected={i === stop}
            aria-label={summaries[i]}
            data-slot={key}
          />
        ))}
      </svg>
      <ChartTip tips={tips} content={active !== null ? <SlotDetailsView details={details[active]} /> : null}>
        {/* One anchor per slot (see ChartTipAnchor). */}
        <ChartTipAnchor
          key={active ?? -1}
          style={{ left: padLeft + (active ?? 0) * band, top: padTop, width: band, height: plotH }}
        />
      </ChartTip>
    </div>
  );
}
