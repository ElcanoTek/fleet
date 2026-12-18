import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { ProjectVisibilityPill } from "./ProjectVisibilityPill";
import { panelBeside } from "@/test/panelBeside";

afterEach(cleanup);

// One Escape closes one layer (docs/WEB-UI-RULES.md, "Keyboard and focus").
describe("ProjectVisibilityPill's popover", () => {
  function open() {
    render(<ProjectVisibilityPill teamName="Sales" isOwner onOpenSettings={() => {}} />);
    const pill = screen.getByTestId("project-visibility-pill");
    fireEvent.click(pill);
    expect(screen.getByRole("dialog", { name: "Who sees this project" })).toBeTruthy();
    pill.focus();
    return pill;
  }

  it("closes on Escape, and uses it", () => {
    const pill = open();
    // fireEvent returns false for a key something marked used.
    expect(fireEvent.keyDown(pill, { key: "Escape" })).toBe(false);
    expect(screen.queryByRole("dialog", { name: "Who sees this project" })).toBeNull();
  });

  it("closes on the Escape the Customize panel beside the page passed on, and the panel stays", () => {
    const panel = panelBeside();
    const pill = open();
    fireEvent.keyDown(pill, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "Who sees this project" })).toBeNull();
    expect(panel.closed()).toBe(false);
    // The next one, with nothing open to take it, is the panel's.
    fireEvent.keyDown(pill, { key: "Escape" });
    expect(panel.closed()).toBe(true);
  });
});
