import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

// The user's own bubble is a light tint of the client's brand color with the
// normal text color (design: never a saturated fill). Links inside it use the
// body text color, because a bundle's accent is tuned to pass WCAG AA only on
// the plain page and drops below 4.5:1 on the tint.
const css = readFileSync(resolve(__dirname, "../../globals.css"), "utf8");

describe("user bubble tint", () => {
  it("tints --color-primary in both themes instead of a fixed wash", () => {
    const values = [...css.matchAll(/--chat-bubble-user:\s*([^;]+);/g)].map(
      (m) => m[1].trim(),
    );
    expect(values).toEqual([
      "color-mix(in srgb, var(--color-primary) 22%, transparent)",
      "color-mix(in srgb, var(--color-primary) 14%, transparent)",
    ]);
    expect(css).not.toMatch(
      /--color-on-primary-fill\)\s*;?\s*}\s*\.user-bubble/,
    );
  });

  it("keeps links in the bubble at the body text color", () => {
    expect(css).toMatch(
      /\.user-bubble \.assistant-markdown-link,\s*\.user-bubble \.assistant-markdown-link:hover \{\s*color: var\(--color-text-primary\);/,
    );
  });

  it("keeps every written element at the body text color and code blocks on a solid surface", () => {
    for (const el of [
      "p",
      "ul",
      "ol",
      "li",
      "quote",
      "h1",
      "h2",
      "h3",
      "strong",
      "em",
      "th",
      "td",
      "code-inline",
    ]) {
      expect(css).toContain(`.assistant-markdown-${el},`.replace(/,$/, ""));
    }
    expect(css).toMatch(
      /\.user-bubble\s*:is\([^)]*\.assistant-markdown-th[^)]*\)\s*\{\s*color: var\(--color-text-primary\);/,
    );
    expect(css).toMatch(
      /\.user-bubble \.assistant-markdown-pre-wrapper,\s*\.user-bubble \.assistant-markdown-pre,\s*\.user-bubble \.diff-block-wrapper \{\s*background: var\(--color-surface-1\);/,
    );
  });

  it("keeps diff hunk headers in the bubble at the body text color", () => {
    expect(css).toMatch(
      /\.user-bubble \.diff-line-hunk \.diff-line-body \{\s*color: var\(--color-text-primary\);/,
    );
  });

  it("softens non-Markdown muted text in the bubble only toward the body color", () => {
    for (const token of ["muted", "subtle", "secondary"]) {
      expect(css).toContain(
        `.user-bubble [class*="text-[var(--color-text-${token})]"]:not(:hover) {\n  color: color-mix(in srgb, var(--color-text-primary) 50%, var(--color-text-${token}));`,
      );
    }
    // The card-answer bubbles really paint muted text inside .user-bubble.
    const sub = readFileSync(resolve(__dirname, "genui/SubmissionBubble.tsx"), "utf8");
    expect(sub).toContain("text-[var(--color-text-muted)]");
  });

  it("every user bubble carries the hook", () => {
    for (const file of [
      "ChatTranscript.tsx",
      "ReadOnlyTranscript.tsx",
      "genui/SubmissionBubble.tsx",
    ]) {
      const src = readFileSync(resolve(__dirname, file), "utf8");
      const bubbles =
        src.match(/className="[^"]*bg-\[var\(--chat-bubble-user\)\][^"]*"/g) ??
        [];
      const textBubbles = bubbles.filter((c) => !c.includes("ring-1")); // the edit textarea has no markdown
      expect(textBubbles.length).toBeGreaterThan(0);
      for (const c of textBubbles) expect(c).toContain("user-bubble");
    }
  });
});
