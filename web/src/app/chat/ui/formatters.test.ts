import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { formatBytes, stripMarkdown } from "./formatters";
import { formatBytes as formatAdminBytes } from "@/app/settings/admin/lib";
import { formatBytes as formatLogBytes } from "@/app/orchestrator/logTimeline";
import { formatFileSize } from "@/app/shared/lib/format";

// Item B3: the project home's chat previews are plain text with no markdown
// pipeline behind them, so the server's raw last-message snippet reached the
// UI with its markup intact — the reported case was a preview reading
// `**Proposed Memory:**` complete with asterisks.
describe("stripMarkdown", () => {
  it("strips the reported case", () => {
    expect(stripMarkdown('**Proposed Memory:** "office is in Austin"')).toBe(
      'Proposed Memory: "office is in Austin"',
    );
  });

  it("keeps the words and drops the markers", () => {
    const cases: [string, string][] = [
      ["# Heading", "Heading"],
      ["## Deep heading", "Deep heading"],
      ["> quoted line", "quoted line"],
      ["- bullet one", "bullet one"],
      ["1. numbered", "numbered"],
      ["*emphasis*", "emphasis"],
      ["_emphasis_", "emphasis"],
      ["***both***", "both"],
      ["~~struck~~", "struck"],
      ["`code()`", "code()"],
      ["[label](https://example.com)", "label"],
      ["![alt text](chart.png)", "alt text"],
    ];
    for (const [input, want] of cases) {
      expect(stripMarkdown(input), input).toBe(want);
    }
  });

  it("collapses a multi-line snippet to one line", () => {
    expect(stripMarkdown("Revenue is up\n\n**12%** week over week.")).toBe(
      "Revenue is up 12% week over week.",
    );
  });

  it("unwraps a fenced code block to its contents", () => {
    expect(stripMarkdown("```python\nprint(1)\n```")).toBe("print(1)");
  });

  it("leaves plain text — and the You: prefix — alone", () => {
    expect(stripMarkdown("You: run the numbers for Q3")).toBe(
      "You: run the numbers for Q3",
    );
    expect(stripMarkdown("")).toBe("");
  });

  it("does not eat a bare asterisk or underscore mid-word", () => {
    // 2 * 3 is arithmetic, not emphasis; snake_case is a name, not markup.
    expect(stripMarkdown("2 * 3 = 6")).toBe("2 * 3 = 6");
    expect(stripMarkdown("call user_email_lookup")).toBe(
      "call user_email_lookup",
    );
  });

  // Every case below left a stray markup character in the preview — the exact
  // thing this function exists to prevent.
  it("removes a horizontal rule instead of leaving one marker behind", () => {
    // Ordered after the bullet and emphasis rules, each of these lost one
    // marker to those and kept the rest: "***" came out as "*".
    for (const rule of ["***", "___", "---", "- - -", "* * *", "_ _ _"]) {
      expect(stripMarkdown(rule), rule).toBe("");
    }
    expect(stripMarkdown("Intro\n***\nOutro")).toBe("Intro Outro");
  });

  it("keeps a link label when the URL contains parentheses", () => {
    expect(
      stripMarkdown("[wiki](https://en.wikipedia.org/wiki/Foo_(bar)) is nice"),
    ).toBe("wiki is nice");
  });

  it("renders an escaped marker as the marker, not as emphasis", () => {
    // CommonMark shows *not bold*; the escapes were being consumed as if they
    // were emphasis, which dropped the asterisks and kept the backslashes.
    expect(stripMarkdown("He said: \\*not bold\\*")).toBe(
      "He said: *not bold*",
    );
    expect(stripMarkdown("a \\_b\\_ c")).toBe("a _b_ c");
  });
  // Item B-3, second pass: the strip removed asterisks but left LaTeX and
  // table syntax — the two kinds of markup an analytics reply is most likely
  // to end on, so the preview showed raw TeX and a row of pipes.
  it("reads LaTeX math as words and numbers", () => {
    expect(
      stripMarkdown(
        "$\\text{CPM} = 1{,}000 \\times \\frac{\\text{Cost}}{\\text{Impressions}}$",
      ),
    ).toBe("CPM = 1,000 × Cost/Impressions");
    expect(stripMarkdown("$$E = mc^2$$")).toBe("E = mc2");
    expect(stripMarkdown("Roughly $\\pi \\approx 3.14$ per unit")).toBe(
      "Roughly π ≈ 3.14 per unit",
    );
  });

  it("handles a math span the upstream truncation cut in half", () => {
    // The reported preview, verbatim: clipped mid-expression, so there is no
    // closing delimiter to pair with.
    expect(stripMarkdown("$\\text{CPM} = 1{,}000 \\times \\frac{…}")).toBe(
      "CPM = 1,000 × …",
    );
  });

  it("leaves prices alone — a $ is only math with TeX inside it", () => {
    expect(stripMarkdown("it costs $5 and $7")).toBe("it costs $5 and $7");
    expect(stripMarkdown("Spend was $1,000 last week")).toBe(
      "Spend was $1,000 last week",
    );
  });

  it("collapses a pipe table to its cells and drops the separator row", () => {
    expect(
      stripMarkdown("| Channel | Spend |\n| --- | --- |\n| Search | 1,000 |"),
    ).toBe("Channel Spend Search 1,000");
    // Alignment colons are separator syntax too.
    expect(
      stripMarkdown(
        "Totals below:\n\n| Channel | Spend | CPM |\n|:---|---:|:-:|\n| Search | $1,000 | $4.20 |",
      ),
    ).toBe("Totals below: Channel Spend CPM Search $1,000 $4.20");
  });

  it("keeps a lone shell pipe in prose", () => {
    // One pipe, no leading pipe: that is a command, not a table row.
    expect(stripMarkdown("run grep foo | wc -l")).toBe("run grep foo | wc -l");
  });
});

