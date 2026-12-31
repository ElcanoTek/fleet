import { afterEach, describe, expect, it, vi } from "vitest";
import { getLanguage } from "@/app/lib/i18n";
import { BUILTIN_FORMATS, formatNumber } from "./numberFormat";

describe("formatNumber", () => {
  it.each([
    [1234.5, undefined, "1234.5"],
    [0.1 + 0.2, "General", "0.3"],
    [123456789012, "General", "123456789012"],
    [0.00126, "0.00%", "0.13%"],
    [0.285, "0%", "29%"],
    [0.0123456, "0.0000%", "1.2346%"],
    [0.0123, "#,##0.000%", "1.230%"],
    [1234567.891, "#,##0.00", "1,234,567.89"],
    [1.005, "0.00", "1.01"],
    [-1234.5, "$#,##0.00", "-$1,234.50"],
    [-1234.5, "$#,##0.00;($#,##0.00)", "($1,234.50)"],
    [1234.5, "[$$-en-US]#,##0.00", "$1,234.50"],
    [1234.5, "[$€-407] #,##0.00", "€ 1,234.50"],
    [1234.5, "\\$#,##0.00", "$1,234.50"],
    [-3, "#,##0;[Red]-#,##0", "-3"],
    [0, BUILTIN_FORMATS[44], "$ -"],
    [-12.5, BUILTIN_FORMATS[44], "$ (12.50)"],
    [1234567, '#,##0.0,"K"', "1,234.6K"],
    [1234567, '0.0,,"M"', "1.2M"],
    [7, "000", "007"],
    [12345, "0.00E+00", "1.23E+04"],
    [-0.001, "0.00", "0.00"],
  ])("%s as %s is %s", (value, code, shown) => {
    expect(formatNumber(value, code)).toBe(shown);
  });

  it.each([
    [46387, "MM/dd/yyyy", "12/31/2026"],
    [46387, "MMM dd, yyyy", "Dec 31, 2026"],
    [46387, "MMMM yyyy", "December 2026"],
    [46387, "yyyy-mm-dd", "2026-12-31"],
    [46387, "[$-409]ddd, d-mmm-yy;@", "Thu, 31-Dec-26"],
    [46387.75, "dd/MM/yyyy hh:mm AM/PM", "31/12/2026 06:00 PM"],
    [46387.5, "m/d/yy h:mm", "12/31/26 12:00"],
    [0.5 + 1 / 1440, "h:mm:ss", "12:01:00"],
    [1.5, "[h]:mm:ss", "36:00:00"],
    // Midnight stored a hair short of itself is midnight; a moment before it is not.
    [46387.99999999999, "yyyy-mm-dd", "2027-01-01"],
    [46387.999999, "yyyy-mm-dd", "2026-12-31"],
    [46387.999999, "yyyy-mm-dd hh:mm:ss", "2027-01-01 00:00:00"],
    [61.25 / 86_400, BUILTIN_FORMATS[47], "01:01.3"],
    [61.25 / 86_400, "mm:ss.000", "01:01.250"],
    [61.6 / 86_400, "mm:ss", "01:02"],
    [90_061 / 86_400, "[h]:mm:ss", "25:01:01"],
    [1, "yyyy-mm-dd", "1900-01-01"],
  ])("%s as %s is %s", (value, code, shown) => {
    expect(formatNumber(value, code)).toBe(shown);
  });

  it("counts days from 1904 when the workbook does", () => {
    expect(formatNumber(46387 - 1462, "yyyy-mm-dd", true)).toBe("2026-12-31");
  });

  it("writes Excel's own short date in the reader's order", () => {
    const local = new Date(Date.UTC(2026, 11, 31)).toLocaleDateString(getLanguage(), { timeZone: "UTC" });
    expect(formatNumber(46387, BUILTIN_FORMATS[14])).toBe(local);
  });

  it("shows the plain number for a code it does not know", () => {
    expect(formatNumber(5551234567, "(000) 000-0000")).toBe("5551234567");
    expect(formatNumber(0.5, "# ?/?")).toBe("0.5");
    expect(formatNumber(2000, "[>=1000]0.0,\"k\";0")).toBe("2000");
    expect(formatNumber(-5, "yyyy-mm-dd")).toBe("-5");
    // One day past the last one Excel has.
    expect(formatNumber(2958466, "yyyy-mm-dd")).toBe("2958466");
  });
});

describe("formatNumber in another language", () => {
  afterEach(() => {
    vi.doUnmock("@/app/lib/i18n");
    vi.resetModules();
  });
  it("writes separators and months as the reader does, and keeps the sign", async () => {
    vi.resetModules();
    vi.doMock("@/app/lib/i18n", () => ({ getLanguage: () => "de" }));
    const { formatNumber } = await import("./numberFormat");
    expect(formatNumber(-1234.5, "#,##0.00")).toBe("-1.234,50");
    expect(formatNumber(-0.001, "#,##0.00")).toBe("0,00");
    expect(formatNumber(46387, "d. mmmm yyyy")).toBe("31. Dezember 2026");
  });
});
