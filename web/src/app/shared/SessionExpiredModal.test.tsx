import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setBootstrapForTest } from "@/app/lib/bootstrap";
import { __resetSessionExpiryForTests, notifySessionExpired } from "./sessionExpiry";
import { SessionExpiredModal } from "./SessionExpiredModal";

const nav = vi.hoisted(() => ({ pathname: "/chat" }));
vi.mock("@/app/lib/navigation", () => ({ usePathname: () => nav.pathname }));

describe("SessionExpiredModal", () => {
  const originalLocation = window.location;
  let assign: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    __resetSessionExpiryForTests();
    setBootstrapForTest(null);
    nav.pathname = "/chat";
    assign = vi.fn();
    Object.defineProperty(window, "location", {
      configurable: true,
      value: {
        ...originalLocation,
        pathname: "/chat",
        search: "?c=conv_123",
        hash: "#section",
        assign,
      },
    });
  });

  afterEach(() => {
    Object.defineProperty(window, "location", {
      configurable: true,
      value: originalLocation,
    });
    setBootstrapForTest(null);
    vi.unstubAllGlobals();
  });

  it("stays hidden until the session expires, then renders an accessible modal with Sign in again", () => {
    render(<SessionExpiredModal />);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    act(() => notifySessionExpired());

    const dialog = screen.getByRole("dialog", { name: "Session expired" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(dialog).toHaveTextContent("Your session has expired. Sign in again to continue.");

    const signInBtn = screen.getByRole("button", { name: "Sign in again" });
    expect(signInBtn).toBeInTheDocument();

    // Clicking Escape does not dismiss the blocking expired-session modal.
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.getByRole("dialog", { name: "Session expired" })).toBeInTheDocument();

    fireEvent.click(signInBtn);
    // Passes pathname + search (omitting #hash, which Go's safeReturnPath rejects).
    expect(assign).toHaveBeenCalledWith("/login?return_to=%2Fchat%3Fc%3Dconv_123");
  });

  it("offers sign-in in a new tab, and closes when this tab is returned to signed in", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => Response.json({ email: "alice@example.com" })),
    );
    render(<SessionExpiredModal />);
    act(() => notifySessionExpired());

    const link = screen.getByRole("link", { name: "Sign in in a new tab" });
    expect(link).toHaveAttribute("href", "/login");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(screen.getByRole("dialog")).toHaveAccessibleDescription(
      /including attached files, sign in in a new tab, then come back here/,
    );

    act(() => void window.dispatchEvent(new Event("focus")));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(assign).not.toHaveBeenCalled();
  });

  it("never renders or starts probing on signed-out pages", async () => {
    const fetchMock = vi.fn(async () => new Response("", { status: 401 }));
    vi.stubGlobal("fetch", fetchMock);
    act(() => notifySessionExpired());

    for (const pathname of ["/login", "/no-access", "/shared/tok123"]) {
      nav.pathname = pathname;
      const { unmount } = render(<SessionExpiredModal />);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      unmount();
    }
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
