import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";
import { expect, test } from "./fixtures";

// LIVE: the text of an HTML email in Slack says what the email says
// (internal/mailtext, docs/SLACK-APPROVALS.md). The Go side makes a few hundred
// letters from everything its grammar accepts and writes each with its text;
// here Chromium lays the same letters out. Every word must be there, in the
// same order, with the same kind of gap between each two, and none may be
// covered or placed out of order.

type Letter = { html: string; text: string };

const REPO = path.join(__dirname, "../../..");

test("a letter's text has the words, the order and the gaps Chromium shows", async ({ page }, info) => {
  test.setTimeout(240_000);
  const file = info.outputPath("letters.json");
  execFileSync("go", ["test", "./internal/mailtext", "-run", "^TestCorpus$", "-count=1"], {
    cwd: REPO,
    env: { ...process.env, MAILTEXT_CORPUS: file },
    stdio: "pipe",
  });
  const letters = JSON.parse(readFileSync(file, "utf8")) as Letter[];
  expect(letters.length).toBeGreaterThan(400);

  await page.setViewportSize({ width: 900, height: 900 });
  await page.goto("about:blank");
  const problems = await page.evaluate((all) => {
    const frame = document.createElement("iframe");
    frame.style.cssText = "width:800px;height:800px;border:0";
    document.body.append(frame);

    // Words of a made letter are w1z, w2z, …; in a fixed one, runs of letters
    // and digits.
    const WORD = /w\d+z|[\p{L}\p{N}]+/gu;
    const gap = (between: string) => {
      const cells = between.split(/[\t|]/).length - 1;
      if (cells > 0) return `cell ${cells}`;
      if (between.includes("\n")) return "line";
      return /\s/.test(between) ? "space" : `none:${between}`;
    };
    const read = (text: string) => {
      const out: string[] = [];
      let end = -1;
      for (const m of text.matchAll(WORD)) {
        if (end >= 0) out.push(gap(text.slice(end, m.index)));
        out.push(m[0]);
        end = m.index + m[0].length;
      }
      return out;
    };
    // What the text adds: addresses, the markers of lists in lists, a line
    // (---) and empty cells.
    const own = (text: string) =>
      text.replace(/ ?\((?:https|mailto):[^)\s]*\)/g, "").replace(/^(?: *(?:-|\d+\.) ?)+/gm, "").replace(/—/g, "");

    const found: string[] = [];
    all.forEach(({ html, text }, i) => {
      const doc = frame.contentDocument!;
      doc.open();
      doc.write(html);
      doc.close();
      const shown = read(doc.body.innerText);
      const said = read(own(text));
      const at = shown.findIndex((s, j) => s !== said[j]);
      if (at >= 0 || shown.length !== said.length) {
        const j = Math.max(2, at < 0 ? Math.min(shown.length, said.length) : at);
        found.push(`#${i}: shown ${JSON.stringify(shown.slice(j - 2, j + 3))}, said ${JSON.stringify(said.slice(j - 2, j + 3))}\n${html.slice(0, 1500)}\n---\n${text.slice(0, 600)}`);
        return;
      }

      const boxes: { word: string; r: DOMRect }[] = [];
      const walk = doc.createTreeWalker(doc.body, NodeFilter.SHOW_TEXT);
      while (walk.nextNode()) {
        const node = walk.currentNode as Text;
        for (const m of node.data.matchAll(WORD)) {
          const range = doc.createRange();
          range.setStart(node, m.index);
          range.setEnd(node, m.index + m[0].length);
          boxes.push({ word: m[0], r: range.getBoundingClientRect() });
        }
      }
      for (let a = 0; a < boxes.length; a++) {
        const { word, r } = boxes[a];
        if (r.width < 3 || r.height < 8 || r.left < 0 || r.top + doc.defaultView!.scrollY < 0) {
          found.push(`#${i}: ${word} cannot be seen (${r.left} ${r.top} ${r.width} ${r.height})\n${html.slice(0, 1500)}`);
          return;
        }
        const next = boxes[a + 1]?.r;
        // The next word never stands higher, except in the next cell of a row
        // whose cells wrap to different heights.
        if (next && next.bottom <= r.top + 1 && !shown[2 * a + 1].startsWith("cell")) {
          found.push(`#${i}: ${boxes[a + 1].word} is above ${word}\n${html.slice(0, 1500)}`);
          return;
        }
        for (let b = a + 1; b < boxes.length; b++) {
          const o = boxes[b].r;
          const wide = Math.min(r.right, o.right) - Math.max(r.left, o.left);
          // A box is taller than its letters: at line-height 1 two overlap a little.
          const high = Math.min(r.bottom, o.bottom) - Math.max(r.top, o.top);
          if (wide > 1 && high > Math.min(r.height, o.height) / 2) {
            found.push(`#${i}: ${boxes[b].word} covers ${word}\n${html.slice(0, 1500)}`);
            return;
          }
        }
      }
    });
    return found;
  }, letters);
  expect(problems.slice(0, 3).join("\n\n"), `${problems.length} of ${letters.length} letters`).toBe("");
});
