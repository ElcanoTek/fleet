import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { LongRepliesRow } from "./LongRepliesRow";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function stub(prefs: { muted: boolean; push: boolean }, put?: () => Response) {
  const fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
    if (init?.method !== "PUT") return new Response(JSON.stringify(prefs));
    return put?.() ?? new Response(JSON.stringify({ ...prefs, ...JSON.parse(String(init.body)) }));
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

describe("Settings: long replies", () => {
  it("is on by default and turns off with one click", async () => {
    const fetchMock = stub({ muted: false, push: true });
    render(<LongRepliesRow />);
    const toggle = await screen.findByRole("switch", { name: "Long replies" });
    expect(toggle).toBeChecked();
    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).not.toBeChecked());
    expect(fetchMock).toHaveBeenLastCalledWith(
      "/api/reply-alert-prefs",
      expect.objectContaining({ method: "PUT", body: JSON.stringify({ muted: true }) }),
    );
  });

  it("stays as it was, and says so, when the save fails", async () => {
    stub({ muted: false, push: true }, () => new Response("", { status: 500 }));
    render(<LongRepliesRow />);
    const toggle = await screen.findByRole("switch", { name: "Long replies" });
    fireEvent.click(toggle);
    expect(await screen.findByText(/Couldn't save your long reply preference\./)).toBeInTheDocument();
    expect(toggle).toBeChecked();
  });

  it("is not there when the server sends no notifications", async () => {
    const fetchMock = stub({ muted: false, push: false });
    const { container } = render(<LongRepliesRow />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    await Promise.resolve();
    expect(container).toBeEmptyDOMElement();
  });
});
