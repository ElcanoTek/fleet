import { afterEach, describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { ChatToastProvider, useChatToast } from "./ChatToasts";
import { DialogShell } from "@/app/shared/ui/DialogShell";

// FU-85 (QA #2102): the chat's toasts sit at the bottom of the screen, above
// every dialog, so one still up when a dialog opened covered the dialog's
// footer. Like the shared Toast, it waits behind a dialog opened after it.

function Page() {
  const { notify } = useChatToast();
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => notify({ message: "Moved to Alpha.", durationMs: 0 })}>
        page toast
      </button>
      <button type="button" onClick={() => setOpen(true)}>
        open dialog
      </button>
      {open ? (
        <DialogShell label="Share" scrimLabel="Close share" onDismiss={() => setOpen(false)}>
          <button type="button" onClick={() => notify({ message: "Link copied.", durationMs: 0 })}>
            dialog toast
          </button>
          <button type="button" onClick={() => setOpen(false)}>
            close dialog
          </button>
        </DialogShell>
      ) : null}
    </>
  );
}

const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

describe("ChatToastProvider and dialogs", () => {
  it("draws its toasts on the page body, above whatever holds the provider", () => {
    render(
      <ChatToastProvider>
        <Page />
      </ChatToastProvider>,
    );
    click("page toast");
    expect(screen.getByTestId("chat-toast").parentElement?.parentElement).toBe(document.body);
  });

  it("keeps a toast raised before a dialog behind it until the dialog closes", () => {
    render(
      <ChatToastProvider>
        <Page />
      </ChatToastProvider>,
    );
    click("page toast");
    expect(screen.getByTestId("chat-toast")).toHaveTextContent("Moved to Alpha.");

    click("open dialog");
    expect(screen.queryByTestId("chat-toast")).toBeNull();

    click("close dialog");
    expect(screen.getByTestId("chat-toast")).toHaveTextContent("Moved to Alpha.");
  });

  it("shows a toast raised in a dialog over it, replacing the one behind", () => {
    render(
      <ChatToastProvider>
        <Page />
      </ChatToastProvider>,
    );
    click("page toast");
    click("open dialog");
    expect(screen.queryByTestId("chat-toast")).toBeNull();
    click("dialog toast");
    expect(screen.getAllByTestId("chat-toast")).toHaveLength(1);
    expect(screen.getByTestId("chat-toast")).toHaveTextContent("Link copied.");

    click("close dialog");
    // One at a time: the newer one superseded the page's.
    expect(screen.getAllByTestId("chat-toast")).toHaveLength(1);
    expect(screen.getByTestId("chat-toast")).toHaveTextContent("Link copied.");
  });
});

// FU-85 review: every chat toast kept counting while a dialog hid it, so one
// saying something failed ("Couldn’t copy the link. Copy it from here: …")
// could run out unseen. A toast with a tone keeps its time for when the
// dialog closes; a confirmation's runs on.
describe("ChatToastProvider timing behind a dialog", () => {
  afterEach(() => vi.useRealTimers());

  function Timed({ tone }: { tone?: "error" | "warning" }) {
    const { notify } = useChatToast();
    const [open, setOpen] = useState(false);
    return (
      <>
        <button type="button" onClick={() => notify({ message: "Couldn’t pin “Alpha”. Try again.", tone })}>
          page toast
        </button>
        <button type="button" onClick={() => setOpen(true)}>
          open dialog
        </button>
        {open ? (
          <DialogShell label="Share" scrimLabel="Close share" onDismiss={() => setOpen(false)}>
            <button type="button" onClick={() => setOpen(false)}>
              close dialog
            </button>
          </DialogShell>
        ) : null}
      </>
    );
  }
  const waitBehindADialog = () => {
    click("page toast");
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    click("open dialog");
    act(() => {
      vi.advanceTimersByTime(60_000);
    });
    click("close dialog");
  };

  for (const tone of ["error", "warning"] as const) {
    it(`keeps ${tone === "error" ? "an" : "a"} ${tone}'s time while a dialog hides it`, () => {
      vi.useFakeTimers();
      render(
        <ChatToastProvider>
          <Timed tone={tone} />
        </ChatToastProvider>,
      );
      waitBehindADialog();
      expect(screen.getByTestId("chat-toast")).toHaveTextContent("Couldn’t pin");
      act(() => {
        vi.advanceTimersByTime(4900);
      });
      expect(screen.getByTestId("chat-toast")).toBeInTheDocument();
      act(() => {
        vi.advanceTimersByTime(200);
      });
      expect(screen.queryByTestId("chat-toast")).toBeNull();
    });
  }

  it("lets a confirmation's time run out behind a dialog", () => {
    vi.useFakeTimers();
    render(
      <ChatToastProvider>
        <Timed />
      </ChatToastProvider>,
    );
    waitBehindADialog();
    expect(screen.queryByTestId("chat-toast")).toBeNull();
  });
});
