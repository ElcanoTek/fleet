import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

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

// A clickable row is not a control: its `data-row-primary` control is, and a
// pointer click elsewhere on the row is handed to it (TableRow).
describe("Table clickable row", () => {
  function ClickableTable({
    onOpen,
    onDelete,
    interactive = true,
    onRowClick,
  }: {
    onOpen: () => void;
    onDelete: () => void;
    interactive?: boolean;
    onRowClick?: React.MouseEventHandler<HTMLTableRowElement>;
  }) {
    return (
      <Table>
        <TableBody>
          <TableRow interactive={interactive} onClick={onRowClick} data-testid="row">
            <TableCell>
              <button type="button" data-row-primary onClick={onOpen}>
                Nightly sync
              </button>
            </TableCell>
            <TableCell>scheduled</TableCell>
            <TableCell>
              <button type="button" onClick={onDelete}>
                Delete
              </button>
              <a href="#runs">Runs</a>
            </TableCell>
          </TableRow>
        </TableBody>
      </Table>
    );
  }

  it("hands a click on the row's text to its primary control, once", () => {
    const onOpen = vi.fn();
    render(<ClickableTable onOpen={onOpen} onDelete={() => {}} />);
    fireEvent.click(screen.getByText("scheduled"));
    expect(onOpen).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Nightly sync" }));
    expect(onOpen).toHaveBeenCalledTimes(2);
  });

  it("leaves a click on another control in the row to that control", () => {
    const onOpen = vi.fn();
    const onDelete = vi.fn();
    render(<ClickableTable onOpen={onOpen} onDelete={onDelete} />);
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    fireEvent.click(screen.getByRole("link", { name: "Runs" }));
    expect(onDelete).toHaveBeenCalledTimes(1);
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("opens nothing at the end of a drag that selected the row's text", () => {
    const onOpen = vi.fn();
    render(<ClickableTable onOpen={onOpen} onDelete={() => {}} />);
    const text = screen.getByText("scheduled");
    const range = document.createRange();
    range.selectNodeContents(text);
    const selection = window.getSelection()!;
    selection.removeAllRanges();
    selection.addRange(range);
    fireEvent.click(text);
    selection.removeAllRanges();
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("puts the focus on the primary control it hands a click to", () => {
    render(<ClickableTable onOpen={() => {}} onDelete={() => {}} />);
    fireEvent.click(screen.getByText("scheduled"));
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Nightly sync" }));
  });

  // The click handed to the primary control bubbles back up through the row:
  // the row's own handler must not run a second time for it.
  it("runs the row's own click handler once per click", () => {
    const onOpen = vi.fn();
    const onRowClick = vi.fn();
    render(<ClickableTable onOpen={onOpen} onDelete={() => {}} onRowClick={onRowClick} />);
    fireEvent.click(screen.getByText("scheduled"));
    expect(onRowClick).toHaveBeenCalledTimes(1);
    expect(onOpen).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Nightly sync" }));
    expect(onRowClick).toHaveBeenCalledTimes(2);
    expect(onOpen).toHaveBeenCalledTimes(2);
  });

  it("runs the row's own click handler first, which may keep the click", () => {
    const onOpen = vi.fn();
    const onRowClick = vi.fn((event: React.MouseEvent) => event.preventDefault());
    render(<ClickableTable onOpen={onOpen} onDelete={() => {}} onRowClick={onRowClick} />);
    fireEvent.click(screen.getByText("scheduled"));
    expect(onRowClick).toHaveBeenCalledTimes(1);
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("is not a control itself, and a row not marked interactive hands nothing on", () => {
    const onOpen = vi.fn();
    const { unmount } = render(<ClickableTable onOpen={onOpen} onDelete={() => {}} />);
    const row = screen.getByTestId("row");
    expect(row).toHaveAttribute("data-interactive", "true");
    expect(row).not.toHaveAttribute("role");
    expect(row).not.toHaveAttribute("tabindex");
    unmount();
    render(<ClickableTable onOpen={onOpen} onDelete={() => {}} interactive={false} />);
    fireEvent.click(screen.getByText("scheduled"));
    expect(onOpen).not.toHaveBeenCalled();
  });
});
