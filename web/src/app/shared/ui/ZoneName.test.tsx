import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ZoneName } from "./ZoneName";

describe("ZoneName", () => {
  it("may break after each slash, its text the zone as it is", () => {
    const { container } = render(
      <span data-testid="zone">
        <ZoneName zone="America/Argentina/Buenos_Aires" />
      </span>,
    );
    // A break after "America/" and after "Argentina/" (BreakAfter's marks),
    // none after the last piece.
    const marks = container.querySelectorAll(".break-mark");
    expect(Array.from(marks, (m) => m.previousSibling?.textContent)).toEqual(["America/", "Argentina/"]);
    // Copied or read aloud, it is the zone a person can paste into TZ= or
    // the API: the marks are empty and aria-hidden (CSS draws their
    // zero-width space), with no break tags, zero-width or soft-hyphen
    // characters in the text.
    for (const mark of marks) {
      expect(mark.getAttribute("aria-hidden")).toBe("true");
      expect(mark.childNodes).toHaveLength(0);
    }
    expect(container.textContent).toBe("America/Argentina/Buenos_Aires");
    expect(container.querySelector("wbr")).toBeNull();
  });

  it("leaves text with no slash as it is", () => {
    for (const zone of ["UTC", "Daily", ""]) {
      const { container, unmount } = render(
        <span>
          <ZoneName zone={zone} />
        </span>,
      );
      expect(container.textContent).toBe(zone);
      expect(container.querySelectorAll(".break-mark")).toHaveLength(0);
      unmount();
    }
  });
});
