import * as React from "react"

import { clickRowPrimary, isRowHandOff } from "@/lib/clickRowPrimary"
import { cn } from "@/lib/utils"

// Flag COMPONENTS.md "Tables and List Rows": bordered, radius-md wrapper;
// uppercase caption-size muted head; 0.625rem cells; tabular figures; row
// hover only for clickable rows (pass `interactive`, and see TableRow for the
// one control such a row needs). Pass `scrollLabel` when a table may overflow
// horizontally so keyboard users can focus and scroll the region without
// turning static tables into dead tab stops. Tier A: .table-wrap > table,
// tr.is-interactive.
//
// Pinned column (a fleet addition to upstream to Flag): a wide table whose
// rows are named by one column passes `pinnedColumn` here and `pinned` on that
// column's TableHead and TableCells. When the table is wider than its box and
// scrolls sideways, that column stays at the start edge (left, or right in a
// right-to-left page) over an opaque background while the other columns scroll
// under it, and a shade along its edge shows that columns are hidden under it.
// The column is capped to a share of the box, so on a phone it cannot take the
// screen, and nothing in it is cut short, so all of it stays readable on a
// touch screen too. A pinned cell keeps its own wrapping within that cap: a
// value the cell keeps on one line (the default: a date, an email, a title)
// stays on one line up to the cap and wraps beyond it; in a cell given the
// plain `whitespace-normal` class (or another plain `whitespace-*` class) it
// wraps between words as before. A responsive, important or arbitrary
// white-space class is not seen, and the value would be kept on one line up
// to the cap. Pinning never
// makes the column wider than it was, so a table that fitted still fits.
// Do not give a pinned cell `truncate` or
// `overflow-hidden`: the cell itself must not clip, or the edge shade goes
// with it. Pin one column only, and not a checkbox column (the checkbox
// styles below match a direct child, and a pinned cell's content sits in a
// block). The pinned cells' opaque surface mirrors the hover tint of an
// `interactive` row; a selected row's tint does not show on them. The box is
// a size container (globals.css "Pinned table column"), so it takes its width
// from its parent: do not put it in a shrink-to-fit parent (an inline-block,
// a float, a max-content grid track). With `pinnedColumn`, `scrollLabel`
// makes the box a focusable, labelled group only while it overflows.
function Table({
  className,
  containerClassName,
  scrollLabel,
  pinnedColumn = false,
  ...props
}: React.ComponentProps<"table"> & {
  containerClassName?: string
  scrollLabel?: string
  pinnedColumn?: boolean
}) {
  const containerRef = React.useRef<HTMLDivElement | null>(null)
  const sideScroll = useSideScroll(containerRef, pinnedColumn)
  let scrollRegion: React.HTMLAttributes<HTMLDivElement> | undefined
  if (scrollLabel && !pinnedColumn) {
    scrollRegion = { role: "region", "aria-label": scrollLabel, tabIndex: 0 }
  } else if (scrollLabel && sideScroll.overflows) {
    // A group, not a region: a page can hold several wide tables, and each
    // would add a landmark to a screen reader's list.
    scrollRegion = { role: "group", "aria-label": scrollLabel, tabIndex: 0 }
  }
  return (
    <div
      ref={containerRef}
      data-slot="table-container"
      data-pinned-column={pinnedColumn || undefined}
      data-scrolled={(pinnedColumn && sideScroll.scrolled) || undefined}
      {...scrollRegion}
      className={cn(
        "relative w-full overflow-x-auto rounded-md border border-border outline-none focus-visible:shadow-(--focus-ring)",
        containerClassName
      )}
    >
      <table
        data-slot="table"
        className={cn(
          "w-full caption-bottom border-collapse text-body-md tabular-nums",
          className
        )}
        {...props}
      />
    </div>
  )
}

// useSideScroll follows a table box that may scroll sideways: whether its
// content is wider than it (`overflows`) and whether any of it is scrolled
// under the pinned column (`scrolled`). scrollLeft counts from the start
// edge, and is negative in a right-to-left box, hence the absolute value.
// When the pinned column is not the first, it reaches the edge only once the
// columns before it have scrolled away, so nothing is under it before then.
function useSideScroll(
  ref: React.RefObject<HTMLDivElement | null>,
  enabled: boolean
) {
  const [state, setState] = React.useState({ overflows: false, scrolled: false })
  React.useEffect(() => {
    const box = ref.current
    if (!enabled || !box) return
    const sync = () => {
      const overflows = box.scrollWidth - box.clientWidth > 1
      const scrolled =
        overflows && Math.abs(box.scrollLeft) > pinnedStart(box) + 1
      setState((prev) =>
        prev.overflows === overflows && prev.scrolled === scrolled
          ? prev
          : { overflows, scrolled }
      )
    }
    sync()
    box.addEventListener("scroll", sync, { passive: true })
    // The box and the table in it: new rows widen the table without
    // resizing the box that scrolls it.
    const observer =
      typeof ResizeObserver === "undefined" ? null : new ResizeObserver(sync)
    observer?.observe(box)
    if (box.firstElementChild) observer?.observe(box.firstElementChild)
    return () => {
      box.removeEventListener("scroll", sync)
      observer?.disconnect()
    }
  }, [ref, enabled])
  return state
}

