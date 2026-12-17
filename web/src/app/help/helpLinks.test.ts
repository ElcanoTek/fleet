import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { describe, expect, it } from "vitest";
import { LANGUAGES } from "@/app/lib/i18n";
import { GUIDES, readGuide } from "./guideContent";
import { extractHeadings } from "./headings";

/**
 * Every link to a section of a guide lands on a section, in every language.
 *
 * Product pages point people at a guide's section ("How patrols work" on the
 * Launchpad is /help/chat#in-chat-patrols-and-timers), and so can the client
 * bundle's content and the server. A heading renamed in the guide turns such
 * a link into one that opens the guide at its top, which nobody notices until
 * a reader follows it. The anchors are the English headings' in every
 * language (headings.ts), so a section that exists in English exists in all
 * three only while the translations keep its place; this checks the ids each
 * language actually renders. (A guide's own "[x](#anchor)" links are checked
 * in headings.test.ts.)
 */

const REPO = join(import.meta.dirname ?? __dirname, "..", "..", "..", "..");

// Where a link to a guide can be written: the web app and the guides
// (web/src), the server and its built-in skills, the fleet-guide skill among
// them (internal, cmd), and the generic client bundle (config/default).
const ROOTS = ["web/src", "internal", "cmd", "config/default"];
const SOURCE = /\.(tsx?|md|json|ya?ml|go|txt|html)$/;
const SKIP_DIR = new Set(["node_modules", "dist", "testdata"]);

function sources(dir: string, out: Set<string>): Set<string> {
  for (const name of readdirSync(dir)) {
    if (SKIP_DIR.has(name)) continue;
    const path = join(dir, name);
    if (statSync(path).isDirectory()) sources(path, out);
    // Tests write made-up and deliberately broken links; they are not links
    // anyone follows.
    else if (SOURCE.test(name) && !/[._]test\.|\.spec\./.test(name)) out.add(path);
  }
  return out;
}

// /help/<guide>#<anchor>, or /help#<anchor> (the index, which has no
// sections), as a path of its own: not another site's /help
// (https://support.example.com/help#faq) or another path ending in /help.
// The classes are wider than a slug, so /help/Chat or an uppercase anchor is
// reported rather than skipped; a sentence's full stop after a link is not
// part of it.
const SECTION_LINK = /(?<![\w.-])\/help(?:\/([\w-]+))?#([\w%.~-]+)/g;

type Link = { file: string; guide: string | undefined; anchor: string };

function linksIn(text: string): Omit<Link, "file">[] {
  return [...text.matchAll(SECTION_LINK)].map((match) => {
    let anchor = match[2].replace(/\.+$/, "");
    try {
      anchor = decodeURIComponent(anchor);
    } catch {
      // A malformed escape is a broken link: kept as written, it matches no id.
    }
    return { guide: match[1], anchor };
  });
}

function sectionLinks(): Link[] {
  const files = new Set<string>();
  for (const root of ROOTS) sources(join(REPO, root), files);
  return [...files].flatMap((file) =>
    linksIn(readFileSync(file, "utf8")).map((link) => ({ file: relative(REPO, file), ...link })),
  );
}

describe("links to a guide's section", () => {
  const links = sectionLinks();

  it("are found (the scan reads the files the Launchpad's link is in)", () => {
    expect(links).toContainEqual({
      file: "web/src/app/launchpad/PatrolLaunchpad.tsx",
      guide: "chat",
      anchor: "in-chat-patrols-and-timers",
    });
  });

  it("are told apart from other sites' /help and from the sentence around them", () => {
    expect(linksIn("see https://support.example.com/help#faq or /docs/help#x")).toEqual([]);
    expect(linksIn("See /help/chat#7-memory-and-projects.")).toEqual([
      { guide: "chat", anchor: "7-memory-and-projects" },
    ]);
    expect(linksIn('href="/help/Chat#Run-States" and /help#top')).toEqual([
      { guide: "Chat", anchor: "Run-States" },
      { guide: undefined, anchor: "top" },
    ]);
    expect(linksIn("[Run states](/help/operations-center#4-run-states)")).toEqual([
      { guide: "operations-center", anchor: "4-run-states" },
    ]);
  });

  for (const { value: language } of LANGUAGES) {
    it(`name a section the guide has in ${language}`, () => {
      const broken = links
        .filter(({ guide, anchor }) => {
          const found = GUIDES.find((g) => g.slug === guide);
          if (!found) return true;
          const ids = extractHeadings(readGuide(found, language), readGuide(found, "en")).map((h) => h.id);
          return !ids.includes(anchor);
        })
        .map(({ file, guide, anchor }) => `${file}: /help${guide ? `/${guide}` : ""}#${anchor}`);
      expect(broken).toEqual([]);
    });
  }
});
