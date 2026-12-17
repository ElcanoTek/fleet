import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { LANGUAGES } from "@/app/lib/i18n";
import { GUIDES, readGuide } from "../guideContent";
import { extractHeadings } from "../headings";
import { GuideMarkdown } from "./GuideMarkdown";
import { GuideNav } from "./GuideNav";

afterEach(() => cleanup());

vi.mock("@/app/lib/navigation", () => ({ usePathname: () => "/help/chat" }));

describe("GuideMarkdown", () => {
  it("anchors headings with the slug the guides' own links point at", () => {
    render(<GuideMarkdown content={"## 4. Run states\n\ntext\n"} />);
    expect(screen.getByRole("heading", { name: "4. Run states" }).id).toBe("4-run-states");
  });

  it("uses canonical anchors for translated headings and contents links", () => {
    render(<GuideMarkdown content={"## 4. Estados de ejecución\n\n[Estados](#4-run-states)\n"}
      headings={[{ id: "4-run-states", text: "4. Estados de ejecución", depth: 2 }]} />);
    expect(screen.getByRole("heading", { name: "4. Estados de ejecución" }).id).toBe("4-run-states");
    expect(screen.getByRole("link", { name: "Estados" }).getAttribute("href")).toBe("#4-run-states");
  });

  it("keeps rendered nodes across re-renders (hoisted component overrides)", () => {
    const { rerender } = render(<GuideMarkdown content={"## Section\n"} />);
    const heading = screen.getByRole("heading", { name: "Section" });
    rerender(<GuideMarkdown content={"## Section\n\nmore\n"} />);
    expect(screen.getByRole("heading", { name: "Section" })).toBe(heading);
  });

  it("drops the leading h1 — the page header already carries the title", () => {
    render(<GuideMarkdown content={"# Chat\n\n## Section\n"} />);
    expect(screen.queryByRole("heading", { name: "Chat" })).toBeNull();
    expect(screen.getByRole("heading", { name: "Section" })).toBeTruthy();
  });

  it("wraps tables in their own scroller so a wide one never widens the page", () => {
    const { container } = render(
      <GuideMarkdown content={"| A | B |\n| --- | --- |\n| 1 | 2 |\n"} />,
    );
    expect(container.querySelector(".guide-table-shell > table")).toBeTruthy();
  });

  it("opens external links in a new tab without handing over the opener", () => {
    render(<GuideMarkdown content={"[out](https://example.com) and [in](#4-run-states)\n"} />);
    const external = screen.getByRole("link", { name: "out" });
    expect(external.getAttribute("target")).toBe("_blank");
    expect(external.getAttribute("rel")).toContain("noopener");
    // A same-page anchor must stay a plain in-page jump.
    const internal = screen.getByRole("link", { name: "in" });
    expect(internal.getAttribute("target")).toBeNull();
  });
});

// A link to a section names the English heading's anchor in every language
// (headings.ts). The page renders it only if each translated heading finds
// its anchor by its text as written (a heading with formatting in it would
// not), so the ids are checked as rendered, not only as extracted.
describe("the shipped guides, rendered", () => {
  for (const { value: language } of LANGUAGES) {
    it.each(GUIDES)(`$slug in ${language} gives every heading its English anchor, and the focus`, (guide) => {
      const english = readGuide(guide, "en");
      const content = readGuide(guide, language);
      const { container } = render(
        <GuideMarkdown content={content} headings={extractHeadings(content, english)} />,
      );
      const rendered = [...container.querySelectorAll<HTMLElement>("h2, h3")];
      expect(rendered.map((h) => h.id)).toEqual(extractHeadings(english).map((h) => h.id));
      // A followed link focuses its heading (useSectionFromHash), out of the Tab order.
      expect(rendered.filter((h) => h.getAttribute("tabindex") !== "-1")).toEqual([]);
    });
  }
});

describe("GuideNav", () => {
  const guides = [
    { slug: "chat", title: "Chat", blurb: "", file: "chat.md" },
    { slug: "operations-center", title: "Operations Center", blurb: "", file: "ops.md" },
  ];

  it("marks the open guide as the current page", () => {
    render(<GuideNav guides={guides} />);
    expect(screen.getByRole("link", { name: "Chat" }).getAttribute("aria-current")).toBe("page");
    expect(
      screen.getByRole("link", { name: "Operations Center" }).getAttribute("aria-current"),
    ).toBeNull();
  });

  it("lists the open guide's sections, but not its subsections", () => {
    render(
      <GuideNav
        guides={guides}
        headings={[
          { id: "one", text: "One", depth: 2 },
          { id: "deep", text: "Deep", depth: 3 },
        ]}
      />,
    );
    expect(screen.getByRole("link", { name: "One" }).getAttribute("href")).toBe("#one");
    expect(screen.queryByRole("link", { name: "Deep" })).toBeNull();
  });
});
