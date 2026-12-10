import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { BreakAfter } from "./BreakAfter";

describe("BreakAfter", () => {
  it("marks a break after each separator but the last, leaving the text as it is", () => {
    render(
      <table>
        <tbody>
          <tr>
            <td>
              <BreakAfter text="paused_awaiting_input" separator="_" />
            </td>
          </tr>
        </tbody>
      </table>,
    );
    const cell = screen.getByRole("cell");
    // Each mark is an empty, aria-hidden span (its zero-width space is drawn
    // by CSS, .break-mark): the cell reads, copies and is found as one word.
    expect(Array.from(cell.childNodes, (n) => (n.nodeType === Node.TEXT_NODE ? n.textContent : `<${(n as Element).className}>`))).toEqual([
      "paused_",
      "<break-mark>",
      "awaiting_",
      "<break-mark>",
      "input",
    ]);
    for (const mark of cell.querySelectorAll("span")) {
      expect(mark.getAttribute("aria-hidden")).toBe("true");
      expect(mark.childNodes).toHaveLength(0);
    }
    expect(cell.textContent).toBe("paused_awaiting_input");
    expect(screen.getByRole("cell", { name: "paused_awaiting_input" })).toBe(cell);
    // No inline-block pieces and no <wbr>: Chromium reads both with a space.
    expect(cell.querySelector(".inline-block, wbr")).toBeNull();
  });

  it("adds no mark where nothing follows a separator, or there is none", () => {
    for (const [text, marks] of [
      ["a//b", 2],
      ["trailing/", 0],
      ["/leading", 1],
      ["plain", 0],
      ["", 0],
    ] as const) {
      const { container, unmount } = render(<BreakAfter text={text} separator="/" />);
      expect(container.querySelectorAll(".break-mark"), text).toHaveLength(marks);
      expect(container.textContent, text).toBe(text);
      unmount();
    }
  });
});
