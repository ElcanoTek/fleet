// The hook's one cross-dialog rule: when a confirm is summoned from inside
// another modal, only the topmost dialog reacts to Escape and Tab. Before the
// dialog stack, both document-level capture listeners fired — Escape in the
// delete confirmation also closed the log viewer under it — because
// preventDefault does not stop propagation to a sibling listener.

import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useRef, useState } from "react";
import { useDialogA11y } from "./useDialogA11y";

afterEach(() => cleanup());

function Dialog({
  name,
  onClose,
  children,
}: {
  name: string;
  onClose: () => void;
  children?: React.ReactNode;
}) {
  const ref = useRef<HTMLDivElement | null>(null);
  useDialogA11y(true, ref, onClose);
  return (
    <div role="dialog" aria-label={name} ref={ref} tabIndex={-1}>
      <button type="button">{name} first</button>
      <button type="button">{name} last</button>
      {children}
    </div>
  );
}

describe("useDialogA11y stacking", () => {
  it("routes Escape to the topmost dialog only, then to the one beneath once it closes", () => {
    const closeOuter = vi.fn();
    const closeInner = vi.fn();
    const { rerender } = render(
      <>
        <Dialog name="outer" onClose={closeOuter} />
        <Dialog name="inner" onClose={closeInner} />
      </>,
    );

    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(closeInner).toHaveBeenCalledTimes(1);
    expect(closeOuter).not.toHaveBeenCalled();

    // The inner dialog goes away; the outer one is topmost again.
    rerender(<Dialog name="outer" onClose={closeOuter} />);
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(closeOuter).toHaveBeenCalledTimes(1);
    expect(closeInner).toHaveBeenCalledTimes(1);
  });

  it("lets only the topmost dialog trap Tab", () => {
    render(
      <>
        <Dialog name="outer" onClose={() => {}} />
        <Dialog name="inner" onClose={() => {}} />
      </>,
    );
    const innerLast = screen.getByRole("button", { name: "inner last" });
    innerLast.focus();
    // The outer trap sees the active element outside ITS container and, if it
    // were still listening, would yank focus to the outer dialog. With the
    // stack it yields, so Tab keeps focus inside the inner dialog. (jsdom has
    // no layout — offsetParent is always null — so the inner trap's focusable
    // set is just the active element and Tab wraps onto itself; the assertion
    // is therefore "still inside inner", not a specific control.)
    fireEvent.keyDown(document.body, { key: "Tab" });
    expect(screen.getByRole("dialog", { name: "inner" }).contains(document.activeElement)).toBe(true);
    expect(screen.getByRole("dialog", { name: "outer" })).not.toBe(document.activeElement);
  });
});

describe("useDialogA11y and an open combobox", () => {
  it("leaves Escape to an expanded combobox, then closes on the next one", () => {
    const close = vi.fn();
    const { rerender } = render(
      <Dialog name="form" onClose={close}>
        <input aria-label="Recipients" role="combobox" aria-expanded="true" aria-controls="x" />
      </Dialog>,
    );
    const box = screen.getByLabelText("Recipients");
    fireEvent.keyDown(box, { key: "Escape" });
    expect(close).not.toHaveBeenCalled();

    rerender(
      <Dialog name="form" onClose={close}>
        <input aria-label="Recipients" role="combobox" aria-expanded="false" aria-controls="x" />
      </Dialog>,
    );
    fireEvent.keyDown(screen.getByLabelText("Recipients"), { key: "Escape" });
    expect(close).toHaveBeenCalledTimes(1);
  });
});

// A control that takes the focus away with it (focusRescue.ts): the focus
// goes back to the dialog, not to the page behind it.
describe("useDialogA11y puts a lost focus back on the dialog", () => {
  function Busy() {
    const ref = useRef<HTMLDivElement | null>(null);
    const [busy, setBusy] = useState(false);
    useDialogA11y(true, ref, () => {});
    // The orchestrator confirm's shape: role="dialog" on the container, no
    // tabIndex of its own.
    return (
      <div role="dialog" aria-label="Stop task" ref={ref}>
        <button type="button">Cancel</button>
        {busy ? <span>Stopping…</span> : <button type="button" onClick={() => setBusy(true)}>Stop</button>}
      </div>
    );
  }

  it("a button removed by its press: the dialog, made focusable, takes the focus", async () => {
    render(<Busy />);
    const dialog = screen.getByRole("dialog", { name: "Stop task" });
    const stop = screen.getByRole("button", { name: "Stop" });
    act(() => stop.focus());
    fireEvent.click(stop);
    expect(document.activeElement).toBe(document.body);
    await waitFor(() => expect(dialog).toHaveFocus());
    expect(dialog).toHaveAttribute("tabindex", "-1");
  });
});

