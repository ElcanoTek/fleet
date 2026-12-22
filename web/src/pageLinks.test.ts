import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { isValidElement } from "react";

import { describe, expect, it } from "vitest";
import { route } from "@/App";
import { GUIDES } from "@/app/help/guideContent";
import { resolveAlias } from "@/app/lib/navigation";
import { NotFound } from "@/app/shared/ui/NotFound";

/**
 * Every link to a page of the app opens a page.
 *
 * A page's path is typed by hand wherever something links to it: the settings
 * nav, the settings search, a dialog's "Manage in Settings". The chat's
 * Memories dialog linked to /settings/memory, a page that never existed (the
 * page is /settings/memories), so the link opened the not-found page. This
 * reads every path into the app written in web/src (code, and the Markdown
 * guides and notes) and resolves it with the app's own router (route() in
 * App.tsx, after the aliases navigation.tsx redirects). The server's side of
 * the same links is internal/webui TestPageLinksServed.
 */

const SRC = join(import.meta.dirname ?? __dirname);

// Source files: components, helpers, the guides and notes (Markdown).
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

// The app's areas: the first segment of every path App.tsx names (/chat,
// /settings/…, /shared/…). A path in another area (/api/…, /icons/…) is not
// a link to a page.
const AREAS = new Set(
  [...readFileSync(join(SRC, "App.tsx"), "utf8").matchAll(/["'`]\/([\w-]+)/g)].map((match) => match[1]),
);

// A path, opened by a quote, a backtick or a Markdown link's "(":
// /settings/connections, `/chat?c=${id}`, (/help/chat#…). A path that runs into
// ${…} is read up to there (`/settings/memory${q}` is /settings/memory); one
// that ends in "/" is the front of a link built at run time (`/help/${slug}`),
// not a page, and is skipped.
const PATH = /(?<=["'`(])(\/[\w.-]+(?:\/[\w.-]+)*)(\/?)/g;

type Link = { file: string; path: string };

function pageLinks(files: string[]): Link[] {
  return files.flatMap((file) =>
    [...readFileSync(file, "utf8").matchAll(PATH)]
      .filter((match) => match[2] === "" && AREAS.has(match[1].split("/")[1]))
      .map((match) => ({ file: relative(SRC, file), path: match[1] })),
  );
}

function opensAPage(path: string): boolean {
  const target = new URL(resolveAlias(path, "") ?? path, "https://fleet.test").pathname;
  const { page } = route(target);
  return !(isValidElement(page) && page.type === NotFound);
}

describe("links to the app's pages", () => {
  const files = sources(SRC);
  const links = pageLinks(files);

  it("are read from the code and the guides", () => {
    expect(AREAS).toEqual(
      new Set(["chat", "login", "no-access", "patrols", "orchestrator", "analytics", "shared", "help", "settings"]),
    );
    expect(files.map((file) => relative(SRC, file))).toContain("app/help/guides/chat.md");
    expect(links).toContainEqual({ file: "app/settings/SetNav.tsx", path: "/settings/admin/sweep" });
  });

  it("each open a page, not the not-found page", () => {
    const dead = links.filter((link) => !opensAPage(link.path)).map((link) => `${link.file}: ${link.path}`);
    expect(dead).toEqual([]);
  });

  it("include every guide the help index and the guide nav link to", () => {
    for (const guide of GUIDES) expect(opensAPage(`/help/${guide.slug}`), guide.slug).toBe(true);
  });

  it("an unknown path is the not-found page", () => {
    expect(opensAPage("/settings/memory")).toBe(false);
    expect(opensAPage("/settings/memories")).toBe(true);
    expect(opensAPage("/settings/admin/notifications")).toBe(true);
    // A guide is an own key of the guide table, not anything an object has.
    for (const name of ["constructor", "toString", "__proto__", "hasOwnProperty"]) {
      expect(opensAPage(`/help/${name}`), name).toBe(false);
      expect(route(`/help/${name}`).title, name).toBeUndefined();
    }
  });
});
