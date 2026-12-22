import { afterEach, describe, expect, it, vi } from "vitest";
import { useRef, useState } from "react";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { ToastProvider, useToast } from "./Toast";
import { DialogShell } from "./DialogShell";
import { useDialogA11y } from "./useDialogA11y";

// Toast a11y contract (cohort-3 a11y pass): the toast is a live region that
// announces itself, and dismissal is a real button — previously the whole
// toast div carried the onClick, which left keyboard and switch users with no
// way to clear a toast at all.

function Trigger({ message = "Saved", type }: { message?: string; type?: "success" | "error" }) {
  const { showToast } = useToast();
  return (
    <button type="button" onClick={() => showToast(message, type, 0)}>
      fire
    </button>
  );
}

function renderWithProvider(ui: React.ReactNode) {
  return render(<ToastProvider>{ui}</ToastProvider>);
}

describe("ToastProvider", () => {
  it("announces the message in a live region", () => {
    renderWithProvider(<Trigger message="Dataset saved" />);
    fireEvent.click(screen.getByRole("button", { name: "fire" }));

    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Dataset saved");
    // The container is the polite live region the alert lives inside.
    expect(alert.parentElement).toHaveAttribute("aria-live", "polite");
    expect(alert.parentElement).toHaveAttribute("aria-atomic", "true");
  });

  it("exposes a keyboard-operable dismiss control with an accessible name", () => {
    renderWithProvider(<Trigger />);
    fireEvent.click(screen.getByRole("button", { name: "fire" }));

    const dismiss = screen.getByRole("button", { name: "Dismiss notification" });
    // A real <button>: focusable, activated by Enter/Space by the UA, and
    // type="button" so it can never submit an enclosing form.
    expect(dismiss.tagName).toBe("BUTTON");
    expect(dismiss).toHaveAttribute("type", "button");

    dismiss.focus();
    expect(document.activeElement).toBe(dismiss);

    fireEvent.click(dismiss);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("keeps the toast body non-interactive (dismissal is the button only)", () => {
    renderWithProvider(<Trigger message="Still here" />);
    fireEvent.click(screen.getByRole("button", { name: "fire" }));

    fireEvent.click(screen.getByRole("alert"));
    expect(screen.getByRole("alert")).toHaveTextContent("Still here");
  });

  it("draws its toasts on the page body, above whatever holds the provider", () => {
    // Inside the page, the toast layer was a z-index within any stacking
    // context around the provider (the settings section's entrance
    // animation makes one), under a dialog portalled to the body.
    renderWithProvider(<Trigger />);
    fireEvent.click(screen.getByRole("button", { name: "fire" }));
    expect(screen.getByRole("alert").closest(".toast-container")?.parentElement).toBe(document.body);
  });

  it("preserves the type-specific toast classes", () => {
    renderWithProvider(<Trigger type="error" />);
    fireEvent.click(screen.getByRole("button", { name: "fire" }));

    const alert = screen.getByRole("alert");
    expect(alert.className).toContain("toast");
    expect(alert.className).toContain("toast--error");
  });

  it("dismisses only the clicked toast when several are stacked", () => {
    function Multi() {
      const { showToast } = useToast();
      return (
        <button
          type="button"
          onClick={() => {
            showToast("first", "info", 0);
            showToast("second", "info", 0);
          }}
        >
          fire
        </button>
      );
    }
    renderWithProvider(<Multi />);
    fireEvent.click(screen.getByRole("button", { name: "fire" }));

    expect(screen.getAllByRole("alert")).toHaveLength(2);
    const [firstDismiss] = screen.getAllByRole("button", { name: "Dismiss notification" });
    fireEvent.click(firstDismiss);

    const remaining = screen.getAllByRole("alert");
    expect(remaining).toHaveLength(1);
    expect(remaining[0]).toHaveTextContent("second");
  });
});

// FU-85 (QA #2102): toasts are drawn above every dialog. One still up when a
// dialog opened covered it (on a phone, the dialog's close button), and its
// own close button was out of the keyboard's reach behind the dialog's Tab
// trap; the Connections page's failed sign-in stays until it is dismissed.
// A toast now waits behind a dialog opened after it.
describe("ToastProvider and dialogs", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  // A page with a toast trigger and a dialog that can raise a toast of its
  // own and open a confirm over itself.
  function Page({ duration = 0, type = "error" }: { duration?: number; type?: "error" | "success" }) {
    const { showToast } = useToast();
    const [dialog, setDialog] = useState(false);
    const [confirm, setConfirm] = useState(false);
    return (
      <>
        <button type="button" onClick={() => showToast("Sign-in failed", type, duration)}>
          page toast
        </button>
        <button type="button" onClick={() => setDialog(true)}>
          open dialog
        </button>
        {dialog ? (
          <DialogShell label="Setup" scrimLabel="Close setup" onDismiss={() => setDialog(false)}>
            <button type="button" onClick={() => showToast("Save failed", "error", 0)}>
              dialog toast
            </button>
            <button type="button" onClick={() => setConfirm(true)}>
              open confirm
            </button>
            <button type="button" onClick={() => setDialog(false)}>
              close dialog
            </button>
          </DialogShell>
        ) : null}
        {confirm ? (
          <DialogShell
            label="Confirm"
            scrimLabel="Close confirm"
            layer="stacked"
            onDismiss={() => setConfirm(false)}
          >
            <button type="button" onClick={() => setConfirm(false)}>
              close confirm
            </button>
          </DialogShell>
        ) : null}
      </>
    );
  }

  const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

  it("keeps a toast raised before a dialog behind it until the dialog closes", () => {
    renderWithProvider(<Page />);
    click("page toast");
    expect(screen.getByRole("alert")).toHaveTextContent("Sign-in failed");

    click("open dialog");
    // Not drawn over the dialog, and not a control beside it that Tab
    // cannot reach.
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("button", { name: "Dismiss notification" })).toBeNull();

    click("close dialog");
    // Still there, still waiting to be dismissed.
    expect(screen.getByRole("alert")).toHaveTextContent("Sign-in failed");
    click("Dismiss notification");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows a toast raised in a dialog over it, and keeps it behind a confirm opened over that", () => {
    renderWithProvider(<Page />);
    click("open dialog");
    click("dialog toast");
    expect(screen.getByRole("alert")).toHaveTextContent("Save failed");

    click("open confirm");
    expect(screen.queryByRole("alert")).toBeNull();
    click("close confirm");
    expect(screen.getByRole("alert")).toHaveTextContent("Save failed");

    // The dialog's own toast outlives the dialog.
    click("close dialog");
    expect(screen.getByRole("alert")).toHaveTextContent("Save failed");
  });

  it("keeps the time a toast has left while a dialog hides it", () => {
    vi.useFakeTimers();
    renderWithProvider(<Page duration={4000} />);
    click("page toast");
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    click("open dialog");
    // Far longer than the toast's own time: it is not spent behind the dialog.
    act(() => {
      vi.advanceTimersByTime(60_000);
    });
    click("close dialog");
    expect(screen.getByRole("alert")).toHaveTextContent("Sign-in failed");
    act(() => {
      vi.advanceTimersByTime(2900);
    });
    expect(screen.getByRole("alert")).toHaveTextContent("Sign-in failed");
    act(() => {
      vi.advanceTimersByTime(200);
    });
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("waits behind the Operations Center's dialogs too (useDialogA11y)", () => {
    function OpsDialog({ onClose }: { onClose: () => void }) {
      const ref = useRef<HTMLDivElement | null>(null);
      useDialogA11y(true, ref, onClose);
      return (
        <div ref={ref} role="dialog" aria-modal="true" aria-label="New task">
          <button type="button" onClick={onClose}>
            close task
          </button>
        </div>
      );
    }
    function OpsPage() {
      const { showToast } = useToast();
      const [open, setOpen] = useState(false);
      return (
        <>
          <button type="button" onClick={() => showToast("Stopped", "success", 0)}>
            page toast
          </button>
          <button type="button" onClick={() => setOpen(true)}>
            new task
          </button>
          {open ? <OpsDialog onClose={() => setOpen(false)} /> : null}
        </>
      );
    }
    renderWithProvider(<OpsPage />);
    click("page toast");
    click("new task");
    expect(screen.queryByRole("alert")).toBeNull();
    click("close task");
    expect(screen.getByRole("alert")).toHaveTextContent("Stopped");
  });

  // FU-85 review: a confirmation ("Saved", "Copied") that waited behind a
  // dialog came back minutes later, long after the fact. Only an error or a
  // warning keeps its time; a success or an info message keeps counting.
  it("lets a success toast's time run out behind a dialog", () => {
    vi.useFakeTimers();
    renderWithProvider(<Page duration={4000} type="success" />);
    click("page toast");
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    click("open dialog");
    act(() => {
      vi.advanceTimersByTime(60_000);
    });
    click("close dialog");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows a success toast whose time is not up when the dialog closes, for the time it has left", () => {
    vi.useFakeTimers();
    renderWithProvider(<Page duration={4000} type="success" />);
    click("page toast");
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    click("open dialog");
    expect(screen.queryByRole("alert")).toBeNull();
    act(() => {
      vi.advanceTimersByTime(2000);
    });
    click("close dialog");
    expect(screen.getByRole("alert")).toHaveTextContent("Sign-in failed");
    act(() => {
      vi.advanceTimersByTime(1100);
    });
    expect(screen.queryByRole("alert")).toBeNull();
  });

  // FU-85 review: a dialog that one component replaces with another while it
  // stays open (the task log viewer's live view, then the finished record)
  // got a new place on the stack, and its own toast waited behind it.
  it("keeps a dialog's own toast on screen when another component draws the dialog", () => {
    const layer = { layerKey: Symbol("viewer") };
    function View({ name, onToast }: { name: string; onToast: () => void }) {
      const ref = useRef<HTMLDivElement | null>(null);
      useDialogA11y(true, ref, () => {}, layer);
      return (
        <div ref={ref} role="dialog" aria-modal="true" aria-label="Run">
          <p>{name}</p>
          <button type="button" onClick={onToast}>
            copy link
          </button>
        </div>
      );
    }
    function Viewer() {
      const { showToast } = useToast();
      const [ended, setEnded] = useState(false);
      const onToast = () => showToast("Link copied", "success", 0);
      return (
        <>
          <button type="button" onClick={() => setEnded(true)}>
            run ends
          </button>
          {ended ? (
            <View key="finished" name="finished" onToast={onToast} />
          ) : (
            <View key="live" name="live" onToast={onToast} />
          )}
        </>
      );
    }
    renderWithProvider(<Viewer />);
    click("copy link");
    expect(screen.getByRole("alert")).toHaveTextContent("Link copied");
    click("run ends");
    expect(screen.getByText("finished")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("Link copied");
  });
});
