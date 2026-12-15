import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent,
  type PointerEvent,
  type ReactNode,
  type RefObject,
} from "react";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";

// chartTips — how a chart's marks show their details, shared by the day/week
// columns (TimeColumns) and Spend & Budgets' bars (UsageBars), so the two
// behave alike and the rules live in one place.
//
// Every slot (a column, a bar) has details in a Flag tooltip: on mouse
// hover, on a tap, and on keyboard focus. For the keyboard and screen
// readers the chart is a listbox of its slots (the APG pattern with a roving
// tabindex): one tab stop; the arrow keys along the chart's orientation
// (left and right for columns, up and down for bars), Home and End move
// between slots, each an option whose accessible name carries the same
// details, and Escape hides the tooltip. Picking a slot only shows its
// details.
//
// The chart maps the pointer to a slot itself (slotAt), on the element that
// takes the pointer events (the surface): the options take none, so a
// slot's whole band is its target however thin its mark, and a click
// focuses the listbox rather than an option.

// Only one chart shows a slot's details at a time: a chart that opens its
// tooltip (hover, tap, focus or an arrow key) tells the others ("open"),
// which close theirs. Team Adoption's two trends sit side by side, and a
// tapped or keyboard-focused slot would otherwise keep its details open
// beside the other chart's. A chart whose tooltip closes with the mouse on
// it tells every chart where the mouse rests ("closed-under").
const tooltipOpened = new EventTarget();

// What opened a slot's details, which decides what closes them.
type ShownBy = "mouse" | "touch" | "focus";
type Shown = { slot: number; by: ShownBy };

type Focusable = HTMLElement | SVGElement;

export type ChartTips = {
  // The slot whose details show, or null.
  active: number | null;
  // The slot that takes the chart's one tab stop.
  stop: number;
  // Each option's ref, focus and blur handlers and tabindex. The option
  // that takes the tab stop is the selected one (aria-selected).
  option: (i: number) => {
    ref: (el: Focusable | null) => void;
    tabIndex: number;
    onFocus: () => void;
    onBlur: (e: { relatedTarget: EventTarget | null }) => void;
  };
  // The handlers of the element that takes the chart's pointer events and
  // its key presses (the listbox).
  surface: {
    onPointerMove: (e: PointerEvent<Element>) => void;
    onPointerDown: (e: PointerEvent<Element>) => void;
    onPointerLeave: (e: PointerEvent<Element>) => void;
    onKeyDown: (e: KeyboardEvent<Element>) => void;
  };
  // For ChartTip.
  tip: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    ref: RefObject<HTMLDivElement | null>;
    onPointerMove: (e: PointerEvent<HTMLDivElement>) => void;
    onPointerLeave: (e: PointerEvent<HTMLDivElement>) => void;
    onPointerDownOutside: (e: { target: EventTarget | null; preventDefault: () => void }) => void;
  };
};

