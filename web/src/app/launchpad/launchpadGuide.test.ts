import { describe, expect, it } from "vitest";
import { GUIDES, readGuide } from "@/app/help/guideContent";
import { extractHeadings } from "@/app/help/headings";
import { LANGUAGES, translate } from "@/app/lib/i18n";
import { planSteps } from "./PatrolLaunchpad";

// The Chat guide's "Patrol Launchpad" section lists the steps the Launchpad's
// plan lists (docs/USER-GUIDES.md, "Keeping them true"). It said "your first
// patrol in five steps" and numbered them 1 to 5, while the Launchpad counts
// seven and calls the first of those five "Step 3 of 7". So each edition's
// numbered list is pinned to planSteps(): the same steps, in the same order,
// under the same numbers, named as the plan names them in that language.
const SECTION = "patrol-launchpad-your-first-patrol-step-by-step";

function launchpadSection(markdown: string, english: string): string {
  const lines = markdown.split("\n");
  const headings = extractHeadings(markdown, english);
  const index = headings.findIndex((h) => h.id === SECTION);
  expect(index, `no ${SECTION} heading`).toBeGreaterThanOrEqual(0);
  const heading = `${"#".repeat(headings[index].depth)} ${headings[index].text}`;
  const start = lines.findIndex((line) => line.trimEnd() === heading);
  expect(start, `the ${SECTION} heading line ("${heading}") is not in the guide`).toBeGreaterThanOrEqual(0);
  const rest = lines.slice(start + 1);
  const end = rest.findIndex((line) => /^#{2,3} /.test(line));
  return (end < 0 ? rest : rest.slice(0, end)).join("\n");
}

describe("the Chat guide's Patrol Launchpad steps", () => {
  const chat = GUIDES.find((g) => g.slug === "chat")!;
  const english = readGuide(chat, "en");
  const plan = planSteps();

  it.each(LANGUAGES.map((l) => l.value))("%s lists the plan's steps under the counter's numbers", (lang) => {
    const section = launchpadSection(readGuide(chat, lang), english);
    const items = [...section.matchAll(/^(\d+)\. \*\*(.+?)\.\*\*/gm)].map((m) => ({ number: Number(m[1]), title: m[2] }));
    expect(items).toEqual(plan.map((s) => ({ number: s.number, title: translate(lang, s.title) })));
  });
});
