import { loadedCatalog, type Catalog } from "./catalogs";
import { readPref, writePref } from "@/app/shared/lib/storage";

export type Language = "en" | "es" | "pt" | "de" | "fr" | "it" | "hi" | "bn" | "uk" | "zh" | "ja" | "ko" | "ru" | "ar" | "he" | "pl" | "nl" | "tr";
export const LANGUAGE_KEY = "elcano.language";
export const LANGUAGE_COOKIE = "elcano_language";
export const LANGUAGES: readonly { value: Language; label: string }[] = [
  { value: "en", label: "English" },
  { value: "es", label: "Español" },
  { value: "pt", label: "Português" },
  { value: "de", label: "Deutsch" },
  { value: "fr", label: "Français" },
  { value: "it", label: "Italiano" },
  { value: "hi", label: "हिन्दी" },
  { value: "bn", label: "বাংলা" },
  { value: "uk", label: "Українська" },
  { value: "zh", label: "中文" },
  { value: "ja", label: "日本語" },
  { value: "ko", label: "한국어" },
  { value: "ru", label: "Русский" },
  { value: "ar", label: "العربية" },
  { value: "he", label: "עברית" },
  { value: "pl", label: "Polski" },
  { value: "nl", label: "Nederlands" },
  { value: "tr", label: "Türkçe" },
];

const SUPPORTED_LANGUAGES = new Set<string>(LANGUAGES.map((entry) => entry.value));
const RTL_LANGUAGES = new Set<Language>(["ar", "he"]);

export function isRTL(lang: Language = language): boolean {
  return RTL_LANGUAGES.has(lang);
}

export function languageDir(lang: Language = language): "rtl" | "ltr" {
  return isRTL(lang) ? "rtl" : "ltr";
}

export function supportedLanguage(value: string | null | undefined): Language | null {
  const raw = value?.trim().toLowerCase().split(/[-_]/)[0];
  const base = raw === "iw" ? "he" : raw;
  return base && SUPPORTED_LANGUAGES.has(base) ? (base as Language) : null;
}

function browserLanguage(): Language | null {
  if (typeof navigator === "undefined") return null;
  if (Array.isArray(navigator.languages) && navigator.languages.length > 0) {
    for (const candidate of navigator.languages) {
      const matched = supportedLanguage(candidate);
      if (matched) return matched;
    }
  }
  return supportedLanguage(navigator.language);
}

export function detectLanguage(): Language {
  if (typeof window === "undefined") return "en";
  const requested = supportedLanguage(new URLSearchParams(window.location.search).get("lang"));
  const saved = supportedLanguage(readPref(LANGUAGE_KEY));
  const cookie = typeof document === "undefined" ? null : document.cookie.split(";")
    .map((part) => part.trim()).find((part) => part.startsWith(`${LANGUAGE_COOKIE}=`))?.split("=")[1];
  return requested ?? saved ?? supportedLanguage(cookie) ?? browserLanguage() ?? "en";
}

// Language changes reload this document: module-level menu definitions and
// cached API labels then use the same language as components. No translated
// value is written back to a record or used as a protocol identifier.
const language = detectLanguage();
export function getLanguage(): Language { return language; }

