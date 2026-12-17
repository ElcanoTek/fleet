import { vi } from "vitest";

type Format = (this: unknown, locales?: unknown, options?: unknown) => string;
const DATE_METHODS = ["toLocaleString", "toLocaleDateString", "toLocaleTimeString"] as const;
const INTL_FORMATTERS = ["DateTimeFormat", "NumberFormat", "ListFormat", "PluralRules", "RelativeTimeFormat", "DisplayNames"];
const datePrototype = Date.prototype as unknown as Record<(typeof DATE_METHODS)[number], Format>;
const numberPrototype = Number.prototype as unknown as Record<"toLocaleString", Format>;
// The runtime's own formatters, taken once when this module loads: a second
// call in one test wraps these, not the first call's spies, which would call
// themselves.
const realDate = Object.fromEntries(DATE_METHODS.map((method) => [method, datePrototype[method]])) as Record<(typeof DATE_METHODS)[number], Format>;
const realNumberToLocale = numberPrototype.toLocaleString;
const realIntl = Intl;

/**
 * useBrowserLocale makes `locale` the browser's own language for the rest of
 * a test: navigator.language, and the locale a date, number or list is
 * formatted in when a toLocale*String call or an Intl formatter names none.
 * jsdom takes that default from the Node process (en-US here), so a date
 * formatted without the interface language matched an English page by luck;
 * a person's browser is set to whatever they chose. vitest.config.ts restores
 * the spies and the Intl global after each test.
 */
export function useBrowserLocale(locale: string): void {
  const pick = (locales: unknown): unknown =>
    locales === undefined || (Array.isArray(locales) && locales.length === 0) ? locale : locales;
  vi.spyOn(navigator, "language", "get").mockReturnValue(locale);
  vi.spyOn(navigator, "languages", "get").mockReturnValue([locale]);

  for (const method of DATE_METHODS) {
    const original = realDate[method];
    vi.spyOn(datePrototype, method).mockImplementation(function (this: unknown, locales?: unknown, options?: unknown) {
      return original.call(this, pick(locales), options);
    });
  }
  vi.spyOn(numberPrototype, "toLocaleString").mockImplementation(function (this: unknown, locales?: unknown, options?: unknown) {
    return realNumberToLocale.call(this, pick(locales), options);
  });

  const intl = Object.create(realIntl) as Record<string, unknown>;
  for (const name of INTL_FORMATTERS) {
    const original = (realIntl as unknown as Record<string, (...args: unknown[]) => object>)[name];
    intl[name] = new Proxy(original, {
      construct: (target, [locales, ...rest]: unknown[]) => Reflect.construct(target, [pick(locales), ...rest]) as object,
      apply: (target, thisArg, [locales, ...rest]: unknown[]) => Reflect.apply(target, thisArg, [pick(locales), ...rest]) as object,
    });
  }
  vi.stubGlobal("Intl", intl);
}