// pinnedStart is how far the pinned column stands from the table's start
// edge before it sticks: the far side of the column before it, which scrolls
// with the table.
function pinnedStart(box: HTMLElement): number {
  const before = box.querySelector("[data-pinned]")?.previousElementSibling
  const table = box.firstElementChild
  if (!before || !table) return 0
  const b = before.getBoundingClientRect()
  const t = table.getBoundingClientRect()
  return getComputedStyle(box).direction === "rtl" ? t.right - b.left : b.right - t.left
}

function TableHeader({ className, ...props }: React.ComponentProps<"thead">) {
  return (
    <thead
      data-slot="table-header"
      className={cn("[&_tr]:border-b", className)}
      {...props}
    />
  )
}

function TableBody({ className, ...props }: React.ComponentProps<"tbody">) {
  return (
    <tbody
      data-slot="table-body"
      className={cn("[&_tr:last-child]:border-0", className)}
      {...props}
    />
  )
}

function TableFooter({ className, ...props }: React.ComponentProps<"tfoot">) {
  return (
    <tfoot
      data-slot="table-footer"
      className={cn(
        "border-t bg-surface-inset font-semibold [&>tr]:last:border-b-0",
        className
      )}
      {...props}
    />
  )
}

// Clickable rows (a fleet addition to upstream to Flag). A row that opens
// something is not itself a control. As a <tr role="button"> it held the
// row's own controls (a tag chip, Delete) inside a button, where assistive
// technology cannot reach them (axe nested-interactive), and its name could
// never hold all the text the row shows (label-content-name-mismatch, WCAG
// 2.5.3). Instead, pass `interactive` and mark the one link or button in the
// row that names it (its title) with `data-row-primary`. That control is the
// row's keyboard stop: Tab reaches it, Enter or Space opens it, and the row is
// tinted while it has the keyboard focus. A pointer click anywhere else on the
// row is handed to it (clickRowPrimary, lib/clickRowPrimary.ts, which says
// what it leaves alone), so the whole row stays a click target. A row's own
// onClick runs once per click: not again for the click handed on, which
// bubbles back up through the row. Not a stretched pseudo-element over the
// row: a table row is not a box a positioned element can be laid over in
// every browser.
function TableRow({
  className,
  interactive = false,
  onClick,
  ...props
}: React.ComponentProps<"tr"> & { interactive?: boolean }) {
  return (
    <tr
      data-slot="table-row"
      data-interactive={interactive || undefined}
      onClick={
        interactive
          ? (event) => {
              if (isRowHandOff()) return
              onClick?.(event)
              if (!event.defaultPrevented) clickRowPrimary(event)
            }
          : onClick
      }
      className={cn(
        "border-b border-border [transition:background-color_var(--transition-fast)] data-[interactive]:cursor-pointer data-[interactive]:hover:bg-(--color-overlay-soft) data-[interactive]:has-[[data-row-primary]:focus-visible]:bg-(--color-overlay-soft) data-[interactive]:active:bg-accent data-[state=selected]:bg-accent",
        className
      )}
      {...props}
    />
  )
}

function TableHead({
  className,
  pinned = false,
  ...props
}: React.ComponentProps<"th"> & { pinned?: boolean }) {
  return (
    <th
      data-slot="table-head"
      data-pinned={pinned || undefined}
      scope="col"
      className={cn(
        "h-10 px-2.5 text-left align-middle text-caption font-normal whitespace-nowrap text-muted-foreground uppercase [&:has([role=checkbox])]:pr-0 [&>[role=checkbox]]:translate-y-[2px]",
        className
      )}
      {...props}
    />
  )
}

function TableCell({
  className,
  pinned = false,
  children,
  ...props
}: React.ComponentProps<"td"> & { pinned?: boolean }) {
  const classes = cn(
    "p-2.5 align-middle whitespace-nowrap [&:has([role=checkbox])]:pr-0 [&>[role=checkbox]]:translate-y-[2px]",
    className
  )
  // cn keeps whitespace-nowrap unless the caller gave another white-space.
  const oneLine = classes.split(/\s+/).includes("whitespace-nowrap")
  return (
    <td
      data-slot="table-cell"
      data-pinned={pinned ? (oneLine ? "line" : "wrap") : undefined}
      className={classes}
      {...props}
    >
      {/* A pinned cell's width limits are set on a block inside it: every
          browser applies min-width and max-width to a block, while on a
          table cell they are not reliably honoured. */}
      {pinned ? <div data-slot="table-cell-pin">{children}</div> : children}
    </td>
  )
}

function TableCaption({
  className,
  ...props
}: React.ComponentProps<"caption">) {
  return (
    <caption
      data-slot="table-caption"
      className={cn("my-3 text-caption text-muted-foreground", className)}
      {...props}
    />
  )
}

export {
  Table,
  TableHeader,
  TableBody,
  TableFooter,
  TableHead,
  TableRow,
  TableCell,
  TableCaption,
}
