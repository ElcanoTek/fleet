import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { render, screen } from "@testing-library/react";
import { UserTurn } from "./ChatTranscript";

// Ryan (Raptive), 2026-12-16: "I often find myself scrolling back to find where
// I asked a question... I wish [my bubble] was bright purple." The user's own
// bubble is filled with the brand's measured pair so it stands out; these pin
// that it stays the MEASURED pair (AA for every bundle palette, DESIGN.md) and
// that the markdown inside it is recolored for the fill.

describe("the user's bubble is filled with the brand's measured pair", () => {
  it("live transcript: fill + on-fill foreground, and the .user-bubble hook", () => {
    render(
      <UserTurn
        message={{ id: 1, role: "user", content: "what is the CPM by channel?", state: "done" }}
        isLastUser={false}
        isStreaming={false}
        editRequestSignal={0}
        onResend={() => {}}
      />,
    );
    const bubble = screen.getByTestId("user-message-bubble");
    expect(bubble.className).toContain("bg-[var(--color-primary-fill)]");
    expect(bubble.className).toContain("text-[var(--color-on-primary-fill)]");
    expect(bubble.className).toContain("user-bubble");
    // Never the ordinary-surface foreground on a saturated fill.
    expect(bubble.className).not.toContain("text-[var(--color-text-primary)]");
  });

  it("globals.css recolors the markdown written on the fill", () => {
    const css = readFileSync(join(__dirname, "..", "..", "globals.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
    // Every markdown class that sets its own text color would otherwise paint
    // an ordinary-surface color on the fill (a list at ~2.25:1 in fleet light),
    // so each needs a .user-bubble override, derived here rather than listed so
    // a new colored class cannot slip past. The fenced block's internals are
    // exempt: they sit on the block's own surface-1, not on the fill.
    const ON_FENCED_SURFACE = new Set(["code-block", "pre-lang", "pre-copy"]);
    const colored = new Set<string>();
    for (const m of css.matchAll(/([^{}]+)\{([^}]*)\}/g)) {
      if (!/(^|;|\s)color:/.test(m[2])) continue;
      if (m[1].includes(".user-bubble")) continue;
      for (const c of m[1].matchAll(/\.assistant-markdown-([a-z0-9-]+)/g)) colored.add(c[1]);
    }
    expect(colored.size).toBeGreaterThan(8); // guards a broken parse
    const missing = [...colored].filter(
      (cls) => !ON_FENCED_SURFACE.has(cls) && !new RegExp(`\\.user-bubble \\.assistant-markdown-${cls}[,:\\s{]`).test(css),
    );
    expect(missing).toEqual([]);
    // Inline code keeps the bubble's measured ground: a tint toward the text
    // color would drop the chip below 4.5:1.
    const codeRule = css.match(/\.user-bubble \.assistant-markdown-code-inline \{[^}]*\}/)?.[0] ?? "";
    expect(codeRule).toContain("background: transparent");
    expect(css).toMatch(/\.user-bubble \.assistant-markdown-pre \.assistant-markdown-code-inline \{[^}]*box-shadow: none/);
    // A diff fence renders DiffBlock, not the pre wrapper: it takes the same
    // neutral surface, so its toolbar and hunk colors read as they do anywhere.
    expect(css).toMatch(/\.user-bubble \.diff-block-wrapper \{[^}]*background: var\(--color-surface-1\)[^}]*color: var\(--color-text-primary\)/);
    expect(css).toMatch(/\.user-bubble \.workspace-image-error \{[^}]*color: inherit/);
    // A fenced code block keeps its own readable surface.
    expect(css).toMatch(/\.user-bubble \.assistant-markdown-pre-wrapper,[\s\S]*?background: var\(--color-surface-1\);[\s\S]*?color: var\(--color-text-primary\);/);
  });
});
