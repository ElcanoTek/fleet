import { expect, it } from "vitest";
import { useBrowserLocale } from "./browserLocale";

// A test may switch the browser's language more than once; the second call
// replaces the first rather than wrapping it.
it("switches the browser's language twice in one test", () => {
  const day = new Date(Date.UTC(2026, 11, 24, 12));
  useBrowserLocale("de-DE");
  expect(day.toLocaleDateString(undefined, { timeZone: "UTC" })).toBe("24.12.2026");
  useBrowserLocale("en-GB");
  expect(day.toLocaleDateString(undefined, { timeZone: "UTC" })).toBe("24/12/2026");
  expect((1234.5).toLocaleString()).toBe("1,234.5");
  expect(new Intl.DateTimeFormat(undefined, { timeZone: "UTC" }).format(day)).toBe("24/12/2026");
  expect(navigator.language).toBe("en-GB");
});
