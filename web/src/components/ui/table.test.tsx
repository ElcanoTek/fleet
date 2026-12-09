import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./table";

// The pinned column's layout is measured in a real browser
// (e2e/mocked/table-pinned-column.spec.ts); this pins the markup the CSS
// relies on and the scroll state the component reports.

function PinnedTable({ scrollLabel }: { scrollLabel?: string }) {
  return (
    <Table pinnedColumn scrollLabel={scrollLabel} data-testid="t">
      <TableHeader>
        <TableRow>
          <TableHead pinned>Name</TableHead>
          <TableHead>Cost</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        <TableRow>
          <TableCell pinned title="qa-live · key_1">
            qa-live · key_1
          </TableCell>
          <TableCell>1 credit</TableCell>
        </TableRow>
      </TableBody>
    </Table>
  );
}

// sizeBox gives the jsdom box the widths a browser would lay out, then fires
// the scroll event the component listens to.
function sizeBox(box: HTMLElement, { scrollWidth, clientWidth, scrollLeft }: Record<string, number>) {
  Object.defineProperty(box, "scrollWidth", { configurable: true, value: scrollWidth });
  Object.defineProperty(box, "clientWidth", { configurable: true, value: clientWidth });
  Object.defineProperty(box, "scrollLeft", { configurable: true, value: scrollLeft });
  act(() => {
    fireEvent.scroll(box);
  });
}

describe("Table pinned column", () => {
  it("marks the pinned head and cells and wraps a pinned cell's content for its width limits", () => {
    render(<PinnedTable />);
    const head = screen.getByRole("columnheader", { name: "Name" });
    expect(head).toHaveAttribute("data-pinned", "true");
    expect(screen.getByRole("columnheader", { name: "Cost" })).not.toHaveAttribute("data-pinned");

    // A pinned value the cell keeps on one line (the default) stays on one
    // line up to the column's cap, and wraps beyond it (globals.css).
    const cell = screen.getByRole("cell", { name: "qa-live · key_1" });
    expect(cell).toHaveAttribute("data-pinned", "line");
    expect(cell).toHaveAttribute("title", "qa-live · key_1");
    const inner = cell.firstElementChild;
    expect(inner).toHaveAttribute("data-slot", "table-cell-pin");
    expect(inner).toHaveTextContent("qa-live · key_1");

    const plain = screen.getByRole("cell", { name: "1 credit" });
    expect(plain.querySelector('[data-slot="table-cell-pin"]')).toBeNull();
  });

  it("keeps a whitespace-normal pinned cell wrapping between words", () => {
    render(
      <Table pinnedColumn>
        <TableBody>
          <TableRow>
            <TableCell pinned className="whitespace-normal">
              qa-live · key_9b09f8a6efef43ee
            </TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    const cell = screen.getByRole("cell", { name: "qa-live · key_9b09f8a6efef43ee" });
    expect(cell).toHaveAttribute("data-pinned", "wrap");
    expect(cell).not.toHaveClass("whitespace-nowrap");
    expect(cell.firstElementChild).toHaveAttribute("data-slot", "table-cell-pin");
  });

  it("is a focusable, labelled group only while the table is wider than its box", () => {
    render(<PinnedTable scrollLabel="Usage, scrolls sideways" />);
    const box = screen.getByTestId("t").parentElement as HTMLElement;
    expect(box).toHaveAttribute("data-pinned-column", "true");
    // It fits: no dead tab stop.
    expect(box).not.toHaveAttribute("role");
    expect(box).not.toHaveAttribute("tabindex");

    sizeBox(box, { scrollWidth: 900, clientWidth: 300, scrollLeft: 0 });
    expect(screen.getByRole("group", { name: "Usage, scrolls sideways" })).toBe(box);
    expect(box).toHaveAttribute("tabindex", "0");
    expect(box).not.toHaveAttribute("data-scrolled");

    sizeBox(box, { scrollWidth: 300, clientWidth: 300, scrollLeft: 0 });
    expect(box).not.toHaveAttribute("role");
  });

  it("reports rows scrolled under the pinned column, from either start edge", () => {
    render(<PinnedTable />);
    const box = screen.getByTestId("t").parentElement as HTMLElement;
    sizeBox(box, { scrollWidth: 900, clientWidth: 300, scrollLeft: 120 });
    expect(box).toHaveAttribute("data-scrolled", "true");
    sizeBox(box, { scrollWidth: 900, clientWidth: 300, scrollLeft: 0 });
    expect(box).not.toHaveAttribute("data-scrolled");
    // A right-to-left box counts scrollLeft down from zero.
    sizeBox(box, { scrollWidth: 900, clientWidth: 300, scrollLeft: -120 });
    expect(box).toHaveAttribute("data-scrolled", "true");
  });

  it("shows nothing scrolled under a later pinned column until the columns before it have scrolled away", () => {
    render(
      <Table pinnedColumn data-testid="t">
        <TableHeader>
          <TableRow>
            <TableHead>#</TableHead>
            <TableHead pinned>User</TableHead>
          </TableRow>
        </TableHeader>
      </Table>,
    );
    const table = screen.getByTestId("t");
    const box = table.parentElement as HTMLElement;
    const rank = screen.getByRole("columnheader", { name: "#" });
    // The rank column is 80px wide from the table's start edge; scrolled by
    // 60px the table's start is 60px out of view.
    const rect = (left: number, width: number) => ({ left, right: left + width, width }) as DOMRect;
    table.getBoundingClientRect = () => rect(-60, 900);
    rank.getBoundingClientRect = () => rect(-60, 80);
    sizeBox(box, { scrollWidth: 900, clientWidth: 300, scrollLeft: 60 });
    expect(box).not.toHaveAttribute("data-scrolled");
    table.getBoundingClientRect = () => rect(-120, 900);
    rank.getBoundingClientRect = () => rect(-120, 80);
    sizeBox(box, { scrollWidth: 900, clientWidth: 300, scrollLeft: 120 });
    expect(box).toHaveAttribute("data-scrolled", "true");
  });

  it("keeps a table without a pinned column a region whenever it has a scroll label", () => {
    render(
      <Table scrollLabel="Sweep" data-testid="t">
        <TableBody>
          <TableRow>
            <TableCell>x</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    const box = screen.getByRole("region", { name: "Sweep" });
    expect(box).toHaveAttribute("tabindex", "0");
    expect(box).not.toHaveAttribute("data-pinned-column");
    expect(screen.getByRole("cell", { name: "x" }).firstElementChild).toBeNull();
  });
});
