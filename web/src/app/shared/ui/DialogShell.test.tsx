import { describe, expect, it, vi } from "vitest";
import { useRef, useState } from "react";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { DialogShell } from "./DialogShell";
import { passEscapeOn } from "./escapeLayers";
import { panelBeside } from "@/test/panelBeside";

// DialogShell is the one modal-dialog base for the chat and settings surfaces
// (QA finding B-2, widened to every modal). The defect it fixes is a
// *transparent* panel — half the dialogs painted themselves with
// color-mix() over the --composer-surface GRADIENT, which never resolves, so
// the background declaration was dropped and the page read straight through
// the dialog. These assert the contract every consumer inherits: an opaque
// panel, a scrim that cancels, Escape, focus, and one-layer-at-a-time
// dismissal when dialogs stack.

describe("DialogShell", () => {
  it("paints an opaque panel over the app's own scrim", () => {
    render(
      <DialogShell label="A dialog" scrimLabel="Close it" onDismiss={() => {}}>
        <p>Body</p>
      </DialogShell>,
    );
    const panel = screen.getByRole("dialog", { name: "A dialog" });
    expect(panel).toHaveAttribute("aria-modal", "true");
    // Opaque surface token, not a translucent composer panel.
    expect(panel.className).toContain("bg-[var(--color-surface-1)]");
    expect(panel.className).toContain("shadow-[var(--shadow-md)]");
    expect(panel.className).not.toContain("composer-surface");
    expect(panel.className).not.toContain("backdrop-blur");
    expect(screen.getByLabelText("Close it").className).toContain(
      "bg-[var(--color-overlay-strong)]",
    );
  });

  it("takes its sizing from the consumer and its surface from itself", () => {
    render(
      <DialogShell
        label="A dialog"
        scrimLabel="Close it"
        onDismiss={() => {}}
        className="max-w-[26rem] p-5"
        testId="panel"
      >
        <p>Body</p>
      </DialogShell>,
    );
    const panel = screen.getByTestId("panel");
    expect(panel.className).toContain("max-w-[26rem]");
    expect(panel.className).toContain("p-5");
    expect(panel.className).toContain("bg-[var(--color-surface-1)]");
  });

  it("dismisses from the scrim and from Escape", () => {
    const onDismiss = vi.fn();
    render(
      <DialogShell label="A dialog" scrimLabel="Close it" onDismiss={onDismiss}>
        <p>Body</p>
      </DialogShell>,
    );
    fireEvent.click(screen.getByLabelText("Close it"));
    expect(onDismiss).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(2);
  });

  it("names itself from its own copy when there is no title", () => {
    render(
      <DialogShell
        labelledBy="the-body"
        scrimLabel="Close it"
        onDismiss={() => {}}
      >
        <p id="the-body">Really do the thing?</p>
      </DialogShell>,
    );
    expect(
      screen.getByRole("dialog", { name: "Really do the thing?" }),
    ).toHaveAttribute("aria-labelledby", "the-body");
  });

  it("moves focus into the panel, and to the initial-focus target when given", () => {
    const { unmount } = render(
      <DialogShell label="A dialog" scrimLabel="Close it" onDismiss={() => {}}>
        <p>Body</p>
      </DialogShell>,
    );
    expect(document.activeElement).toBe(screen.getByRole("dialog"));
    unmount();

    function WithInput() {
      const inputRef = useRef<HTMLInputElement>(null);
      return (
        <DialogShell
          label="Filtered"
          scrimLabel="Close it"
          onDismiss={() => {}}
          initialFocusRef={inputRef}
        >
          <input ref={inputRef} aria-label="Filter" />
        </DialogShell>
      );
    }
    render(<WithInput />);
    expect(document.activeElement).toBe(screen.getByLabelText("Filter"));
  });

  it("hands focus back to whatever opened it", () => {
    function Host() {
      const [open, setOpen] = useState(false);
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            Open
          </button>
          {open ? (
            <DialogShell
              label="A dialog"
              scrimLabel="Close it"
              onDismiss={() => setOpen(false)}
            >
              <p>Body</p>
            </DialogShell>
          ) : null}
        </>
      );
    }
    render(<Host />);
    const trigger = screen.getByRole("button", { name: "Open" });
    trigger.focus();
    fireEvent.click(trigger);
    expect(document.activeElement).toBe(screen.getByRole("dialog"));
    fireEvent.keyDown(document, { key: "Escape" });
    expect(document.activeElement).toBe(trigger);
  });

  it("stacks: Escape dismisses only the dialog on top", () => {
    const onOuter = vi.fn();
    const onInner = vi.fn();
    const { rerender } = render(
      <DialogShell label="Outer" scrimLabel="Close outer" onDismiss={onOuter}>
        <p>Outer body</p>
      </DialogShell>,
    );
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onOuter).toHaveBeenCalledTimes(1);

    // The inner dialog is summoned from the outer one, so it mounts second.
    rerender(
      <>
        <DialogShell label="Outer" scrimLabel="Close outer" onDismiss={onOuter}>
          <p>Outer body</p>
        </DialogShell>
        <DialogShell
          label="Inner"
          scrimLabel="Close inner"
          onDismiss={onInner}
          layer="stacked"
        >
          <p>Inner body</p>
        </DialogShell>
      </>,
    );
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onInner).toHaveBeenCalledTimes(1);
    expect(onOuter).toHaveBeenCalledTimes(1);
  });

  it("stacked beside the open Customize panel: the dialog on top closes, the one under it and the panel stay", () => {
    // The panel passes the key on, and stopping it counts as taking it: the
    // dialog underneath, whose listener runs first, must leave it alone.
    const panel = panelBeside();
    const onOuter = vi.fn();
    const onInner = vi.fn();
    render(
      <>
        <DialogShell label="Projects" scrimLabel="Close projects" onDismiss={onOuter}>
          <p>Projects</p>
        </DialogShell>
        <DialogShell label="Delete project?" scrimLabel="Close" onDismiss={onInner} layer="stacked">
          <p>Delete it?</p>
        </DialogShell>
      </>,
    );
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onInner).toHaveBeenCalledTimes(1);
    expect(onOuter).not.toHaveBeenCalled();
    expect(panel.closed()).toBe(false);
  });

  it("leaves an Escape a control inside it has used: that control closes, the dialog stays", () => {
    // A combobox closing its list, a Radix popover or tooltip, a dialog on
    // the other stack on top: they mark the Escape used (preventDefault)
    // rather than stop it. One Escape closes one layer.
    const onDismiss = vi.fn();
    const onListEscape = vi.fn((e: { preventDefault: () => void }) => e.preventDefault());
    render(
      <DialogShell label="Settings" scrimLabel="Close settings" onDismiss={onDismiss}>
        <input aria-label="Model" role="combobox" aria-expanded="true" aria-controls="models" onKeyDown={onListEscape} />
      </DialogShell>,
    );
    fireEvent.keyDown(screen.getByRole("combobox", { name: "Model" }), { key: "Escape" });
    expect(onListEscape).toHaveBeenCalledTimes(1);
    expect(onDismiss).not.toHaveBeenCalled();
    // With nothing inside left to use it, the next Escape is the dialog's.
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(1);
  });

  it("closes on an Escape the Customize panel under it passed on", () => {
    // The panel is a Radix layer that stays open beside the page and hears
    // Escape first; with the focus outside it, it keeps itself open and
    // passes the key on (escapeLayers.ts). Here a capture listener on the
    // document stands in for it.
    const onDismiss = vi.fn();
    const panel = document.createElement("div");
    document.body.append(panel);
    const underneath = (e: KeyboardEvent) => passEscapeOn(e, panel);
    document.addEventListener("keydown", underneath, true);
    try {
      render(
        <DialogShell label="Delete chat?" scrimLabel="Close" onDismiss={onDismiss}>
          <button type="button">Cancel</button>
        </DialogShell>,
      );
      const cancel = screen.getByRole("button", { name: "Cancel" });
      cancel.focus();
      fireEvent.keyDown(cancel, { key: "Escape" });
      expect(onDismiss).toHaveBeenCalledTimes(1);
    } finally {
      document.removeEventListener("keydown", underneath, true);
      panel.remove();
    }
  });

  it("leaves a passed-on Escape a control inside it took: the list closes, the dialog stays", () => {
    // The panel passes the key on, and a combobox in the dialog closes its
    // list with it (preventDefault): that is taken, and the dialog stays.
    const onDismiss = vi.fn();
    const onListEscape = vi.fn((e: { preventDefault: () => void }) => e.preventDefault());
    const panel = document.createElement("div");
    document.body.append(panel);
    const underneath = (e: KeyboardEvent) => passEscapeOn(e, panel);
    document.addEventListener("keydown", underneath, true);
    try {
      render(
        <DialogShell label="Settings" scrimLabel="Close settings" onDismiss={onDismiss}>
          <input aria-label="Model" role="combobox" aria-expanded="true" aria-controls="models" onKeyDown={onListEscape} />
        </DialogShell>,
      );
      const model = screen.getByRole("combobox", { name: "Model" });
      model.focus();
      fireEvent.keyDown(model, { key: "Escape" });
      expect(onListEscape).toHaveBeenCalledTimes(1);
      expect(onDismiss).not.toHaveBeenCalled();
    } finally {
      document.removeEventListener("keydown", underneath, true);
      panel.remove();
    }
  });

  // Every layer is a stacking-layer token at or above the dialog layer, so a
  // dialog covers the sidebar where it floats over the page, with no layer
  // to ask for (layers.test.ts keeps the tokens in that order).
  it("paints every dialog on the dialog layer, a stacked one above its peers", () => {
    const { rerender } = render(
      <DialogShell label="Plain" scrimLabel="Close it" onDismiss={() => {}}>
        <p>Body</p>
      </DialogShell>,
    );
    expect(screen.getByRole("dialog").parentElement?.className).toContain(
      "z-(--layer-dialog)",
    );
    rerender(
      <DialogShell
        label="Plain"
        scrimLabel="Close it"
        onDismiss={() => {}}
        layer="stacked"
      >
        <p>Body</p>
      </DialogShell>,
    );
    expect(screen.getByRole("dialog").parentElement?.className).toContain(
      "z-(--layer-dialog-stacked)",
    );
    rerender(
      <DialogShell
        label="Plain"
        scrimLabel="Close it"
        onDismiss={() => {}}
        layer="topmost"
      >
        <p>Body</p>
      </DialogShell>,
    );
    expect(screen.getByRole("dialog").parentElement?.className).toContain(
      "z-(--layer-popover)",
    );
  });

  it("keeps Tab in the top dialog and skips disabled or hidden controls", () => {
    // jsdom has no layout; supply rectangles for the visibility check.
    const rects = vi.spyOn(HTMLElement.prototype, "getClientRects")
      .mockReturnValue([{} as DOMRect] as unknown as DOMRectList);
    try {
      render(
        <>
          <button>Behind</button>
          <DialogShell label="Outer" scrimLabel="Close outer" onDismiss={() => {}}>
            <button>Outer action</button>
          </DialogShell>
          <DialogShell label="Inner" scrimLabel="Close inner" onDismiss={() => {}} layer="stacked">
            <button>First</button>
            <button disabled>Disabled</button>
            <div hidden><button>Hidden</button></div>
            <button>Last</button>
          </DialogShell>
        </>,
      );
      const first = screen.getByRole("button", { name: "First" });
      const last = screen.getByRole("button", { name: "Last" });
      fireEvent.keyDown(document, { key: "Tab" });
      expect(first).toHaveFocus();
      fireEvent.keyDown(first, { key: "Tab", shiftKey: true });
      expect(last).toHaveFocus();
      fireEvent.keyDown(last, { key: "Tab" });
      expect(first).toHaveFocus();
      screen.getByRole("button", { name: "Behind" }).focus();
      fireEvent.keyDown(document, { key: "Tab", shiftKey: true });
      expect(last).toHaveFocus();
    } finally {
      rects.mockRestore();
    }
  });

  it("keeps focus on an empty dialog when tabbing in either direction", () => {
    render(<DialogShell label="Empty" scrimLabel="Close" onDismiss={() => {}}>Body</DialogShell>);
    const panel = screen.getByRole("dialog");
    fireEvent.keyDown(panel, { key: "Tab" });
    expect(panel).toHaveFocus();
    fireEvent.keyDown(panel, { key: "Tab", shiftKey: true });
    expect(panel).toHaveFocus();
  });
});

