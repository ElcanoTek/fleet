import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { TransferChatDialog } from "./TransferChatDialog";

// What a transfer does (the new owner gets everything, its patrols pause, you
// lose access) is the dialog's description, so a screen reader reads it when
// the dialog opens, not only the title (QA #2102). A transfer stops no reply:
// the server refuses it while one is running, so the list says nothing of one.

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("TransferChatDialog", () => {
  it("reads out what the transfer does when it opens", () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    render(
      <TransferChatDialog conversationId="c1" title="Q3 recap" onClose={() => {}} onTransferred={() => {}} />,
    );
    const dialog = screen.getByRole("dialog", { name: "Transfer ownership" });
    const described = document.getElementById(dialog.getAttribute("aria-describedby") ?? "");
    expect(described).toHaveTextContent("They get everything in the chat: the messages, the files and the dashboard.");
    expect(described).toHaveTextContent("You lose access to it, unless they share it with you.");
    // Nothing is asked of the server until the transfer is confirmed.
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("reads them out in Spanish", async () => {
    window.history.replaceState(null, "", "/?lang=es");
    vi.resetModules();
    try {
      const { TransferChatDialog: Localized } = await import("./TransferChatDialog");
      render(<Localized conversationId="c1" title="Q3" onClose={() => {}} onTransferred={() => {}} />);
      const dialog = screen.getByRole("dialog");
      const described = document.getElementById(dialog.getAttribute("aria-describedby") ?? "");
      expect(described).toHaveTextContent("Pierdes el acceso, salvo que esa persona lo comparta contigo.");
    } finally {
      window.history.replaceState(null, "", "/");
      vi.resetModules();
    }
  });
});
