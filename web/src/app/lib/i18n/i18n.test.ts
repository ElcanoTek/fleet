import { afterEach, describe, expect, it, vi } from "vitest";
import es from "./es.json";
import pt from "./pt.json";
import de from "./de.json";
import fr from "./fr.json";
import itCatalog from "./it.json";
import hi from "./hi.json";
import bn from "./bn.json";
import uk from "./uk.json";
import zh from "./zh.json";
import ja from "./ja.json";
import ko from "./ko.json";
import ru from "./ru.json";
import ar from "./ar.json";
import he from "./he.json";
import pl from "./pl.json";
import nl from "./nl.json";
import tr from "./tr.json";
import { detectLanguage, isRTL, LANGUAGE_KEY, languageDir, languageURL, rememberLanguage, supportedLanguage, translate } from ".";

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  document.cookie = "elcano_language=; Path=/; Max-Age=0";
  document.documentElement.removeAttribute("dir");
  document.documentElement.removeAttribute("lang");
  window.history.replaceState({}, "", "/");
});

describe("language selection", () => {
  it("normalizes regional browser languages and rejects unsupported languages", () => {
    expect(supportedLanguage("es-MX")).toBe("es");
    expect(supportedLanguage("pt-BR")).toBe("pt");
    expect(supportedLanguage("en-GB")).toBe("en");
    expect(supportedLanguage("de-DE")).toBe("de");
    expect(supportedLanguage("fr-CA")).toBe("fr");
    expect(supportedLanguage("it-IT")).toBe("it");
    expect(supportedLanguage("hi-IN")).toBe("hi");
    expect(supportedLanguage("bn-BD")).toBe("bn");
    expect(supportedLanguage("uk-UA")).toBe("uk");
    expect(supportedLanguage("zh-CN")).toBe("zh");
    expect(supportedLanguage("ja-JP")).toBe("ja");
    expect(supportedLanguage("ko-KR")).toBe("ko");
    expect(supportedLanguage("ru-RU")).toBe("ru");
    expect(supportedLanguage("ar-EG")).toBe("ar");
    expect(supportedLanguage("he-IL")).toBe("he");
    expect(supportedLanguage("iw-IL")).toBe("he");
    expect(supportedLanguage("iw")).toBe("he");
    expect(supportedLanguage("pl-PL")).toBe("pl");
    expect(supportedLanguage("nl-NL")).toBe("nl");
    expect(supportedLanguage("tr-TR")).toBe("tr");
    expect(supportedLanguage("sv")).toBeNull();
    expect(supportedLanguage(null)).toBeNull();
  });

  it("identifies RTL languages and sets document direction on selection", () => {
    expect(isRTL("ar")).toBe(true);
    expect(isRTL("he")).toBe(true);
    expect(isRTL("ru")).toBe(false);
    expect(isRTL("en")).toBe(false);
    expect(languageDir("ar")).toBe("rtl");
    expect(languageDir("he")).toBe("rtl");
    expect(languageDir("ru")).toBe("ltr");
    expect(languageDir("en")).toBe("ltr");
    rememberLanguage("ar");
    expect(document.documentElement.lang).toBe("ar");
    expect(document.documentElement.dir).toBe("rtl");
    rememberLanguage("ru");
    expect(document.documentElement.lang).toBe("ru");
    expect(document.documentElement.dir).toBe("ltr");
  });

  it("prefers an explicit URL, then a saved choice, then the browser", () => {
    vi.spyOn(navigator, "languages", "get").mockReturnValue(["pt-BR", "en-US"]);
    vi.spyOn(navigator, "language", "get").mockReturnValue("pt-BR");
    expect(detectLanguage()).toBe("pt");
    localStorage.setItem(LANGUAGE_KEY, "es");
    expect(detectLanguage()).toBe("es");
    window.history.replaceState({}, "", "/settings?lang=en");
    expect(detectLanguage()).toBe("en");
    window.history.replaceState({}, "", "/settings?lang=unsupported");
    expect(detectLanguage()).toBe("es");
  });

  it("walks navigator.languages in preference order and falls back to navigator.language", () => {
    vi.spyOn(navigator, "languages", "get").mockReturnValue(["cs-CZ", "uk-UA", "en-US"]);
    vi.spyOn(navigator, "language", "get").mockReturnValue("cs-CZ");
    expect(detectLanguage()).toBe("uk");

    vi.spyOn(navigator, "languages", "get").mockReturnValue(["sv-SE", "iw-IL"]);
    expect(detectLanguage()).toBe("he");

    vi.spyOn(navigator, "languages", "get").mockReturnValue(["sv-SE", "nl-BE"]);
    expect(detectLanguage()).toBe("nl");

    vi.spyOn(navigator, "languages", "get").mockReturnValue([]);
    vi.spyOn(navigator, "language", "get").mockReturnValue("ru-RU");
    expect(detectLanguage()).toBe("ru");
  });

  it("works when storage is unavailable and keeps existing navigation state", () => {
    vi.spyOn(window, "localStorage", "get").mockImplementation(() => { throw new Error("blocked"); });
    window.history.replaceState({}, "", "/settings?lang=pt");
    expect(detectLanguage()).toBe("pt");
    expect(languageURL("es", "https://app.example/settings?tab=general#language"))
      .toBe("https://app.example/settings?tab=general&lang=es#language");
  });

  it("keeps the selected language across sign-in redirects when localStorage is denied", () => {
    vi.spyOn(window, "localStorage", "get").mockImplementation(() => { throw new Error("blocked"); });
    rememberLanguage("es");
    expect(document.cookie).toContain("elcano_language=es");
    window.history.replaceState({}, "", "/chat");
    expect(detectLanguage()).toBe("es");
  });
});

describe("translations", () => {
  it("preserves unknown text and interpolates values without reinterpreting them", () => {
    expect(translate("es", "Save")).toBe("Guardar");
    expect(translate("pt", "Cancel")).toBe("Cancelar");
    expect(translate("es", "User-owned content")).toBe("User-owned content");
    expect(translate("pt", "Chat {0}", ["<script>{1}</script>"]))
      .toBe("Chat <script>{1}</script>");
    expect(translate("en", "Chat {0}", [42])).toBe("Chat 42");
  });

  it("has matching catalogs with every interpolation preserved", () => {
    const allCatalogs = [es, pt, de, fr, itCatalog, hi, bn, uk, zh, ja, ko, ru, ar, he, pl, nl, tr];
    const baseKeys = Object.keys(es).sort();
    for (const catalog of allCatalogs.slice(1)) {
      expect(Object.keys(catalog).sort()).toEqual(baseKeys);
    }
    const placeholders = (text: string) => [...text.matchAll(/\{\d+\}/g)].map((m) => m[0]).sort();
    for (const catalog of allCatalogs) {
      for (const [source, message] of Object.entries(catalog)) {
        expect(message.trim(), source).not.toBe("");
        expect(placeholders(message), source).toEqual(placeholders(source));
      }
    }
  });
});
