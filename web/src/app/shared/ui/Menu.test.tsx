import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useEffect, useRef, useState } from "react";
import { Menu, MenuItem, MenuSeparator } from "./Menu";

afterEach(() => cleanup());

function Harness({ onClose }: { onClose?: () => void }) {
  const [open, setOpen] = useState(false);
  const anchorRef = useRef<HTMLButtonElement | null>(null);
  const close = () => {
    setOpen(false);
    onClose?.();
  };
  return (
    <>
      <button ref={anchorRef} type="button" onClick={() => setOpen(true)}>
        Open
      </button>
      <Menu open={open} onClose={close} anchorRef={anchorRef} label="Test">
        <MenuItem onClick={() => {}}>First</MenuItem>
        <MenuItem onClick={() => {}}>Second</MenuItem>
        <MenuItem onClick={() => {}}>Third</MenuItem>
      </Menu>
    </>
  );
}

function InputHarness({ onClose }: { onClose?: () => void }) {
  const [open, setOpen] = useState(false);
  const anchorRef = useRef<HTMLButtonElement | null>(null);
  const close = () => {
    setOpen(false);
    onClose?.();
  };
  return (
    <>
      <button ref={anchorRef} type="button" onClick={() => setOpen(true)}>
        Open input
      </button>
      <Menu open={open} onClose={close} anchorRef={anchorRef} label="Input test">
        <input aria-label="Label name" />
      </Menu>
    </>
  );
}

function PlacedHarness({ placement }: { placement: "right-start" }) {
  const anchorRef = useRef<HTMLButtonElement | null>(null);
  return (
    <>
      <button ref={anchorRef} type="button">
        Anchor
      </button>
      <Menu open onClose={() => {}} anchorRef={anchorRef} label="Placed" placement={placement}>
        <MenuItem onClick={() => {}}>Only</MenuItem>
      </Menu>
    </>
  );
}

