import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";

import { describe, expect, it } from "vitest";

/**
 * A server's refusal reaches the screen in the person's language.
 *
 * Fleet's handlers answer in English ("invalid setting value: …"), and the
 * browser translates the messages it knows with `localizeError`
 * (`lib/i18n/errors.ts`, docs/LOCALIZATION.md). A body read with
 * `res.text()` and shown as it is skipped that step: the monthly spend
 * limit's save error stayed English in Spanish and Portuguese (#2105 QA).
 *
 * So a failed response's body is read with `responseErrorText` (which
 * translates it), and a caught error is shown with `errorMessage` (which
 * does too). This guard keeps it that way, by pattern:
 *
 * - any other `.text()` read in `src/app` is one of those listed below, each
 *   translated with `localizeError` where it shows, logged only, or a
 *   success body. A new read fails here until it is one of those and listed;
 * - an `x instanceof Error ? x.message : …` choice, on one line or several,
 *   sits inside `localizeError(…)`;
 * - an error's `.message` is not put straight into state (`setError(e.message)`)
 *   or rendered (`{e.message}`).
 *
 * It reads source text, so a message passed on some other way is not seen.
 */

const APP_DIR = join(import.meta.dirname ?? __dirname);

// path (relative to src/app) → how many `.text()` reads it may contain, and why.
const ALLOWED: Record<string, { count: number; why: string }> = {
  "lib/responseError.ts": { count: 1, why: "the helper itself: trims, filters HTML, translates" },
  "chat/ui/ApprovalCards.tsx": { count: 2, why: "a refused decision and a refused email edit go inside a sentence, through localizeError" },
  "chat/ui/teamSharing.ts": { count: 1, why: "a refusal is thrown through localizeError; a bare one is marked" },
  "chat/ui/useTurnStream.ts": { count: 1, why: "JSON refusals are read first; the rest is shown with errorMessage" },
  "shared/lib/budgetRefusal.ts": { count: 1, why: "parsed for a budget's refusal, which the browser words itself" },
  "settings/admin/users/page.tsx": {
    count: 1,
    why: "the delete refusal is parsed for its projects, then DeleteRefusal shows it through localizeError",
  },
  "shared/lib/orchestratorApi.ts": { count: 1, why: "a success body (204 or JSON)" },
  "chat/ui/chat-experience.tsx": {
    count: 13,
    why: "console logs; project edits and the share dialog show the body through localizeError; compaction and export throw it to errorMessage",
  },
};

function sources(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      if (name === "highlight" || name === "fonts") continue;
      sources(path, out);
    } else if (/\.tsx?$/.test(name) && !/\.(?:test|spec|d)\.tsx?$/.test(name)) {
      out.push(path);
    }
  }
  return out;
}

function code(file: string): string {
  // Comments go, line breaks stay, so a finding names its real line.
  return readFileSync(file, "utf8")
    .replace(/\/\/.*$/gm, "")
    .replace(/\/\*[\s\S]*?\*\//g, (comment) => comment.replace(/[^\n]/g, ""));
}

describe("server error text is translated where it shows", () => {
  it("a response body is read with responseErrorText, or is one of the listed reads", () => {
    const found: Record<string, number> = {};
    for (const file of sources(APP_DIR)) {
      const n = (code(file).match(/\.text\(\)/g) ?? []).length;
      if (n > 0) found[relative(APP_DIR, file).split("\\").join("/")] = n;
    }
    const expected = Object.fromEntries(Object.entries(ALLOWED).map(([path, { count }]) => [path, count]));
    expect(found).toEqual(expected);
  });

  it("a caught error is shown with errorMessage, not its raw message", () => {
    const offenders: string[] = [];
    for (const file of sources(APP_DIR)) {
      const text = code(file);
      const where = (index: number) => `${relative(APP_DIR, file)}:${text.slice(0, index).split("\n").length}`;
      // err instanceof Error ? err.message : …, across line breaks too.
      for (const match of text.matchAll(/instanceof Error\s*\?\s*\w+\.message\b/g)) {
        const before = text.slice(Math.max(0, match.index - 120), match.index);
        if (!before.includes("localizeError(")) offenders.push(where(match.index));
      }
      // setError(err.message), toast(err.message), {err.message}: a caught
      // error's own name, so a toast's or a status's .message is not one.
      for (const match of text.matchAll(/(?:\bset\w*|\btoast(?:\.\w+)?|\bshowToast)\(\s*(?:err|e|error|caught|ex)\.message\s*[,)]|\{\s*(?:err|e|error|caught|ex)\.message\s*\}/g)) {
        offenders.push(where(match.index));
      }
    }
    expect(offenders).toEqual([]);
  });

  it("the err.message patterns catch the shapes this replaced", () => {
    const ternary = /instanceof Error\s*\?\s*\w+\.message\b/;
    expect(ternary.test("setMpError(\n  err instanceof Error\n    ? err.message\n    : tr(\"x\"),\n)")).toBe(true);
    const direct = /(?:\bset\w*|\btoast(?:\.\w+)?|\bshowToast)\(\s*(?:err|e|error|caught|ex)\.message\s*[,)]|\{\s*(?:err|e|error|caught|ex)\.message\s*\}/;
    expect(direct.test("setError(err.message)")).toBe(true);
    expect(direct.test("<p>{error.message}</p>")).toBe(true);
    expect(direct.test("setError(errorMessage(err, tr(\"x\")))")).toBe(false);
  });
});
