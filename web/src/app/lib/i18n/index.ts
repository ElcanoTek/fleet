import es from "./es.json";
import pt from "./pt.json";
import { readPref, writePref } from "@/app/shared/lib/storage";

export type Language = "en" | "es" | "pt";
export const LANGUAGE_KEY = "elcano.language";
export const LANGUAGE_COOKIE = "elcano_language";
export const LANGUAGES: readonly { value: Language; label: string }[] = [
  { value: "en", label: "English" },
  { value: "es", label: "Español" },
  { value: "pt", label: "Português" },
];

export function supportedLanguage(value: string | null | undefined): Language | null {
  const base = value?.trim().toLowerCase().split(/[-_]/)[0];
  return base === "en" || base === "es" || base === "pt" ? base : null;
}

export function detectLanguage(): Language {
  if (typeof window === "undefined") return "en";
  const requested = supportedLanguage(new URLSearchParams(window.location.search).get("lang"));
  const saved = supportedLanguage(readPref(LANGUAGE_KEY));
  const cookie = typeof document === "undefined" ? null : document.cookie.split(";")
    .map((part) => part.trim()).find((part) => part.startsWith(`${LANGUAGE_COOKIE}=`))?.split("=")[1];
  return requested ?? saved ?? supportedLanguage(cookie) ?? supportedLanguage(navigator.language) ?? "en";
}

// Language changes reload this document: module-level menu definitions and
// cached API labels then use the same language as components. No translated
// value is written back to a record or used as a protocol identifier.
const language = detectLanguage();
export function getLanguage(): Language { return language; }

export function rememberLanguage(next: Language): void {
  writePref(LANGUAGE_KEY, next);
  // This is a host-only display preference, not a session credential. The
  // cookie also carries it across a full-page SSO round trip when localStorage
  // is denied, and lets the Go gateway pass the preference to central Auth.
  try {
    document.cookie = `${LANGUAGE_COOKIE}=${next}; Path=/; Max-Age=31536000; SameSite=Lax${window.location.protocol === "https:" ? "; Secure" : ""}`;
  } catch { /* A denied preference store must not prevent sign-in. */ }
}

export function languageURL(next: Language, href: string): string {
  const url = new URL(href);
  url.searchParams.set("lang", next);
  return url.href;
}

export function changeLanguage(next: Language): void {
  if (!supportedLanguage(next)) return;
  rememberLanguage(next);
  // The URL also preserves the choice when the browser denies storage.
  window.location.assign(languageURL(next, window.location.href));
}

const catalogs: Record<Language, Readonly<Record<string, string>>> = { en: {}, es, pt };

// Bootstrap contains public branding copy for everyone, and the full bundle
// catalog only after /client-config has authorized this session. Read it
// without importing bootstrap.ts: its default strings also use this module.
function bundleMessages(): Readonly<Record<string, string>> {
  if (typeof document === "undefined") return {};
  try {
    const source = document.getElementById("fleet-bootstrap")?.textContent;
    if (!source) return {};
    const boot = JSON.parse(source) as {
      localizations?: Record<string, Record<string, string>>;
      branding?: { localizations?: Record<string, Record<string, string>> };
    };
    return boot.localizations?.[language] ?? boot.branding?.localizations?.[language] ?? {};
  } catch {
    return {};
  }
}

let bundleCatalog = bundleMessages();

export function setBundleLocalizations(localizations?: Record<string, Record<string, string>>): void {
  bundleCatalog = localizations?.[language] ?? {};
}

function lookup(catalog: Readonly<Record<string, string>>, source: string): string | undefined {
  if (!Object.hasOwn(catalog, source)) return undefined;
  const value = catalog[source];
  return typeof value === "string" ? value : undefined;
}

/** Engine-owned UI copy never consults the deployment bundle catalog. */
export function t(source: string, values: readonly unknown[] = []): string {
  return translate(language, source, values);
}

/**
 * A word that describes a thing takes that thing's gender and number in
 * Spanish and Portuguese: an active patrol is "activa", an active chat
 * "activo", a list of archived chats "Archivados". English writes the word
 * once, so a message whose translation depends on its noun names that noun
 * after "\u0004", gettext's context mark: t("active\u0004patrol"). The
 * catalogs translate each pair ("active\u0004patrol": "activa"), and English
 * shows the words before the mark ("active"). The patrol badge in Admin →
 * Chats read "ACTIVO" for a "patrulla" while it shared the tasks' "active"
 * (QA #2102). tools/check-localizations.cjs keeps a word the catalogs
 * translate per noun from being used without one.
 */