describe("Menu", () => {
  it("right-start opens beside the anchor and stays on-screen near the top", () => {
    // A collapsed-rail item near the top of the viewport.
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
      left: 8, right: 56, top: 2, bottom: 50, width: 48, height: 48, x: 8, y: 2, toJSON: () => ({}),
    } as DOMRect);
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(300);
    vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockReturnValue(240);
    try {
      render(<PlacedHarness placement="right-start" />);
      const menu = screen.getByRole("menu", { name: "Placed" });
      expect(menu.style.left).toBe("62px"); // anchor.right + 6
      expect(parseInt(menu.style.top, 10)).toBeGreaterThanOrEqual(2); // never above the viewport
      expect(menu.style.bottom).toBe("auto");
    } finally {
      vi.restoreAllMocks();
    }
  });

  it("focuses the first item on open", () => {
    render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: "Open" }));
    expect(document.activeElement).toBe(screen.getByRole("menuitem", { name: "First" }));
  });

  it("moves focus with ArrowDown/ArrowUp and wraps", () => {
    render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: "Open" }));
    const menu = screen.getByRole("menu", { name: "Test" });
    fireEvent.keyDown(menu, { key: "ArrowDown" });
    expect(document.activeElement).toBe(screen.getByRole("menuitem", { name: "Second" }));
    fireEvent.keyDown(menu, { key: "ArrowUp" });
    expect(document.activeElement).toBe(screen.getByRole("menuitem", { name: "First" }));
    // Wrap past the top to the last item.
    fireEvent.keyDown(menu, { key: "ArrowUp" });
    expect(document.activeElement).toBe(screen.getByRole("menuitem", { name: "Third" }));
  });

  it("closes on Escape and returns focus to the anchor", () => {
    const onClose = vi.fn();
    render(<Harness onClose={onClose} />);
    const anchor = screen.getByRole("button", { name: "Open" });
    fireEvent.click(anchor);
    const menu = screen.getByRole("menu", { name: "Test" });
    fireEvent.keyDown(menu, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu", { name: "Test" })).toBeNull();
    expect(document.activeElement).toBe(anchor);
  });

  it("an item that closes it leaves the focus on the anchor, so what the item opens hands it back there", () => {
    // A dialog takes whatever has the focus when it opens as the place to
    // return it (DialogShell, useDialogA11y). The item that opened it goes
    // with the menu: without the menu's hand-back that place was <body>.
    const openers: (Element | null)[] = [];
    function Dialog({ onDone }: { onDone: () => void }) {
      const ref = useRef<HTMLDivElement | null>(null);
      useEffect(() => {
        const opener = document.activeElement;
        openers.push(opener);
        ref.current?.focus();
        return () => (opener as HTMLElement | null)?.focus?.();
      }, []);
      return (
        <div ref={ref} role="dialog" aria-label="Delete?" tabIndex={-1}>
          <button type="button" onClick={onDone}>Cancel</button>
        </div>
      );
    }
    function DialogHarness() {
      const [open, setOpen] = useState(false);
      const [dialog, setDialog] = useState(false);
      const anchorRef = useRef<HTMLButtonElement | null>(null);
      return (
        <>
          <button ref={anchorRef} type="button" onClick={() => setOpen(true)}>
            Options
          </button>
          <Menu open={open} onClose={() => setOpen(false)} anchorRef={anchorRef} label="Options">
            <MenuItem
              onClick={() => {
                setOpen(false);
                setDialog(true);
              }}
            >
              Delete…
            </MenuItem>
            <MenuItem onClick={() => {}}>Stay</MenuItem>
          </Menu>
          {dialog ? <Dialog onDone={() => setDialog(false)} /> : null}
        </>
      );
    }
    render(<DialogHarness />);
    const anchor = screen.getByRole("button", { name: "Options" });
    fireEvent.click(anchor);
    // An item that leaves the menu open keeps the focus where it is.
    const stay = screen.getByRole("menuitem", { name: "Stay" });
    stay.focus();
    fireEvent.click(stay);
    expect(document.activeElement).toBe(stay);
    const item = screen.getByRole("menuitem", { name: "Delete…" });
    item.focus();
    fireEvent.click(item);
    expect(screen.queryByRole("menu", { name: "Options" })).toBeNull();
    expect(openers).toEqual([anchor]);
    expect(document.activeElement).toBe(screen.getByRole("dialog", { name: "Delete?" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(document.activeElement).toBe(anchor);
  });

  it("stays open when a mobile keyboard resize occurs while editing", () => {
    const onClose = vi.fn();
    render(<InputHarness onClose={onClose} />);
    fireEvent.click(screen.getByRole("button", { name: "Open input" }));

    expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Label name" }));
    fireEvent(window, new Event("resize"));

    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole("menu", { name: "Input test" })).toBeInTheDocument();
  });

  it("ignores a queued ancestor scroll that already happened before opening", () => {
    const onClose = vi.fn();
    render(<div data-testid="scroller"><Harness onClose={onClose} /></div>);
    const anchor = screen.getByRole("button", { name: "Open" });
    vi.spyOn(anchor, "getBoundingClientRect").mockReturnValue(new DOMRect(10, 40, 30, 20));
    fireEvent.click(anchor);

    // Revealing a scrolled-off anchor changes scrollTop synchronously, but
    // its scroll event may arrive after the click's menu has been positioned.
    fireEvent.scroll(screen.getByTestId("scroller"));

    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole("menu", { name: "Test" })).toBeInTheDocument();
  });

  it("closes when a subsequent ancestor scroll moves the anchor", () => {
    const onClose = vi.fn();
    render(<div data-testid="scroller"><Harness onClose={onClose} /></div>);
    const anchor = screen.getByRole("button", { name: "Open" });
    const bounds = vi.spyOn(anchor, "getBoundingClientRect").mockReturnValue(new DOMRect(10, 40, 30, 20));
    fireEvent.click(anchor);

    bounds.mockReturnValue(new DOMRect(10, 30, 30, 20));
    fireEvent.scroll(screen.getByTestId("scroller"));

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu", { name: "Test" })).toBeNull();
  });

  it("still closes on resize when an editable control is not focused", () => {
    const onClose = vi.fn();
    render(<Harness onClose={onClose} />);
    fireEvent.click(screen.getByRole("button", { name: "Open" }));
    fireEvent(window, new Event("resize"));

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu", { name: "Test" })).toBeNull();
  });
});

// MenuSeparator a11y contract (cohort-3 a11y pass). It used to be a
// <div role="separator">; it is now a native <hr>, which carries the same role
// implicitly. This guards the swap: the ARIA menu pattern expects the divider
// between groups of menuitems to stay exposed to assistive tech, and the
// styling must still be the 1px background line, not a UA/preflight border.
describe("MenuSeparator", () => {
  it("exposes the separator role without a hand-written role attribute", () => {
    render(<MenuSeparator />);
    const separator = screen.getByRole("separator");
    expect(separator.tagName).toBe("HR");
    expect(separator).not.toHaveAttribute("role");
  });

  it("keeps the 1px divider styling and cancels the UA/preflight border", () => {
    render(<MenuSeparator />);
    const separator = screen.getByRole("separator");
    expect(separator.className).toContain("my-1");
    expect(separator.className).toContain("h-px");
    expect(separator.className).toContain("border-0");
    expect(separator.className).toContain("bg-[var(--color-border)]");
  });
});