// The one byte formatter for chat and upload screening (lib/uploadLimits
// imports it; #1959 removed its byte-identical twin there).
describe("formatBytes", () => {
  const MB = 1024 * 1024;
  it("formats each magnitude", () => {
    expect(formatBytes(512)).toBe("512 B");
    expect(formatBytes(2048)).toBe("2.0 KB");
    expect(formatBytes(5 * MB)).toBe("5.0 MB");
    expect(formatBytes(1536 * MB)).toBe("1.5 GB");
  });

  // FU-70 (QA #2102): a label after a byte size agrees with it in Spanish and
  // Portuguese ("1 B usado", "2 B usados"), and its one-form is chosen by the
  // size in bytes. That holds only while each formatter writes a bare 1 for
  // one byte alone: one of any larger unit is written with decimals ("1.0
  // KB"), which Spanish counts in the plural, and so does the Portuguese
  // catalog, by the European rule it keeps (docs/LOCALIZATION.md).
  it("writes a bare 1 only for one byte, in each byte formatter", () => {
    for (const format of [formatBytes, formatAdminBytes, formatLogBytes]) {
      expect(format(1)).toBe("1 B");
      for (let unit = 1024; unit <= 1024 ** 4; unit *= 1024) {
        for (const n of [unit, unit + 1, Math.round(unit * 1.04)]) {
          expect(format(n), `${n} bytes`).not.toMatch(/^1 /);
        }
      }
    }
  });

  // formatFileSize writes a size as short as it reads, so 1024 bytes is a
  // bare "1 KB": it must never fill a message whose one-form a size in bytes
  // chooses, where "1 KB" would take the plural form ("1 KB usados").
  it("keeps formatFileSize, which writes a bare 1 KB, out of every one-form chosen by bytes", () => {
    expect(formatFileSize(1024)).toBe("1 KB");
    expect(formatFileSize(1)).toBe("1 byte");
    expect(formatFileSize(512)).toBe("512 bytes");
    const root = join(import.meta.dirname ?? __dirname, "../..");
    const sources = (dir: string): string[] =>
      readdirSync(dir, { withFileTypes: true }).flatMap((entry) =>
        entry.isDirectory()
          ? sources(join(dir, entry.name))
          : /\.tsx?$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name) ? [join(dir, entry.name)] : [],
      );
    const offenders: string[] = [];
    let byBytes = 0;
    for (const file of sources(root)) {
      const text = readFileSync(file, "utf8");
      for (const start of [...text.matchAll(/\b(?:tCount|richCount)\(/g)].map((m) => m.index + m[0].length)) {
        let depth = 1;
        let end = start;
        for (; end < text.length && depth > 0; end++) depth += text[end] === "(" ? 1 : text[end] === ")" ? -1 : 0;
        const call = text.slice(start, end);
        if (!/"1 [KMGT]?i?B\b/.test(call)) continue;
        byBytes++;
        if (call.includes("formatFileSize")) offenders.push(`${file}: ${call.slice(0, 80)}`);
      }
    }
    // The server page, the storage panel and the shared-file meter.
    expect(byBytes).toBeGreaterThanOrEqual(6);
    expect(offenders).toEqual([]);
  });
});
