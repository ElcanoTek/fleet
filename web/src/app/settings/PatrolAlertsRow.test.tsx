import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { PatrolAlertsRow } from "./PatrolAlertsRow";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function stub(prefs: { muted: boolean; push: boolean; email: boolean }, put?: () => Response) {
  const fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
    if (init?.method !== "PUT") return new Response(JSON.stringify(prefs));
    return put?.() ?? new Response(JSON.stringify({ ...prefs, ...JSON.parse(String(init.body)) }));
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

describe("Settings: patrol alerts", () => {
  it("is on by default and turns off with one click", async () => {
    const fetchMock = stub({ muted: false, push: false, email: true });
    render(<PatrolAlertsRow />);
    const toggle = await screen.findByRole("switch", { name: "Patrol alerts" });
    expect(toggle).toBeChecked();
    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).not.toBeChecked());
    expect(fetchMock).toHaveBeenLastCalledWith(
      "/api/patrol-alert-prefs",
      expect.objectContaining({ method: "PUT", body: JSON.stringify({ muted: true }) }),
    );
  });

  it("stays as it was, and says so, when the save fails", async () => {
    stub({ muted: false, push: true, email: false }, () => new Response("", { status: 500 }));
    render(<PatrolAlertsRow />);
    const toggle = await screen.findByRole("switch", { name: "Patrol alerts" });
    fireEvent.click(toggle);
    expect(await screen.findByText(/Couldn't save your patrol alert preference\./)).toBeInTheDocument();
    expect(toggle).toBeChecked();
  });

  it("is not there when the server can send neither", async () => {
    const fetchMock = stub({ muted: false, push: false, email: false });
    const { container } = render(<PatrolAlertsRow />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    await Promise.resolve();
    expect(container).toBeEmptyDOMElement();
  });
});
