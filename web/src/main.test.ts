import { screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// The production start of a page: main.tsx loads the one catalog the page
// needs, then the app. Every other test has all the catalogs in place
// (vitest.setup.ts); here the real module loads them.
vi.unmock("@/app/lib/i18n/catalogs");

const originalLocation = window.location;

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  sessionStorage.clear();
  document.body.innerHTML = '<div id="root"></div>';
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 401 })));
});

afterEach(() => {
  vi.doUnmock("./start");
  vi.doUnmock("@/app/lib/i18n/catalogs");
  Object.defineProperty(window, "location", { configurable: true, value: originalLocation });
  window.history.replaceState({}, "", "/");
  document.body.innerHTML = "";
});

describe("starting a page", () => {
  it("has the language in place before any module translates its labels", async () => {
    window.history.replaceState({}, "", "/login?lang=de");
    await import("./main");
    expect(await screen.findByRole("button", { name: "Anmelden" })).toBeInTheDocument();
    expect(document.documentElement.lang).toBe("de");

    // Both are translated once, while their module loads.
    const { route } = await import("./App");
    expect(route("/settings").title).toBe("Allgemein — Einstellungen");
    const { DEFAULT_BOOTSTRAP } = await import("./app/lib/bootstrap");
    expect(DEFAULT_BOOTSTRAP.branding.loginTitle).toBe("Willkommen an Bord.");
  });

  it("loads the page's catalog and no other, and says when code asks for one that is not there", async () => {
    window.history.replaceState({}, "", "/?lang=de");
    vi.doMock("./start", () => ({ start: vi.fn() }));
    await import("./main");
    const { start } = await import("./start");
    await waitFor(() => expect(start).toHaveBeenCalled());

    const { LANGUAGES, translate } = await import("./app/lib/i18n");
    const { loadedCatalog } = await import("./app/lib/i18n/catalogs");
    expect(LANGUAGES.map((l) => l.value).filter((l) => loadedCatalog(l))).toEqual(["en", "de"]);
    expect(() => translate("es", "Save")).toThrow("the es catalog is not loaded yet");
  });

  it("can load every language offered", async () => {
    const { LANGUAGES, translate } = await import("./app/lib/i18n");
    const { loadCatalog } = await import("./app/lib/i18n/catalogs");
    for (const { value } of LANGUAGES) {
      await loadCatalog(value);
      if (value !== "en") expect(translate(value, "Save"), value).not.toBe("Save");
    }
  });
});

describe("a page that could not start", () => {
  let reload: ReturnType<typeof vi.fn>;
  const failed = new TypeError("Failed to fetch dynamically imported module: https://x/assets/de-old.js");

  function openAt(search: string) {
    window.history.replaceState({}, "", `/${search}`);
    reload = vi.fn();
    Object.defineProperty(window, "location", {
      configurable: true,
      value: { ...originalLocation, href: originalLocation.href, search, reload },
    });
    vi.spyOn(console, "error").mockImplementation(() => {});
  }

  it("reloads by itself once when the catalog does not download, then offers a reload in English", async () => {
    openAt("?lang=ar");
    vi.doMock("@/app/lib/i18n/catalogs", async (original) => ({
      ...(await original<typeof import("./app/lib/i18n/catalogs")>()),
      loadCatalog: () => Promise.reject(failed),
    }));
    await import("./main");
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("alert")).toBeNull();

    // The reload landed on the same failure.
    vi.resetModules();
    await import("./main");
    expect(await screen.findByRole("alert")).toHaveTextContent("Something went wrong");
    expect(document.documentElement.lang).toBe("en");
    expect(document.documentElement.dir).toBe("ltr");
    expect(reload).toHaveBeenCalledTimes(1);
    screen.getByRole("button", { name: "Reload" }).click();
    expect(reload).toHaveBeenCalledTimes(2);
    // The next load asks for Arabic again.
    expect(localStorage.getItem("elcano.language")).toBe("ar");
  });

  it("offers a reload in the page's language when the app does not start", async () => {
    openAt("?lang=de");
    vi.doMock("./start", () => ({ start: () => { throw new Error("boom"); } }));
    await import("./main");
    expect(await screen.findByRole("alert")).toHaveTextContent("Etwas ist schiefgelaufen");
    expect(document.documentElement.lang).toBe("de");
    expect(reload).not.toHaveBeenCalled();
  });
});
