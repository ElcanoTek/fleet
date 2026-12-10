import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ZoneName } from "./ZoneName";

describe("ZoneName", () => {
  it("breaks a zone into pieces after each slash, its text the zone as it is", () => {
    const { container } = render(
      <span data-testid="zone">
        <ZoneName zone="America/Argentina/Buenos_Aires" />
      </span>,
    );
    const pieces = Array.from(container.querySelectorAll("span.inline-block"), (s) => s.textContent);
    expect(pieces).toEqual(["America/", "Argentina/", "Buenos_Aires"]);
    // Copied or read aloud, it is the zone a person can paste into TZ= or
    // the API: no break marks, no zero-width or soft-hyphen characters.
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
      expect(container.querySelectorAll("span.inline-block")).toHaveLength(0);
      unmount();
    }
  });
});
