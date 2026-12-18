import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { SettingsSearch } from "./SettingsSearch";

const pushMock = vi.fn();
let adminMode: "admin" | "member" | "loading" = "admin";

vi.mock("@/app/lib/navigation", () => ({
  useRouter: () => ({ push: pushMock, replace: vi.fn() }),
}));
vi.mock("./useIsAdmin", () => ({
  useIsAdmin: () => adminMode,
}));

afterEach(() => {
  cleanup();
  pushMock.mockReset();
  adminMode = "admin";
});

describe("SettingsSearch", () => {
  it("shows both user and admin settings for admins and navigates on Enter", () => {
    adminMode = "admin";
    render(<SettingsSearch />);

    const input = screen.getByTestId("settings-search-input");
    fireEvent.change(input, { target: { value: "approval" } });

    const list = screen.getByTestId("settings-search-results");
    expect(list).toHaveTextContent("Approval alerts (my mute preferences)");
    expect(list).toHaveTextContent("Approval alerts (workspace rules)");

    // Select second result and press Enter.
    fireEvent.keyDown(input, { key: "ArrowDown" });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(pushMock).toHaveBeenCalledTimes(1);
    expect(["/settings", "/settings/admin/alerts"]).toContain(pushMock.mock.calls[0][0]);
  });

  it("hides admin-only settings from members", () => {
    adminMode = "member";
    render(<SettingsSearch />);

    const input = screen.getByTestId("settings-search-input");
    fireEvent.change(input, { target: { value: "pii" } });

    expect(screen.getByTestId("settings-search-results")).toHaveTextContent(
      "No settings match your search.",
    );

    fireEvent.change(input, { target: { value: "approval" } });
    const list = screen.getByTestId("settings-search-results");
    expect(list).toHaveTextContent("Approval alerts (my mute preferences)");
    expect(list).not.toHaveTextContent("Approval alerts (workspace rules)");
  });

  it("focuses on '/' shortcut and closes on Escape", () => {
    render(<SettingsSearch />);
    const input = screen.getByTestId("settings-search-input");

    fireEvent.keyDown(window, { key: "/" });
    expect(document.activeElement).toBe(input);

    fireEvent.change(input, { target: { value: "theme" } });
    expect(screen.getByTestId("settings-search-results")).toBeInTheDocument();

    fireEvent.keyDown(input, { key: "Escape" });
    expect(screen.queryByTestId("settings-search-results")).toBeNull();
  });

  it("uses logical inline start/end classes for RTL layout mirroring", () => {
    const { container } = render(<SettingsSearch />);
    const input = screen.getByTestId("settings-search-input");
    expect(input).toHaveClass("ps-9", "pe-14");

    const searchIcon = container.querySelector("svg");
    expect(searchIcon).toHaveClass("start-3");

    const trailingBadgeWrapper = input.nextElementSibling;
    expect(trailingBadgeWrapper).toHaveClass("end-2");

    fireEvent.change(input, { target: { value: "theme" } });
    const list = screen.getByTestId("settings-search-results");
    expect(list).toHaveClass("inset-x-0");
    const firstOption = list.querySelector('[role="option"]');
    expect(firstOption).toHaveClass("text-start");
  });
});