// FU-85 review: a dialog that another component draws again while it stays
// open (the task log viewer, when a run starts under its delete confirm)
// keeps its place under the confirm (dialogStack.ts). Drawn again, it took
// the focus out of the confirm, so Enter pressed a control of the dialog
// underneath; and in a browser, where the confirm has closed by the time the
// dialog's later listener hears the key, one Escape closed both.
describe("useDialogA11y and a dialog drawn again under a confirm", () => {
  const LAYER = { layerKey: Symbol("viewer") };
  function View({ name, onClose, onDelete }: { name: string; onClose: () => void; onDelete: () => void }) {
    const ref = useRef<HTMLDivElement | null>(null);
    useDialogA11y(true, ref, onClose, LAYER);
    return (
      <div role="dialog" aria-label={name} ref={ref} tabIndex={-1}>
        <button type="button">{name} action</button>
        <button type="button" onClick={onDelete}>
          {name} delete
        </button>
      </div>
    );
  }
  function Board() {
    const [viewer, setViewer] = useState<"record" | "live" | null>(null);
    const [confirm, setConfirm] = useState(false);
    const close = () => setViewer(null);
    const del = () => setConfirm(true);
    return (
      <>
        <button type="button" onClick={() => setViewer("record")}>
          open viewer
        </button>
        <button type="button" onClick={() => setViewer("live")}>
          run starts
        </button>
        <button type="button" onClick={close}>
          viewer closed elsewhere
        </button>
        {viewer === "record" ? <View key="record" name="record" onClose={close} onDelete={del} /> : null}
        {viewer === "live" ? <View key="live" name="live" onClose={close} onDelete={del} /> : null}
        {confirm ? <Dialog name="confirm" onClose={() => setConfirm(false)} /> : null}
      </>
    );
  }
  const press = (name: string) => {
    const button = screen.getByRole("button", { name });
    button.focus();
    fireEvent.click(button);
  };
  const escape = () => fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });

  // jsdom lays nothing out, so the hook focuses each dialog itself.
  const focusIn = (name: string) =>
    expect(screen.getByRole("dialog", { name }).contains(document.activeElement)).toBe(true);

  it("leaves the focus in the confirm, and gives the dialog's own trigger back when it closes", () => {
    render(<Board />);
    press("open viewer");
    focusIn("record");
    press("record delete");
    focusIn("confirm");

    // The run starts: the live view replaces the record, under the confirm.
    fireEvent.click(screen.getByRole("button", { name: "run starts" }));
    expect(screen.getByRole("dialog", { name: "live" })).toBeInTheDocument();
    focusIn("confirm");

    escape();
    expect(screen.queryByRole("dialog", { name: "confirm" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "live" })).toBeInTheDocument();
    escape();
    expect(screen.queryByRole("dialog", { name: "live" })).toBeNull();
    // Back where the viewer was opened from, as if it had never been redrawn.
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "open viewer" }));
  });

  it("hands a closed dialog's trigger on only within the commit it closed in", async () => {
    render(<Board />);
    press("open viewer");
    press("record delete");
    focusIn("confirm");

    // The viewer closes from elsewhere (no focus move) while the confirm has
    // the focus: its trigger waits for a drawing in the same commit.
    fireEvent.click(screen.getByRole("button", { name: "viewer closed elsewhere" }));
    expect(screen.queryByRole("dialog", { name: "record" })).toBeNull();
    await act(async () => {
      await Promise.resolve();
    });

    // Later, the viewer opened from another control is a new opening.
    press("run starts");
    focusIn("live");
    escape();
    expect(screen.queryByRole("dialog", { name: "live" })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "run starts" }));
  });

  it("leaves an Escape a layer above has used", () => {
    const close = vi.fn();
    render(<Dialog name="solo" onClose={close} />);
    // Something above the dialog, hearing the key first, used it.
    const used = (event: KeyboardEvent) => event.preventDefault();
    window.addEventListener("keydown", used, true);
    try {
      fireEvent.keyDown(document.body, { key: "Escape" });
    } finally {
      window.removeEventListener("keydown", used, true);
    }
    expect(close).not.toHaveBeenCalled();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(close).toHaveBeenCalledTimes(1);
  });
});