export function useChartTips({
  count: n,
  axisId,
  firstStop,
  slotAt,
  surfaceRef,
  wrapRef,
  orientation,
}: {
  // How many slots the chart has.
  count: number;
  // Changes when the chart shows other slots (another range or grouping):
  // nothing is selected on a new axis.
  axisId: string;
  // The slot that takes the tab stop until one is focused.
  firstStop: number;
  // The slot under a point on the surface, or null.
  slotAt: (clientX: number, clientY: number) => number | null;
  // The element that takes the pointer events.
  surfaceRef: RefObject<Element | null>;
  // The chart and its tooltip anchor.
  wrapRef: RefObject<HTMLElement | null>;
  orientation: "horizontal" | "vertical";
}): ChartTips {
  const tipRef = useRef<HTMLDivElement>(null);
  const hitRefs = useRef<(Focusable | null)[]>([]);
  // The slot whose details show, and what showed them: the latest of a
  // mouse moving onto a slot, a tap, and keyboard focus. Event handlers read
  // shownRef, kept in step by setShown: two pointer events can arrive before
  // React renders the first one's update.
  const [shown, setShownState] = useState<Shown | null>(null);
  const shownRef = useRef<Shown | null>(null);
  // Where the mouse is on the tooltip, while it is.
  const onTipRef = useRef<{ x: number; y: number } | null>(null);
  const setShown = useCallback((s: Shown | null) => {
    shownRef.current = s;
    // A closed tooltip has no mouse on it.
    if (s === null) onTipRef.current = null;
    setShownState(s);
  }, []);
  // The slot under the mouse, or the one it came from while it is on the
  // tooltip. When details close with the mouse on them (this chart's or
  // another's, see mouseRestsAt), it becomes this chart's slot beneath the
  // mouse, or null, so a closed slot stays closed until the mouse moves to
  // another slot.
  const hoveredRef = useRef<number | null>(null);
  // Escape closed the keyboard slot's details: the mouse passing over the
  // chart does not bring them back; the next key or focus does.
  const escapedRef = useRef(false);
  // The slot that takes the chart's one tab stop: the last one focused, at
  // first firstStop.
  const [tabStop, setTabStop] = useState<number | null>(null);
  // A new axis starts with nothing selected.
  const [shownAxis, setShownAxis] = useState(axisId);
  if (shownAxis !== axisId) {
    setShownAxis(axisId);
    setShownState(null);
    setTabStop(null);
  }
  useLayoutEffect(() => {
    shownRef.current = null;
    hoveredRef.current = null;
    onTipRef.current = null;
    escapedRef.current = false;
    // A focused slot can outlive the axis (the slots are keyed): it keeps
    // the tab stop.
    const focused = hitRefs.current.findIndex((el) => el !== null && el === document.activeElement);
    if (focused >= 0) setTabStop(focused);
  }, [axisId]);
  // mouseRestsAt takes where the mouse rests when a tooltip closes under it.
  // A chart may be beneath (a tooltip's edge overlaps its chart's top, and on
  // a phone Team Adoption's lower trend reaches over the upper one): the slot
  // beneath stays closed as one under the mouse, and a chart not beneath
  // forgets the mouse, so the next slot it enters opens.
  const mouseRestsAt = useCallback(
    (x: number, y: number) => {
      const under = document.elementsFromPoint?.(x, y) ?? [];
      hoveredRef.current = under.some((el) => surfaceRef.current?.contains(el)) ? slotAt(x, y) : null;
    },
    [slotAt, surfaceRef],
  );
  // close hides the details: Escape, a scroll, a press outside, focus
  // leaving a keyboard slot, or another chart opening its own.
  const close = useCallback(() => {
    const p = onTipRef.current;
    if (p) tooltipOpened.dispatchEvent(new CustomEvent("closed-under", { detail: p }));
    setShown(null);
  }, [setShown]);
  const chartId = useId();
  useEffect(() => {
    const onOpened = (e: Event) => {
      if ((e as CustomEvent<string>).detail !== chartId) close();
    };
    const onClosedUnder = (e: Event) => {
      const { x, y } = (e as CustomEvent<{ x: number; y: number }>).detail;
      mouseRestsAt(x, y);
    };
    tooltipOpened.addEventListener("open", onOpened);
    tooltipOpened.addEventListener("closed-under", onClosedUnder);
    return () => {
      tooltipOpened.removeEventListener("open", onOpened);
      tooltipOpened.removeEventListener("closed-under", onClosedUnder);
    };
  }, [chartId, close, mouseRestsAt]);
  const show = (slot: number, by: ShownBy) => {
    if (by === "focus") escapedRef.current = false;
    tooltipOpened.dispatchEvent(new CustomEvent("open", { detail: chartId }));
    setShown({ slot, by });
  };
  // focusedSlot is the slot with keyboard focus, or -1.
  const focusedSlot = () => hitRefs.current.findIndex((el) => el !== null && el === document.activeElement);
  // When the mouse leaves, the details go back to the slot with keyboard
  // focus, if any and not closed with Escape.
  const settle = () => {
    const i = focusedSlot();
    if (i >= 0 && i < n && !escapedRef.current) show(i, "focus");
    else setShown(null);
  };
  const active = shown !== null && shown.slot < n ? shown.slot : null;
  const stop = tabStop !== null && tabStop < n ? tabStop : firstStop;

  const slotOf = (e: PointerEvent<Element>) => slotAt(e.clientX, e.clientY);
  const inTip = (node: EventTarget | null) => node instanceof Node && !!tipRef.current?.contains(node);
  const onPointerMove = (e: PointerEvent<Element>) => {
    const i = slotOf(e);
    if (e.pointerType === "mouse") {
      if (i === hoveredRef.current) return;
      hoveredRef.current = i;
      if (i !== null) show(i, "mouse");
      else if (shownRef.current?.by === "mouse") settle();
    } else if (e.buttons !== 0 && i !== null && i !== shownRef.current?.slot) {
      // A finger dragged along the chart moves along the slots.
      show(i, "touch");
    }
  };
  const onPointerDown = (e: PointerEvent<Element>) => {
    const i = slotOf(e);
    if (e.pointerType === "mouse") {
      // A click brings back details closed with Escape.
      if (i !== null) show(i, "mouse");
      return;
    }
    if (i !== null) show(i, "touch");
    else setShown(null);
  };
  const onPointerLeave = (e: PointerEvent<Element>) => {
    // A finger lifting also "leaves": a tapped slot stays until a tap
    // elsewhere. The mouse may move onto the details themselves, which keep
    // the slot they came from.
    if (e.pointerType !== "mouse" || inTip(e.relatedTarget)) return;
    hoveredRef.current = null;
    if (shownRef.current?.by === "mouse") settle();
  };
  const onTipPointerMove = (e: PointerEvent<HTMLDivElement>) => {
    // Not on a tooltip already closed and about to unmount.
    if (e.pointerType === "mouse" && shownRef.current !== null) onTipRef.current = { x: e.clientX, y: e.clientY };
  };
  const onTipPointerLeave = (e: PointerEvent<HTMLDivElement>) => {
    if (e.pointerType !== "mouse") return;
    onTipRef.current = null;
    // Back onto the chart: the slot under the mouse decides.
    if (e.relatedTarget instanceof Node && wrapRef.current?.contains(e.relatedTarget)) return;
    hoveredRef.current = null;
    if (shownRef.current?.by === "mouse") settle();
  };
  const [nextKey, prevKey] = orientation === "horizontal" ? ["ArrowRight", "ArrowLeft"] : ["ArrowDown", "ArrowUp"];
  const onKeyDown = (e: KeyboardEvent<Element>) => {
    // Alt+Left (Back), Ctrl+Home and the like stay the browser's.
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    // The slot the key is pressed on. The listbox itself takes focus only
    // from a click; its first arrow key goes to the tab stop.
    const on = hitRefs.current.findIndex((el) => el !== null && el === e.target);
    if (on < 0 && (e.target !== e.currentTarget || n === 0)) return;
    const from = on >= 0 ? on : stop;
    let next: number;
    switch (e.key) {
      case nextKey:
        next = on < 0 ? from : Math.min(n - 1, from + 1);
        break;
      case prevKey:
        next = on < 0 ? from : Math.max(0, from - 1);
        break;
      case "Home":
        next = 0;
        break;
      case "End":
        next = n - 1;
        break;
      case "Escape":
        escapedRef.current = true;
        close();
        return;
      default:
        return;
    }
    e.preventDefault();
    // Shown here as well: focus() on the slot that already has focus (an
    // arrow key at either end, after Escape) fires no focus event.
    show(next, "focus");
    hitRefs.current[next]?.focus();
  };

  return {
    active,
    stop,
    option: (i) => ({
      ref: (el) => {
        hitRefs.current[i] = el;
      },
      tabIndex: i === stop ? 0 : -1,
      onFocus: () => {
        setTabStop(i);
        show(i, "focus");
      },
      onBlur: (e) => {
        // Focus moving to another slot shows that one instead.
        if (hitRefs.current.some((el) => el !== null && el === e.relatedTarget)) return;
        if (shownRef.current?.by === "focus") close();
      },
    }),
    surface: { onPointerMove, onPointerDown, onPointerLeave, onKeyDown },
    tip: {
      open: active !== null,
      onOpenChange: (open) => {
        // Radix closes on Escape, a press outside the tooltip (a press
        // inside the chart is a tap on a slot instead), a scroll, or
        // another tooltip opening. A slot with keyboard focus keeps its
        // details: focusing it can scroll the page, and Escape there is
        // handled by onKeyDown.
        if (open) return;
        if (shownRef.current?.by === "focus" && focusedSlot() >= 0) return;
        close();
      },
      ref: tipRef,
      onPointerMove: onTipPointerMove,
      onPointerLeave: onTipPointerLeave,
      onPointerDownOutside: (e) => {
        if (wrapRef.current?.contains(e.target as Node)) e.preventDefault();
      },
    },
  };
}