// A control that takes the focus away with it (focusRescue.ts). jsdom keeps
// the focus on a button that turns disabled, so the test blurs it the way
// Chromium does; a removed control leaves the focus on <body> by itself.
describe("DialogShell puts a lost focus back on the panel", () => {
  function Confirm({ onDelete }: { onDelete?: () => void }) {
    const [busy, setBusy] = useState(false);
    const [notice, setNotice] = useState(true);
    return (
      <DialogShell label="Delete chat?" scrimLabel="Close" onDismiss={() => {}}>
        {notice ? (
          <button type="button" onClick={() => setNotice(false)}>
            Got it
          </button>
        ) : null}
        <button type="button">Cancel</button>
        <button
          type="button"
          disabled={busy}
          onClick={() => {
            setBusy(true);
            onDelete?.();
          }}
        >
          {busy ? "Deleting…" : "Delete"}
        </button>
      </DialogShell>
    );
  }

  it("a raw button disabled while busy: the focus goes to the panel, not the page", async () => {
    render(<Confirm />);
    const panel = screen.getByRole("dialog", { name: "Delete chat?" });
    const del = screen.getByRole("button", { name: "Delete" });
    act(() => del.focus());
    fireEvent.click(del);
    const deleting = screen.getByRole("button", { name: "Deleting…" });
    expect(deleting).toBeDisabled();
    act(() => deleting.blur());
    expect(document.activeElement).toBe(document.body);
    await waitFor(() => expect(panel).toHaveFocus());
  });

  it("a button removed by its own press: the focus goes to the panel", async () => {
    render(<Confirm />);
    const panel = screen.getByRole("dialog", { name: "Delete chat?" });
    const gotIt = screen.getByRole("button", { name: "Got it" });
    act(() => gotIt.focus());
    fireEvent.click(gotIt);
    expect(screen.queryByRole("button", { name: "Got it" })).toBeNull();
    await waitFor(() => expect(panel).toHaveFocus());
  });

  it("stacked: the confirm on top takes the lost focus, not the dialog under it", async () => {
    render(
      <>
        <DialogShell label="Project settings" scrimLabel="Close settings" onDismiss={() => {}}>
          <button type="button">Rename</button>
        </DialogShell>
        <Confirm />
      </>,
    );
    const confirm = screen.getByRole("dialog", { name: "Delete chat?" });
    const gotIt = screen.getByRole("button", { name: "Got it" });
    act(() => gotIt.focus());
    fireEvent.click(gotIt);
    await waitFor(() => expect(confirm).toHaveFocus());
  });
});
