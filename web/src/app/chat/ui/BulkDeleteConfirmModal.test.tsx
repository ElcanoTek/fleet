import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import {
  BulkDeleteConfirmModal,
  MAX_COUNTED_SHARED_CHATS,
  SHARED_COUNT_CONCURRENCY,
} from "./BulkDeleteConfirmModal";

// The multi-select delete (#279) must not be the quiet way around B33: when
// the selection holds team-shared chats, it names the team's loss with the
// summed shared-file count.

function stubOutputs(counts: Record<string, number | "fail">) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    const id = /conversations\/([^/]+)\/outputs/.exec(url)?.[1] ?? "";
    const n = counts[id];
    if (n === undefined || n === "fail") return new Response("nope", { status: 500 });
    return new Response(
      JSON.stringify({ outputs: [], total: n, shared_count: n, team_visible: true }),
      { status: 200 },
    );
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("BulkDeleteConfirmModal", () => {
  it("without shared chats keeps today's copy and fetches nothing", () => {
    const fetchMock = stubOutputs({});
    render(<BulkDeleteConfirmModal count={3} onCancel={() => {}} onConfirm={() => {}} />);
    const dialog = screen.getByRole("dialog", { name: "Delete 3 conversations?" });
    expect(dialog).toHaveTextContent("3 conversations will be removed. This cannot be undone.");
    expect(screen.queryByTestId("bulk-delete-shared-loss")).toBeNull();
    expect(screen.queryByTestId("bulk-delete-schedules")).toBeNull();
    expect(screen.getByTestId("bulk-delete-replying")).toBeEmptyDOMElement();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("says the selection's patrols and timers stop (QA #2102)", () => {
    stubOutputs({});
    render(
      <BulkDeleteConfirmModal
        count={3}
        scheduleNote="2 of these have patrols or timers, which stop too."
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    expect(screen.getByTestId("bulk-delete-schedules")).toHaveTextContent("2 of these have patrols or timers, which stop too.");
  });

  it("says the selection's running replies stop, before its patrols (QA #2102)", () => {
    stubOutputs({});
    render(
      <BulkDeleteConfirmModal
        count={3}
        replyNote="2 of these chats are still replying; deleting them stops those replies."
        scheduleNote="One of these has a patrol or timer, which stops too."
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    expect(screen.getByRole("dialog", { name: "Delete 3 conversations?" })).toHaveTextContent(
      "3 conversations will be removed. This cannot be undone." +
        "2 of these chats are still replying; deleting them stops those replies." +
        "One of these has a patrol or timer, which stops too.",
    );
  });

  // Everything the confirm warns about is its description, so a screen
  // reader reads it when the dialog opens, not only the heading (QA #2102).
  it("reads out every warning when it opens", () => {
    stubOutputs({});
    render(
      <BulkDeleteConfirmModal
        count={3}
        replyNote="2 of these chats are still replying; deleting them stops those replies."
        scheduleNote="One of these has a patrol or timer, which stops too."
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "Delete 3 conversations?" });
    const described = document.getElementById(dialog.getAttribute("aria-describedby") ?? "");
    expect(described).toContainElement(screen.getByTestId("bulk-delete-replying"));
    expect(described).toContainElement(screen.getByTestId("bulk-delete-schedules"));
    expect(described).toHaveTextContent("3 conversations will be removed. This cannot be undone.");
  });

  // The page asks the server which of the chats are still replying when the
  // confirm opens (runningReplies.ts); the delete waits for that answer, past
  // its countdown, until the page has it (or gives up on it). The line's
  // polite live region is there from the start, so the answer is read out
  // when it lands.
  it("holds the delete while the replies are being checked, then reads the line out", () => {
    vi.useFakeTimers();
    stubOutputs({});
    const onConfirm = vi.fn();
    const { rerender } = render(
      <BulkDeleteConfirmModal count={2} checkingReplies onCancel={() => {}} onConfirm={onConfirm} />,
    );
    const line = screen.getByTestId("bulk-delete-replying");
    expect(line).toHaveAttribute("aria-live", "polite");
    expect(line).toBeEmptyDOMElement();
    act(() => {
      vi.advanceTimersByTime(3_100);
    });
    const button = screen.getByRole("button", { name: "Checking…" });
    expect(button).toBeDisabled();
    fireEvent.click(button);
    expect(onConfirm).not.toHaveBeenCalled();
    rerender(
      <BulkDeleteConfirmModal
        count={2}
        replyNote="One of these chats is still replying; deleting it stops that reply."
        onCancel={() => {}}
        onConfirm={onConfirm}
      />,
    );
    expect(screen.getByTestId("bulk-delete-replying")).toBe(line);
    expect(line).toHaveTextContent("One of these chats is still replying; deleting it stops that reply.");
    fireEvent.click(screen.getByRole("button", { name: "Delete 2" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("names the team and the summed shared files of the shared chats", async () => {
    stubOutputs({ a: 2, b: 3 });
    render(
      <BulkDeleteConfirmModal
        count={4}
        sharedLoss={[{ conversationIds: ["a", "b"], team: "Elcano" }]}
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    await waitFor(() =>
      expect(screen.getByTestId("bulk-delete-shared-loss")).toHaveTextContent(
        "2 of these are shared with Elcano. Elcano loses access to them and their 5 shared files. Teammates who branched them keep their copies.",
      ),
    );
  });

  it("names every team a selection spans, with the files summed across all", async () => {
    stubOutputs({ a: 1, b: 2, c: 0, d: 4 });
    render(
      <BulkDeleteConfirmModal
        count={5}
        sharedLoss={[
          { conversationIds: ["a", "b", "c"], team: "Quant" },
          { conversationIds: ["d"], team: "Ops" },
        ]}
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    await waitFor(() =>
      expect(screen.getByTestId("bulk-delete-shared-loss")).toHaveTextContent(
        "3 of these are shared with Quant and 1 with Ops. They lose access to them and their 7 shared files. Teammates who branched them keep their copies.",
      ),
    );
  });

  // QA #2102 follow-up: the teams were glued with ", " and a translated
  // " and "; each interface language writes its own list now.
  for (const [lang, lead] of [
    ["en", "1 of these is shared with Quant, 1 with Ops, and 1 with Risk."],
    ["es", "1 de estas está compartida con Quant, 1 con Ops y 1 con Risk."],
    ["pt", "1 destas está compartilhada com Quant, 1 com Ops e 1 com Risk."],
  ] as const) {
    it(`lists three teams as ${lang} writes a list`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { BulkDeleteConfirmModal: Localized } = await import("./BulkDeleteConfirmModal");
        stubOutputs({ a: 0, b: 0, c: 0 });
        render(
          <Localized
            count={3}
            sharedLoss={[
              { conversationIds: ["a"], team: "Quant" },
              { conversationIds: ["b"], team: "Ops" },
              { conversationIds: ["c"], team: "Risk" },
            ]}
            onCancel={() => {}}
            onConfirm={() => {}}
          />,
        );
        await waitFor(() => expect(screen.getByTestId("bulk-delete-shared-loss").textContent).toContain(lead));
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }

  it("counts with bounded concurrency", async () => {
    let inFlight = 0;
    let peak = 0;
    const fetchMock = vi.fn(async () => {
      inFlight++;
      peak = Math.max(peak, inFlight);
      await new Promise((r) => setTimeout(r, 5));
      inFlight--;
      return new Response(
        JSON.stringify({ outputs: [], total: 1, shared_count: 1, team_visible: true }),
        { status: 200 },
      );
    });
    vi.stubGlobal("fetch", fetchMock);
    const ids = Array.from({ length: MAX_COUNTED_SHARED_CHATS }, (_, i) => `c${i}`);
    render(
      <BulkDeleteConfirmModal
        count={ids.length}
        sharedLoss={[{ conversationIds: ids, team: "Elcano" }]}
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    await waitFor(() =>
      expect(screen.getByTestId("bulk-delete-shared-loss")).toHaveTextContent(
        `and their ${MAX_COUNTED_SHARED_CHATS} shared files`,
      ),
    );
    expect(fetchMock).toHaveBeenCalledTimes(MAX_COUNTED_SHARED_CHATS);
    expect(peak).toBeLessThanOrEqual(SHARED_COUNT_CONCURRENCY);
  });

  it("past the counting cap fetches nothing and uses the unnumbered copy at once", () => {
    const fetchMock = stubOutputs({});
    const ids = Array.from({ length: MAX_COUNTED_SHARED_CHATS + 1 }, (_, i) => `c${i}`);
    render(
      <BulkDeleteConfirmModal
        count={ids.length}
        sharedLoss={[{ conversationIds: ids, team: "Elcano" }]}
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    expect(screen.getByTestId("bulk-delete-shared-loss")).toHaveTextContent(
      `${ids.length} of these are shared with Elcano. Elcano loses access to them and their shared files.`,
    );
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("drops the number when a count fails", async () => {
    stubOutputs({ a: 2, b: "fail" });
    render(
      <BulkDeleteConfirmModal
        count={3}
        sharedLoss={[{ conversationIds: ["a", "b"], team: "Elcano" }]}
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    await waitFor(() =>
      expect(screen.getByTestId("bulk-delete-shared-loss")).toHaveTextContent(
        "2 of these are shared with Elcano. Elcano loses access to them and their shared files.",
      ),
    );
    expect(screen.getByTestId("bulk-delete-shared-loss")).not.toHaveTextContent(/\d shared file/);
  });

  it("one shared chat, no shared files: singular copy, no file clause", async () => {
    stubOutputs({ a: 0 });
    render(
      <BulkDeleteConfirmModal
        count={2}
        sharedLoss={[{ conversationIds: ["a"], team: "Elcano" }]}
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    );
    await waitFor(() =>
      expect(screen.getByTestId("bulk-delete-shared-loss")).toHaveTextContent(
        "1 of these is shared with Elcano. Elcano loses access to it. Teammates who branched it keep their copies.",
      ),
    );
  });

  it("confirms once the countdown ends and the count is known", async () => {
    stubOutputs({ a: 1 });
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const onConfirm = vi.fn();
    render(
      <BulkDeleteConfirmModal
        count={2}
        sharedLoss={[{ conversationIds: ["a"], team: "Elcano" }]}
        onCancel={() => {}}
        onConfirm={onConfirm}
      />,
    );
    await act(async () => {
      vi.advanceTimersByTime(3200);
    });
    const btn = await screen.findByRole("button", { name: "Delete 2" });
    expect(btn).toBeEnabled();
    fireEvent.click(btn);
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });
});
