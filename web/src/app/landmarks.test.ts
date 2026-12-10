import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { describe, expect, it } from "vitest";

/**
 * Landmarks belong to the page shell.
 *
 * A screen reader lists a page's landmarks and jumps between them: the one
 * banner (the page's top bar), the one main, the sidebar. Which elements are
 * landmarks (HTML-AAM, as axe 4.14 reads it):
 *
 * - `<main>` is always the main landmark, wherever it is.
 * - `<header>` and `<footer>` are the banner and the contentinfo unless they
 *   sit inside a `<main>` or a sectioning element (`<section>`, `<article>`,
 *   `<aside>`, `<nav>`, or an element with one of those roles).
 * - `<aside>` is complementary unless it is unnamed and sits inside a
 *   sectioning element; inside a `<main>` it is still complementary.
 *
 * A dialog is none of those containers: the Patrol Launchpad's title row was
 * a `<header>`, so with it open over the Patrols page there were two banners,
 * and the Prompt library's `<main>` made a second main over Chat. A dialog's
 * title row, footer and panes are plain `<div>`s; the dialog is already one
 * thing to a screen reader, named by its title.
 *
 * This guard keeps it that way. A file below may write these elements, and
 * only as many as listed: a page shell's own main, banner or sidebar, or a
 * `<header>`/`<footer>` in a component that only ever renders inside a
 * `<main>` or a `<section>`, where it is not a landmark. A new entry says
 * which, and a dialog never gets one.
 * `web/e2e/mocked/a11y.spec.ts` checks the pages themselves with axe.
 */

const SRC_DIR = join(import.meta.dirname ?? __dirname, "..");

// path (relative to src) → how many landmark elements it may write, and why.
const ALLOWED: Record<string, { count: number; why: string }> = {
  "app/shared/ui/PageTopBar.tsx": { count: 1, why: "the page's top bar: the banner above the main on Patrols, Guides and Settings, inside the main (no landmark) on Chat, Background tasks and Analytics" },
  "app/shared/ui/NavRail.tsx": { count: 1, why: "the sidebar: a complementary landmark, labelled Primary navigation" },
  "app/chat/ui/chat-experience.tsx": { count: 2, why: "the chat page's main, and the main of its can't-reach-the-server screen" },
  "app/orchestrator/orchestrator-client.tsx": { count: 3, why: "Background tasks' main, and its signed-out bar: a header that says role=banner (counted twice)" },
  "app/analytics/page.tsx": { count: 1, why: "the Analytics page's main" },
  "app/help/layout.tsx": { count: 1, why: "the Guides pages' main" },
  "app/patrols/page.tsx": { count: 1, why: "the Patrols page's main" },
  "app/settings/layout.tsx": { count: 1, why: "the Settings pages' main" },
  "app/login/login-card.tsx": { count: 1, why: "the sign-in page's main" },
  "app/no-access/page.tsx": { count: 1, why: "the No access page's main" },
  "app/shared/ui/NotFound.tsx": { count: 1, why: "the 404 page's main" },
  "app/shared/ui/ErrorScreen.tsx": { count: 1, why: "the error page's main" },
  "app/shared/[token]/SharedConversationView.tsx": { count: 3, why: "a shared chat's main, and a header and footer inside that main" },
  "app/help/page.tsx": { count: 1, why: "a header inside the Guides main" },
  "app/help/[slug]/page.tsx": { count: 1, why: "a header inside the Guides main" },
  "app/settings/ui/panels.tsx": { count: 1, why: "a settings panel's header, inside the panel's own section" },
  "app/settings/admin/chats/ChatDetail.tsx": { count: 1, why: "the open chat's header, inside the Settings main" },
  "app/chat/ui/dashboard/DashboardView.tsx": { count: 2, why: "the dashboard's top bar inside the chat main, and each panel's header inside its section" },
  "app/orchestrator/LogTimeline.tsx": { count: 3, why: "each entry's header, inside the entry's section" },
};

function sources(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      // Vendored highlighter and fonts hold no components.
      if (name === "highlight" || name === "fonts") continue;
      sources(path, out);
    } else if (/\.tsx$/.test(name) && !/\.test\.tsx$/.test(name)) {
      out.push(path);
    }
  }
  return out;
}

describe("landmarks belong to the page shell", () => {
  it("a header, footer, main or aside is a page's own, or sits inside its main or a section; never a dialog's", () => {
    const found: Record<string, number> = {};
    for (const file of [...sources(join(SRC_DIR, "app")), ...sources(join(SRC_DIR, "components"))]) {
      // Count opening tags and landmark roles in code, not mentions in comments.
      const code = readFileSync(file, "utf8").replace(/\/\/.*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
      const n = (code.match(/<(header|footer|main|aside)[\s>]|role="(banner|main|contentinfo|complementary)"/g) ?? []).length;
      if (n > 0) found[relative(SRC_DIR, file).split("\\").join("/")] = n;
    }
    const expected = Object.fromEntries(Object.entries(ALLOWED).map(([file, v]) => [file, v.count]));
    expect(found).toEqual(expected);
  });
});
