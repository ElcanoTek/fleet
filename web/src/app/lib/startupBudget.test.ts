import { describe, expect, it } from "vitest";
import { appPreloads, startupProblems, type Bundle, type Chunk } from "../../../tools/startup-budget";

const chunk = (fileName: string, modules: string[], rest: Partial<Chunk> = {}): Chunk => ({
  type: "chunk",
  fileName,
  code: "x".repeat(10),
  isEntry: false,
  moduleIds: modules.map((id) => `/web/src/${id}`),
  imports: [],
  dynamicImports: [],
  ...rest,
});

function bundle(...chunks: Chunk[]): Bundle {
  return { "index.css": { type: "asset" }, ...Object.fromEntries(chunks.map((c) => [c.fileName, c])) };
}

const entry = chunk("index.js", ["app/lib/i18n/index.ts", "main.tsx"], { isEntry: true, dynamicImports: ["de.js", "start.js"] });
const app = chunk("start.js", ["App.tsx", "start.tsx"], { imports: ["index.js", "react.js"], dynamicImports: ["chat.js"] });
const react = chunk("react.js", ["react.js"]);
const chat = chunk("chat.js", ["app/chat/page.tsx"], { imports: ["index.js"] });
const de = chunk("de.js", ["app/lib/i18n/de.json"]);
const budgets = { entry: 10, shell: 30, page: 40 };

describe("the startup budget", () => {
  it("passes a build inside it", () => {
    expect(startupProblems(bundle(entry, app, react, chat, de), budgets)).toEqual([]);
  });

  it("counts the scripts each one imports", () => {
    expect(startupProblems(bundle(entry, app, react, chat, de), { entry: 9, shell: 29, page: 39 })).toEqual([
      "the entry script (index.js) is 10 bytes of JavaScript, over its budget of 9",
      "the app shell every page loads is 30 bytes of JavaScript, over its budget of 29",
      "the page src/app/chat/page.tsx is 40 bytes of JavaScript, over its budget of 39",
    ]);
  });

  it("refuses a catalog bundled with code, or imported statically by a page", () => {
    const withCatalog = { ...entry, moduleIds: ["/web/src/app/lib/i18n/es.json", ...entry.moduleIds] };
    expect(startupProblems(bundle(withCatalog, app, react, chat, de), budgets)).toContain(
      "index.js bundles the catalog es.json with other modules",
    );
    expect(startupProblems(bundle(entry, app, react, { ...chat, imports: ["de.js"] }, de), budgets)).toContain(
      "chat.js imports the catalog de.js statically",
    );
    expect(startupProblems(bundle(entry, app, react, chat, { ...de, imports: ["index.js"] }), budgets)[0]).toMatch(
      /^de\.js, a catalog, imports index\.js/,
    );
  });

  it("preloads the app's scripts, not the entry's or a page's", () => {
    expect(appPreloads(bundle(entry, app, react, chat, de))).toEqual(["start.js", "react.js"]);
  });
});
