import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { Button } from "./button";

// A Button disabled while it has the focus keeps it (fleet's addition to
// Flag's Button, hooks/use-disabled-keeps-focus.ts). Natively disabled, a
// focused button drops the focus onto the page body in Chromium: pressing
// Delete, Save or Transfer from the keyboard sent the focus to the top of the
// page behind. This also fails if button.tsx is replaced from Flag's registry
// without the hook.

afterEach(cleanup);

function Busy({ onPress, type = "button" }: { onPress?: () => void; type?: "button" | "submit" }) {
  const [busy, setBusy] = useState(false);
  return (
    <>
      <Button
        type={type}
        disabled={busy}
        onClick={() => {
          setBusy(true);
          onPress?.();
        }}
      >
        {busy ? "Saving…" : "Save"}
      </Button>
      <Button type="button" onClick={() => setBusy(false)}>
        Done
      </Button>
    </>
  );
}

describe("Button keeps the focus when it is disabled while it has it", () => {
  it("is aria-disabled, not disabled, while it holds the focus, and ignores a press", () => {
    const onPress = vi.fn();
    render(<Busy onPress={onPress} />);
    const save = screen.getByRole("button", { name: "Save" });
    save.focus();
    fireEvent.click(save);
    expect(onPress).toHaveBeenCalledTimes(1);

    const saving = screen.getByRole("button", { name: "Saving…" });
    expect(saving).toBe(document.activeElement);
    expect(saving).not.toHaveAttribute("disabled");
    expect(saving).toHaveAttribute("aria-disabled", "true");
    // Pressed again while busy (Enter or Space click it): nothing happens.
    fireEvent.click(saving);
    expect(onPress).toHaveBeenCalledTimes(1);
  });

  it("a press while busy does not submit its form", () => {
    const onSubmit = vi.fn((e: { preventDefault: () => void }) => e.preventDefault());
    render(
      <form onSubmit={onSubmit}>
        <Busy type="submit" />
      </form>,
    );
    const save = screen.getByRole("button", { name: "Save" });
    save.focus();
    fireEvent.click(save);
    expect(onSubmit).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Saving…" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });

  it("is natively disabled once the focus leaves it, and enabled again when the work is done", () => {
    render(<Busy />);
    const save = screen.getByRole("button", { name: "Save" });
    save.focus();
    fireEvent.click(save);
    const done = screen.getByRole("button", { name: "Done" });
    act(() => done.focus());
    expect(screen.getByRole("button", { name: "Saving…" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Saving…" })).not.toHaveAttribute("aria-disabled");
    fireEvent.click(done);
    const again = screen.getByRole("button", { name: "Save" });
    expect(again).toBeEnabled();
    expect(again).not.toHaveAttribute("aria-disabled");
  });

  it("stays held when only the window loses the focus", () => {
    render(<Busy />);
    const save = screen.getByRole("button", { name: "Save" });
    save.focus();
    fireEvent.click(save);
    const saving = screen.getByRole("button", { name: "Saving…" });
    // The window blurs: the button gets a blur but stays the active element.
    fireEvent.focusOut(saving);
    expect(saving).toBe(document.activeElement);
    expect(saving).not.toHaveAttribute("disabled");
  });

  it("a focus moved while the window is in the background is caught when the window has it back", () => {
    render(<Busy />);
    const save = screen.getByRole("button", { name: "Save" });
    save.focus();
    fireEvent.click(save);
    const saving = screen.getByRole("button", { name: "Saving…" });
    // The window blurs: still held.
    fireEvent.focusOut(saving);
    // A script moves the focus while the window is in the background; no
    // blur reaches the button (the browser sent it when the window blurred).
    const swallow = (e: Event) => {
      if (e.target === saving) e.stopImmediatePropagation();
    };
    window.addEventListener("focusout", swallow, true);
    act(() => screen.getByRole("button", { name: "Done" }).focus());
    window.removeEventListener("focusout", swallow, true);
    expect(saving).not.toHaveAttribute("disabled");
    // The window has the focus back: the button no longer has it.
    act(() => {
      window.dispatchEvent(new FocusEvent("focus"));
    });
    expect(saving).toBeDisabled();
    expect(saving).not.toHaveAttribute("aria-disabled");
  });

  it("a button disabled before it has the focus is natively disabled", () => {
    render(
      <Button type="button" disabled>
        Next
      </Button>,
    );
    const next = screen.getByRole("button", { name: "Next" });
    expect(next).toBeDisabled();
    expect(next).not.toHaveAttribute("aria-disabled");
  });

  it("passes the caller's focus handlers and aria-disabled through", () => {
    const onFocus = vi.fn();
    const onBlur = vi.fn();
    render(
      <Button type="button" aria-disabled onFocus={onFocus} onBlur={onBlur}>
        Draft
      </Button>,
    );
    const draft = screen.getByRole("button", { name: "Draft" });
    expect(draft).toHaveAttribute("aria-disabled", "true");
    act(() => draft.focus());
    act(() => draft.blur());
    expect(onFocus).toHaveBeenCalledTimes(1);
    expect(onBlur).toHaveBeenCalledTimes(1);
  });
});