export function rememberLanguage(next: Language): void {
  if (typeof document !== "undefined") {
    document.documentElement.lang = next;
    document.documentElement.dir = languageDir(next);
  }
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

// The engine catalog of a language. This page's own is loaded before any app
// module runs (main.tsx), so a missing one means code asked too early, or for
// a language the page never loaded, and would show English by mistake. That
// fails loudly under the dev server and in the tests; in production English
// text is better than no page.
function engineCatalog(locale: Language): Catalog {
  const catalog = loadedCatalog(locale);
  if (!catalog && import.meta.env.DEV) throw new Error(`the ${locale} catalog is not loaded yet (docs/LOCALIZATION.md)`);
  return catalog ?? {};
}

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

function lookup(catalog: Catalog, source: string): string | undefined {
  if (!Object.hasOwn(catalog, source)) return undefined;
  const value = catalog[source];
  return typeof value === "string" ? value : undefined;
}

/** Engine-owned UI copy never consults the deployment bundle catalog. */
export function t(source: string, values: readonly unknown[] = []): string {
  return translate(language, source, values);
}

/**
 * Quote marks belong to the language: English writes “Q3”, Spanish «Q3»
 * (with “ ” only inside « »). The Portuguese catalog writes «Q3» too, the
 * European usage, though it has been pt-BR since #2463, which
 * quotes “Q3” (an open choice, docs/LOCALIZATION.md). A message that quotes
 * a value writes the quotes in the message (t("Share “{0}”", [title])), and
 * its translations write their own. quoted() is for a quoted value no
 * message holds: a label or a list item ("search «zebra»", a log step's
 * query). It is also for one quoted name that fills many messages, some of
 * them shared with uses that do not quote it: MoveChatConfirmDialog fills
 * twelve with a chat's title, and its "Delete {0}?" is the project dialogs'
 * unquoted heading too. Its message is "“{0}”", translated «{0}», so English
 * quote characters glued around a value in code (`“${title}”`) never reach a
 * Spanish or Portuguese page (QA #2102); tools/check-localizations.cjs
 * refuses those, and translations that wrap a value in “ ” or " "
 * (docs/LOCALIZATION.md). errors.ts quotes a server message's plain %q
 * value with it too.
 */
export function quoted(value: string): string {
  return t("“{0}”", [value]);
}

/**
 * A count decides the words around it in Spanish and Portuguese: the noun,
 * its article and adjectives, the participle and the verb ("1 chat
 * compartido pasará", "2 chats compartidos pasarán"), where English often
 * changes only the noun's "s". So a message with a count is written twice,
 * whole: tCount(n, "1 shared chat will become Only you", "{0} shared chats
 * will become Only you"). `one` is the message for a count of 1, in the
 * words that say 1 ("1 file", "One action…", "Every minute", or n's
 * placeholder before the singular noun, "{0} attachment"); `other` is the
 * message for every other count, 0 included. `values` fill the placeholders
 * of both messages (`{0}` is n when they are left out), so a count shown
 * formatted is passed formatted: tCount(n, "1 token", "{0} tokens",
 * [formatNumber(n)]). Both messages are string literals at the call, so
 * tools/check-localizations.cjs reads them like any t() message; it accepts
 * a message that puts a count before a plural noun ("{0} files") only as
 * the `other` of a tCount (or richCount, lib/i18n/rich) whose n is that
 * count, or under a never-one comment for a count that is never 1 there
 * (docs/LOCALIZATION.md).
 */
export function tCount(n: number, one: string, other: string, values: readonly unknown[] = [n]): string {
  return t(countForm(n, one, other), values);
}

/**
 * countForm is the one place a count chooses between a message's two forms:
 * tCount and richCount (lib/i18n/rich) call it, and the check refuses it
 * anywhere else, where it would hide both messages from the check. English
 * and Spanish put exactly 1 in the singular and every other count (0, 1.5,
 * 2, 21) in the plural, so two forms are all they need, and a one-form may
 * say 1 in words. A language whose plural rules put more counts in the
 * singular (French 0 and 1.5, Russian 21) or have more forms would choose
 * here with Intl.PluralRules, and its singular messages would show {0}
 * rather than a written 1. Such languages ship today, and this is wrong for
 * them: the French, Russian, Ukrainian, Polish, Arabic and Hebrew catalogs
 * get the two-form rule ("2 результатов"; an open issue from QA #2102,
 * FU-87). Portuguese gets the exactly-1 rule here too, which is European
 * Portuguese's (Intl.PluralRules("pt-PT")), though the catalog has been
 * Brazilian Portuguese since #2463: Intl.PluralRules("pt") and "pt-BR" put
 * 0 and 1.5 in the singular, and this does not follow them (an open choice,
 * docs/LOCALIZATION.md; tCount.test.tsx pins both).
 */
export function countForm(n: number, one: string, other: string): string {
  return n === 1 ? one : other;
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
  return interpolate(lookup(engineCatalog(locale), source) ?? englishText(source), values);
}

/** Only for bundle-owned branding and metadata, never engine UI or user records.
 * A deployment's wording wins over the engine's translation of the same key. */
export function bundleText(source: string, values: readonly unknown[] = []): string {
  if (typeof source !== "string") return "";
  return interpolate(lookup(bundleCatalog, source) ?? lookup(engineCatalog(language), source) ?? englishText(source), values);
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
