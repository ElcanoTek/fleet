import { describe, expect, it, vi } from "vitest";
import { route } from "@/App";

// Mark each translated string, so a title shows the catalog key it was read
// with rather than that key's English.
vi.mock("@/app/lib/i18n", async (original) => {
  const i18n = await original<typeof import("@/app/lib/i18n")>();
  return { ...i18n, t: (source: string) => `«${source}»` };
});

// The server titles these pages itself before the bundle loads
// (internal/webui/spa.go), with its copy of the catalog's translation of the
// same key (pageTitleMessages in internal/webui/language.go, held to the
// catalogs by TestServerFallbackMatchesCatalog and TestPageTitlesMatchCatalog).
// The SPA then sets the title from the catalog. A different key here changes
// the tab title when the bundle loads, which the Go tests cannot see: change
// spa.go and pageTitleMessages with it.
describe("tab titles of the pages the server also titles", () => {
  it.each([
    ["/patrols", "Patrols"],
    ["/analytics", "Analytics"],
    ["/help", "Guides"],
    ["/help/chat", "Chat guide"],
    ["/help/operations-center", "Background tasks guide"],
  ])("%s is titled with the catalog key %j", (path, key) => {
    expect(route(path).title).toBe(`«${key}»`);
  });
});
