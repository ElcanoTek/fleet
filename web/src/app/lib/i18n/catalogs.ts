import type { Language } from "./index";

// The translation catalogs, one file per language, loaded on demand.
//
// Each is about a megabyte. They used to be imported statically by index.ts,
// so every page, the sign-in page included, downloaded all of them in its
// entry script: 16.8 MB for the one language it shows, or for English, which
// needs none. Written as import(), each becomes a file of its own under
// /assets/, named by the hash of its content, so a browser also keeps it
// across releases that do not change it. tools/startup-budget.ts fails the
// build if one is ever part of another script again.
export type Catalog = Readonly<Record<string, string>>;

const files: Record<Exclude<Language, "en">, () => Promise<{ default: Catalog }>> = {
  es: () => import("./es.json"),
  pt: () => import("./pt.json"),
  de: () => import("./de.json"),
  fr: () => import("./fr.json"),
  it: () => import("./it.json"),
  hi: () => import("./hi.json"),
  bn: () => import("./bn.json"),
  uk: () => import("./uk.json"),
  zh: () => import("./zh.json"),
  ja: () => import("./ja.json"),
  ko: () => import("./ko.json"),
  ru: () => import("./ru.json"),
  ar: () => import("./ar.json"),
  he: () => import("./he.json"),
  pl: () => import("./pl.json"),
  nl: () => import("./nl.json"),
  tr: () => import("./tr.json"),
};

// English is the source text: its catalog is empty and always there.
const loaded: Partial<Record<Language, Catalog>> = { en: {} };

export function loadedCatalog(language: Language): Catalog | undefined {
  return loaded[language];
}

/**
 * loadCatalog downloads a language's catalog. main.tsx waits for the page's
 * own before it imports the app, because many modules translate their labels
 * once, as they load. It rejects when the file cannot be loaded.
 */
export async function loadCatalog(language: Language): Promise<void> {
  if (language === "en" || loaded[language]) return;
  loaded[language] = (await files[language]()).default;
}

/** The failure screen's way out when a catalog did not load (bootFailure.ts). */
export function leaveInEnglish(language: Language): void {
  loaded[language] = {};
}