const NOUN_CONTEXT = "\u0004";
function englishText(source: string): string {
  const mark = source.indexOf(NOUN_CONTEXT);
  return mark < 0 ? source : source.slice(0, mark);
}

export function translate(locale: Language, source: string, values: readonly unknown[] = []): string {
  if (typeof source !== "string") return "";
  return interpolate(lookup(catalogs[locale], source) ?? englishText(source), values);
}

/** Only for bundle-owned branding and metadata, never engine UI or user records.
 * A deployment's wording wins over the engine's translation of the same key. */
export function bundleText(source: string, values: readonly unknown[] = []): string {
  if (typeof source !== "string") return "";
  return interpolate(lookup(bundleCatalog, source) ?? lookup(catalogs[language], source) ?? englishText(source), values);
}

function interpolate(message: string, values: readonly unknown[]): string {
  return message.replace(/\{(\d+)\}/g, (whole, index: string) => {
    return Number(index) < values.length ? String(values[Number(index)]) : whole;
  });
}

export function formatNumber(value: number, options?: Intl.NumberFormatOptions): string {
  return new Intl.NumberFormat(language, options).format(value);
}

export function formatFixed(value: number, digits: number): string {
  // Keep the existing toFixed rounding contract; only presentation changes.
  return formatNumber(Number(value.toFixed(digits)), { minimumFractionDigits: digits, maximumFractionDigits: digits, useGrouping: false });
}

export function formatDate(value: Date | number, options?: Intl.DateTimeFormatOptions): string {
  return new Intl.DateTimeFormat(language, options).format(value);
}

const listFormats = new Map<Intl.ListFormatType, Intl.ListFormat>();
function listFormat(type: Intl.ListFormatType): Intl.ListFormat {
  let format = listFormats.get(type);
  if (!format) listFormats.set(type, (format = new Intl.ListFormat(language, { type })));
  return format;
}

/**
 * formatList writes a list the way the interface language does: "Monday,
 * Wednesday, and Friday" in English, "lunes, miércoles y viernes" in Spanish
 * and "segunda-feira, quarta-feira e sexta-feira" in Portuguese, with no
 * comma before the last item there, and Spanish's "e" before an "i" sound.
 * Commas and a translated "and" glued by hand got that wrong in at least one
 * of them, so a list a person reads in a sentence is written here.
 */
export function formatList(items: readonly string[], type: Intl.ListFormatType = "conjunction"): string {
  return listFormat(type).format(items);
}

/** The same list in pieces, for rich.tsx's richList to put React nodes in:
 * an "element" part's value is the index of the item it stands for. The
 * items are laid out as neutral placeholders ("x0", "x1", …), because a
 * Spanish joiner reads the next word: "y" turns to "e" before an "i" sound
 * and "o" to "u" before an "o" sound or an "8" or "11", which a bare index
 * would trigger ("7 u 8"). A node's words are not known here, so its list
 * takes the plain "y" and "o". */
export function formatListParts(count: number, type: Intl.ListFormatType = "conjunction"): { type: "element" | "literal"; value: string }[] {
  return listFormat(type)
    .formatToParts(Array.from({ length: count }, (_, i) => `x${i}`))
    .map((part) => (part.type === "element" ? { type: "element", value: part.value.slice(1) } : part));
}

/**
 * sentenceStart gives text that starts a label of its own the capital its
 * first word takes there. Intl writes weekday and month names as the
 * language does inside a sentence: "Monday" in English, but "lunes" and
 * "segunda-feira" in Spanish and Portuguese, which capitalise one only where
 * it starts the text. So a date that opens a heading, a list item or a
 * tooltip ("Lunes, 14 dic") goes through here, and one inside a sentence
 * ("Próxima ejecución lun, 14 dic") does not. An English date already
 * starts with one.
 */
export function sentenceStart(text: string): string {
  return text.charAt(0).toLocaleUpperCase(language) + text.slice(1);
}
