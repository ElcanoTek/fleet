import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { isValidElement } from "react";

import { describe, expect, it } from "vitest";
import { route } from "@/App";
import { resolveAlias } from "@/app/lib/navigation";
import { NotFound } from "@/app/shared/ui/NotFound";

/**
 * Every link to a page of the app opens a page.
 *
 * A page's path is typed by hand wherever something links to it: the settings
 * nav, the settings search, a dialog's "Manage in Settings", a guide. The chat's
 * Memories dialog linked to /settings/memory, a page that never existed (the
 * page is /settings/memories), so the link opened the not-found page. This
 * reads every path into the app written in the web app and its guides and
 * resolves it with the app's own router (route() in App.tsx, after the
 * aliases navigation.tsx redirects). The server serves the same table:
 * internal/webui TestServerPagesMatchAppRoutes holds pagePaths to App.tsx.
 */

const SRC = join(import.meta.dirname ?? __dirname);

// Source files: components, helpers and the guides (Markdown).
const SOURCE = /\.(tsx?|md)$/;
const SKIP_DIR = new Set(["node_modules", "generated"]);

function sources(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    if (SKIP_DIR.has(name)) continue;
    const path = join(dir, name);
    if (statSync(path).isDirectory()) sources(path, out);
    // Tests write made-up paths on purpose; they are not links anyone follows.
    else if (SOURCE.test(name) && !/[._]test\./.test(name)) out.push(path);
  }
  return out;
}

// A path into the app, opened by a quote, a backtick or a Markdown link's
// "(": /settings/connections, `/chat?c=${id}`, (/help/chat#…). The first
// segment names one of the app's areas; API paths (/api/…) and other sites'
// paths are not links into the app. A path that ends in "/" or runs into a
// template's ${…} is the front of a link built at run time (/help/${slug}),
// not a page, and is skipped.
const PAGE_LINK =
  /(?<=["'`(])(\/(?:chat|settings|orchestrator|patrols|analytics|help|login|no-access|shared)(?![\w.-])(?:\/[\w.-]+)*)(\/|\$\{)?/g;

type Link = { file: string; path: string };

function pageLinks(): Link[] {
  return sources(SRC).flatMap((file) =>
    [...readFileSync(file, "utf8").matchAll(PAGE_LINK)]
      .filter((match) => match[2] === undefined)
      .map((match) => ({ file: relative(SRC, file), path: match[1] })),
  );
}

function opensAPage(path: string): boolean {
  const target = new URL(resolveAlias(path, "") ?? path, "https://fleet.test").pathname;
  const { page } = route(target);
  return !(isValidElement(page) && page.type === NotFound);
}

describe("links to the app's pages", () => {
  const links = pageLinks();

  it("are found (the scan reads the settings nav and the guides)", () => {
    expect(links).toContainEqual({ file: "app/settings/SetNav.tsx", path: "/settings/admin/sweep" });
    expect(links.some((link) => link.file.endsWith(".md"))).toBe(true);
  });

  it("each open a page, not the not-found page", () => {
    const dead = links.filter((link) => !opensAPage(link.path)).map((link) => `${link.file}: ${link.path}`);
    expect(dead).toEqual([]);
  });

  it("an unknown path is the not-found page", () => {
    expect(opensAPage("/settings/memory")).toBe(false);
    expect(opensAPage("/settings/memories")).toBe(true);
    expect(opensAPage("/settings/admin/notifications")).toBe(true);
  });
});
