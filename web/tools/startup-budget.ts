// What a page downloads before it can show anything, and how much of that is
// allowed. vite.config.ts runs both functions on every production build, so
// `npm run build` (the CI web job, `make build`, a release) fails when a
// change breaks the budget.
//
// The entry script once grew from under 2 MB to 16.8 MB with nothing to notice
// it: every new language was a static import of another megabyte.

/** The parts of a Rolldown output chunk this reads. */
export type Chunk = {
  type: "chunk";
  fileName: string;
  code: string;
  isEntry: boolean;
  /** Source files bundled into the chunk. */
  moduleIds: readonly string[];
  /** Chunks loaded with this one (static imports). */
  imports: readonly string[];
  /** Chunks it loads later (import()). */
  dynamicImports: readonly string[];
};
export type Bundle = Record<string, Chunk | { type: "asset" }>;

// Budgets in bytes of minified JavaScript, before compression. Each leaves
// about a third above the size when it was set (December 2026; the entry, tiny
// anyway, twice), so ordinary work passes, and one catalog or a new large
// library does not. Raise one only for something every page needs at once.
export const BUDGETS = {
  // The entry script alone (10 kB): the language, where its catalog is, the
  // failure card. The catalog's download starts when it has run.
  entry: 20_000,
  // Entry and app shell (323 kB): React, the route table, the notices.
  shell: 430_000,
  // Shell and any one page's own scripts (1.74 MB for /chat, the largest;
  // 340 kB for /login).
  page: 2_300_000,
};

const CATALOG = /\/src\/app\/lib\/i18n\/[a-z]{2}\.json$/;
const APP = /\/src\/start\.tsx$/;

function chunksOf(bundle: Bundle): Chunk[] {
  return Object.values(bundle).filter((out): out is Chunk => out.type === "chunk");
}

function withImports(bundle: Bundle, roots: readonly Chunk[]): Set<Chunk> {
  const seen = new Set<Chunk>();
  const visit = (chunk: Chunk) => {
    if (seen.has(chunk)) return;
    seen.add(chunk);
    for (const name of chunk.imports) {
      const next = bundle[name];
      if (next?.type === "chunk") visit(next);
    }
  };
  roots.forEach(visit);
  return seen;
}

function startChunks(bundle: Bundle): { entry: Chunk; app?: Chunk } {
  const chunks = chunksOf(bundle);
  const entry = chunks.find((chunk) => chunk.isEntry);
  const app = chunks.find((chunk) => chunk.moduleIds.some((id) => APP.test(id)));
  if (!entry) throw new Error("startup budget: the build has no entry chunk");
  return { entry, app };
}

/**
 * appPreloads names the app's scripts for index.html to preload. The entry
 * imports the app only once the catalog is there; without this the browser
 * would learn of these files only then, one round trip later.
 */
export function appPreloads(bundle: Bundle): string[] {
  const { entry, app } = startChunks(bundle);
  if (!app) return [];
  const already = withImports(bundle, [entry]);
  return [...withImports(bundle, [app])].filter((chunk) => !already.has(chunk)).map((chunk) => chunk.fileName);
}

/** startupProblems says what a build gets wrong, one line each; none is a pass. */
export function startupProblems(bundle: Bundle, budgets = BUDGETS): string[] {
  const problems: string[] = [];
  const { entry, app } = startChunks(bundle);

  // A catalog is a file of its own, loaded by import() for the one language in
  // use. Bundled with code, or imported statically by some page, it is a
  // megabyte for people who read another language.
  const catalogs = new Set<string>();
  for (const chunk of chunksOf(bundle)) {
    const languages = chunk.moduleIds.filter((id) => CATALOG.test(id));
    if (languages.length === 0) continue;
    if (chunk.moduleIds.length > 1) {
      problems.push(`${chunk.fileName} bundles the catalog ${languages.map((id) => id.replace(/^.*\//, "")).join(", ")} with other modules`);
      continue;
    }
    catalogs.add(chunk.fileName);
    if (chunk.imports.length > 0) {
      problems.push(`${chunk.fileName}, a catalog, imports ${chunk.imports.join(", ")}: its hash then changes with theirs`);
    }
  }
  for (const chunk of chunksOf(bundle)) {
    for (const name of chunk.imports) {
      if (catalogs.has(name)) problems.push(`${chunk.fileName} imports the catalog ${name} statically`);
    }
  }

  const check = (what: string, roots: Chunk[], budget: number) => {
    const size = [...withImports(bundle, roots)].reduce((sum, chunk) => sum + Buffer.byteLength(chunk.code), 0);
    if (size > budget) problems.push(`${what} is ${size} bytes of JavaScript, over its budget of ${budget}`);
  };
  check(`the entry script (${entry.fileName})`, [entry], budgets.entry);
  if (!app) return [...problems, "no script holds src/start.tsx, which main.tsx imports once the language is loaded"];
  check("the app shell every page loads", [entry, app], budgets.shell);
  for (const name of app.dynamicImports) {
    const page = bundle[name];
    if (page?.type !== "chunk") continue;
    const source = page.moduleIds.at(-1)?.replace(/^.*\/src\//, "src/") ?? name;
    check(`the page ${source}`, [entry, app, page], budgets.page);
  }
  return problems;
}
