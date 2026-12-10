import type * as React from "react"

// A row or a card that opens something is not itself a control: the one link
// or button that names it, marked `data-row-primary`, is (TableRow in
// components/ui/table.tsx says why). clickRowPrimary, the row's or the card's
// onClick, hands a pointer click anywhere else on it to that control, so the
// whole row stays a click target.
//
// - A click on another control in the row (a tag chip, Delete, a link in a
//   cell) belongs to that control and is left alone, as is the primary
//   control's own click.
// - A click that ends a drag which selected some of the row's text opens
//   nothing.
// - The primary control takes the focus first (without scrolling), as a click
//   on it would have given it: a dialog it opens then returns the focus to it
//   on close, not to whatever box held the focus around the row.
// - Limitation: the hand-off is a plain click. A modifier (Ctrl or Cmd to
//   open a link primary in a new tab, Shift for a new window) and a middle
//   click are not carried over; they work on the primary control itself.

// The elements a click on a row leaves alone: a click on one of them is its.
const ROW_CONTROLS =
  'a[href], button, input, select, textarea, label, summary, [role="button"], [role="link"], [tabindex]:not([tabindex="-1"])'

let handingOff = false

// isRowHandOff is true while clickRowPrimary's own click on the primary
// control is being dispatched. That click bubbles back up through the row; a
// row's onClick that is not clickRowPrimary checks this so it runs once per
// press of the pointer, not twice.
export function isRowHandOff(): boolean {
  return handingOff
}

export function clickRowPrimary(event: React.MouseEvent<HTMLElement>): void {
  if (handingOff) return
  const row = event.currentTarget
  const target = event.target instanceof Element ? event.target : null
  const control = target?.closest(ROW_CONTROLS)
  if (control && control !== row && row.contains(control)) return
  const selection = window.getSelection()
  if (
    selection &&
    !selection.isCollapsed &&
    selection.toString().trim() !== "" &&
    row.contains(selection.anchorNode)
  ) {
    return
  }
  const primary = row.querySelector<HTMLElement>("[data-row-primary]")
  if (!primary) return
  primary.focus({ preventScroll: true })
  handingOff = true
  try {
    primary.click()
  } finally {
    handingOff = false
  }
}
