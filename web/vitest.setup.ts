// Vitest setup — loaded before every test file.
// Pulls in the jest-dom matchers (toBeInTheDocument, toHaveTextContent, etc).
import "@testing-library/jest-dom/vitest";

import { configure } from "@testing-library/react";
// The account record (shared/lib/account) is cached module-wide; a record one
// case's mocked fetch returned must not answer the next case's read.
import { afterEach, beforeEach, vi } from "vitest";
import { _resetMeForTests } from "@/app/shared/lib/account";

// Every catalog is loaded in tests. The app loads the one catalog its page
// needs before it starts (src/main.tsx); a test imports a component on its
// own, often in several languages, and reads its text at once. The loading
// itself is tested with the real module: src/main.test.ts, and Playwright.
vi.mock("@/app/lib/i18n/catalogs", async () => {
  const files = import.meta.glob<Record<string, string>>("./src/app/lib/i18n/??.json", { import: "default" });
  const all: Record<string, Record<string, string>> = { en: {} };
  await Promise.all(Object.entries(files).map(async ([file, load]) => {
    all[file.slice(-7, -5)] = await load();
  }));
  return { loadedCatalog: (language: string) => all[language], loadCatalog: async () => {}, leaveInEnglish: () => {} };
});

// Radix UI (@floating-ui/dom, ScrollArea, Select, Switch, Dialog) and cmdk
// rely on browser DOM APIs that jsdom omits by default. Install safe fallbacks
// only when absent so individual tests that spy on or save/restore them keep
// working unchanged.
if (typeof globalThis.ResizeObserver === "undefined") {
  globalThis.ResizeObserver = class ResizeObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
}
if (typeof Element !== "undefined") {
  Element.prototype.scrollIntoView ??= () => {};
}
if (typeof HTMLElement !== "undefined") {
  HTMLElement.prototype.hasPointerCapture ??= () => false;
  HTMLElement.prototype.setPointerCapture ??= () => {};
  HTMLElement.prototype.releasePointerCapture ??= () => {};
}

// findBy*/waitFor give up after 1 s by default. The full suite runs ~200 jsdom
// files in parallel, and on a loaded CI runner a multi-request flow (the patrol
// launchpad's settle-then-roll-back close, for one) can take just over that,
// failing a correct test. A longer ceiling only costs time when a test is
// already failing; a passing one still resolves as soon as its condition holds.
configure({ asyncUtilTimeout: 5000 });

afterEach(() => {
  _resetMeForTests();
});

// React.lazy chunks are loaded before each test (#2102 QA). The app lazy-loads
// its heavy renderers (the Markdown pipeline, code highlighting, generative
// cards, log Markdown) and shows plain text until the chunk lands, then swaps
// that node out. In a test the import is fresh in every file and lands
// whenever a busy machine gets to it, so a test that found the plain-text
// node and asserted on it a tick later failed when the swap fell in between,
// and one that read the rendered Markdown failed while the chunk still loaded.
// So here `lazy` starts its import as soon as the module that calls it loads,
// each test first waits for every import started so far, and a loaded chunk
// reaches React.lazy as a thenable that answers at once, which React.lazy
// renders without suspending.
//
// That means a lazy part created when its module loads never shows its
// Suspense fallback in vitest. To test a fallback, create the lazy inside the
// test (vi.resetModules() + await import(), as ChatTranscript.notes.test.tsx
// does): that chunk still suspends first, as in the app. The real chunk swap
// is covered by Playwright. A chunk that fails to load still reaches the
// error boundary with its own error, and a warning names it.
// src/test/lazyChunks.test.tsx checks these.
//
// Loading at once has two consequences. The import starts while the test
// file's own imports run, so a vi.mock factory for a lazy-loaded module runs
// then too: a top-level variable it reads must come from vi.hoisted, or it is
// not initialized yet. And a chunk that never settles holds up every test:
// after 5 s the wait names the chunks it is still waiting for, and the hook
// then times out as before.
type LazyChunk = { name: string; settled: boolean; done: Promise<void> };
const lazyChunks = vi.hoisted(() => [] as LazyChunk[]);
// The module a lazy() call imports, for the warnings below.
const chunkName = (load: () => unknown) => /["'`]([^"'`]+)["'`]/.exec(String(load))?.[1] ?? String(load);
vi.mock("react", async (importOriginal) => {
  const React = await importOriginal<typeof import("react") & { default: typeof import("react") }>();
  const lazy: typeof React.lazy = (load) => {
    const chunk = load();
    let loaded: Awaited<typeof chunk> | undefined;
    const entry: LazyChunk = { name: chunkName(load), settled: false, done: Promise.resolve() };
    entry.done = chunk.then(
      (m) => {
        loaded = m;
      },
      (error: unknown) => {
        console.warn(`vitest.setup: lazy chunk ${entry.name} failed to load:`, error);
      },
    ).finally(() => {
      entry.settled = true;
    });
    lazyChunks.push(entry);
    return React.lazy(() => {
      const m = loaded;
      if (!m) return chunk;
      return { then: (resolve: (value: typeof m) => void) => resolve(m) } as unknown as typeof chunk;
    });
  };
  return { ...React, lazy, default: { ...React.default, lazy } };
});

// Real timers, saved before a test file can fake them.
const realSetTimeout = globalThis.setTimeout;
const realClearTimeout = globalThis.clearTimeout;
beforeEach(async () => {
  const pending = lazyChunks.filter((c) => !c.settled);
  if (pending.length === 0) return;
  const slow = realSetTimeout(() => {
    const names = lazyChunks.filter((c) => !c.settled).map((c) => c.name);
    console.warn(`vitest.setup: still waiting for these lazy chunks after 5 s: ${names.join(", ")}`);
  }, 5000);
  try {
    await Promise.all(pending.map((c) => c.done));
  } finally {
    realClearTimeout(slow);
  }
});
