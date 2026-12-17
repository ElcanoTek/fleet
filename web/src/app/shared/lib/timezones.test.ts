import { afterEach, describe, expect, it, vi } from "vitest";
import {
  browserTimeZone,
  formatTimeZoneLabel,
  isValidTimeZone,
  sameTimeZone,
  timeZoneOptions,
} from "./timezones";
import { useBrowserLocale } from "@/test/browserLocale";

describe("timezones", () => {
  it("resolves the browser zone to a valid IANA name", () => {
    expect(isValidTimeZone(browserTimeZone())).toBe(true);
  });

  it("validates zone names", () => {
    expect(isValidTimeZone("America/New_York")).toBe(true);
    expect(isValidTimeZone("UTC")).toBe(true);
    expect(isValidTimeZone("Mars/Olympus_Mons")).toBe(false);
    expect(isValidTimeZone("")).toBe(false);
  });

  // The servers load a zone with Go's time.LoadLocation, which reads the zone
  // file by its exact name: Intl's case-insensitive lookup and its offset
  // zones would let a form send names the server refuses.
  it("accepts a zone only as the zone database spells it", () => {
    expect(isValidTimeZone("america/new_york")).toBe(false);
    expect(isValidTimeZone("utc")).toBe(false);
    expect(isValidTimeZone("+05:00")).toBe(false);
    expect(isValidTimeZone("-0300")).toBe(false);
    expect(isValidTimeZone("US/Eastern")).toBe(true);
    expect(isValidTimeZone("Etc/GMT+5")).toBe(true);
  });

  describe("on a runtime without Temporal", () => {
    afterEach(() => vi.unstubAllGlobals());

    it("still refuses a wrong case and offsets, and keeps aliases", () => {
      vi.stubGlobal("Temporal", undefined);
      expect(isValidTimeZone("america/new_york")).toBe(false);
      expect(isValidTimeZone("+05:00")).toBe(false);
      expect(isValidTimeZone("America/New_York")).toBe(true);
      expect(isValidTimeZone("US/Eastern")).toBe(true);
      expect(isValidTimeZone("Mars/Olympus_Mons")).toBe(false);
    });
  });

  it("lists UTC first and always includes the requested zones", () => {
    const zones = timeZoneOptions("America/New_York", "Etc/GMT+5");
    expect(zones[0]).toBe("UTC");
    expect(zones).toContain("America/New_York");
    expect(zones).toContain("Etc/GMT+5");
    expect(new Set(zones).size).toBe(zones.length);
  });

  it("labels a zone with its abbreviation at the given instant", () => {
    const summer = new Date(Date.UTC(2026, 6, 1, 12));
    const winter = new Date(Date.UTC(2026, 0, 15, 12));
    expect(formatTimeZoneLabel("America/New_York", summer)).toBe("America/New_York (EDT)");
    expect(formatTimeZoneLabel("America/New_York", winter)).toBe("America/New_York (EST)");
    expect(formatTimeZoneLabel("UTC", summer)).toBe("UTC");
  });

  it("treats IANA aliases as the same zone", () => {
    expect(sameTimeZone("US/Eastern", "America/New_York")).toBe(true);
    expect(sameTimeZone("Etc/UTC", "UTC")).toBe(true);
    expect(sameTimeZone("America/Chicago", "America/New_York")).toBe(false);
  });
});

// QA #2102 follow-up: the abbreviation was always American English ("EDT")
// whatever the page's language. It is the interface language's own now, and
// not the browser's.
describe("a zone's abbreviation in each interface language", () => {
  afterEach(() => {
    window.history.replaceState(null, "", "/");
    vi.resetModules();
  });

  const summer = new Date(Date.UTC(2026, 6, 1, 12));
  const winter = new Date(Date.UTC(2026, 0, 15, 12));
  // An offset's sign is U+2212, so "(GMT−4)" never breaks after a hyphen.
  it.each([
    ["en", "America/New_York (EDT)", "America/Sao_Paulo (GMT\u22123)"],
    ["es", "America/New_York (GMT\u22124)", "America/Sao_Paulo (GMT\u22123)"],
    ["pt", "America/New_York (GMT\u22124)", "America/Sao_Paulo (BRT)"],
  ])("%s, in a German browser", async (language, newYork, saoPaulo) => {
    useBrowserLocale("de-DE");
    window.history.replaceState(null, "", `/?lang=${language}`);
    vi.resetModules();
    const { formatTimeZoneLabel: label } = await import("./timezones");
    expect(label("America/New_York", summer)).toBe(newYork);
    expect(label("America/Sao_Paulo", winter)).toBe(saoPaulo);
    expect(label("UTC", summer)).toBe("UTC");
  });
});