// ChartTip holds a chart's tooltip: `children` (the chart, or just its
// anchor) must render the ChartTipAnchor of the active slot, and `content`
// is that slot's details. The chart opens and closes the tooltip itself, so
// Radix's own hover handling (and its grace area toward the trigger) is off.
// sideOffset is the gap between the anchor and the tooltip (Flag's default
// unless given): the pointer must cross it from the slot to the details, so
// a chart whose gap would lie over another slot closes it.
export function ChartTip({
  tips,
  content,
  side = "top",
  align = "center",
  sideOffset,
  children,
}: {
  tips: ChartTips;
  content: ReactNode;
  side?: "top" | "bottom";
  align?: "start" | "center";
  sideOffset?: number;
  children: ReactNode;
}) {
  const { tip } = tips;
  return (
    <TooltipProvider delayDuration={0} disableHoverableContent>
      <Tooltip open={tip.open} onOpenChange={tip.onOpenChange}>
        {children}
        {tip.open ? (
          <TooltipContent
            side={side}
            align={align}
            {...(sideOffset === undefined ? {} : { sideOffset })}
            collisionPadding={8}
            className="chart-tip max-w-[min(20rem,calc(100vw-1rem))]"
            data-testid="chart-tip"
            ref={tip.ref}
            onPointerMove={tip.onPointerMove}
            onPointerLeave={tip.onPointerLeave}
            onPointerDownOutside={tip.onPointerDownOutside}
          >
            {content}
          </TooltipContent>
        ) : null}
      </Tooltip>
    </TooltipProvider>
  );
}

// ChartTipAnchor is where the active slot's tooltip points: a box laid over
// the slot that takes no pointer events. Give each slot's anchor its own
// key: a new element makes Radix place the tooltip at once, where a moved
// one is noticed a frame or more later, so the tooltip could show one
// slot's details over the previous slot.
export function ChartTipAnchor({ style }: { style: CSSProperties }) {
  return (
    <TooltipTrigger asChild>
      <span aria-hidden="true" className="chart-tip-anchor" style={style} />
    </TooltipTrigger>
  );
}
