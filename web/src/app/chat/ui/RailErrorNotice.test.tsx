import { afterEach, describe, expect, it, vi } from "vitest";
import { useRef, useState } from "react";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { DialogShell } from "@/app/shared/ui/DialogShell";
import { RailErrorNotice, type RailErrorNoticeHandle } from "./RailErrorNotice";

// The chat sidebar's error line waits behind a dialog opened after it and
// comes back when the dialog closes. It says something failed, so it keeps
// its five seconds for then (FU-85 review), as an error toast does.

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

function Page() {
  const notice = useRef<RailErrorNoticeHandle | null>(null);
  const [dialog, setDialog] = useState(false);
  return (
    <>
      <button type="button" onClick={() => notice.current?.show("Couldn't move the chat — network error.")}>
        fail
      </button>
      <button type="button" onClick={() => setDialog(true)}>
        open dialog
      </button>
      {dialog ? (
        <DialogShell label="Delete chat?" scrimLabel="Close" onDismiss={() => setDialog(false)}>
          <button type="button" onClick={() => setDialog(false)}>
            cancel
          </button>
        </DialogShell>
      ) : null}
      <RailErrorNotice ref={notice} />
    </>
  );
}

const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

describe("RailErrorNotice", () => {
  it("keeps the time it has left while a dialog hides it", () => {
    vi.useFakeTimers();
    render(<Page />);
    click("fail");
    expect(screen.getByRole("alert")).toHaveTextContent("Couldn't move the chat — network error.");
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    click("open dialog");
    expect(screen.queryByRole("alert")).toBeNull();
    act(() => {
      vi.advanceTimersByTime(60_000);
    });
    click("cancel");
    expect(screen.getByRole("alert")).toHaveTextContent("Couldn't move the chat — network error.");
    act(() => {
      vi.advanceTimersByTime(3900);
    });
    expect(screen.getByRole("alert")).toBeInTheDocument();
    act(() => {
      vi.advanceTimersByTime(200);
    });
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
