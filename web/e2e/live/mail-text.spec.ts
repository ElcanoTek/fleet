import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";
import { expect, test } from "./fixtures";

// LIVE: an HTML email that can be approved in Slack does not mislead
// (internal/mailtext, docs/SLACK-APPROVALS.md). The Go side makes thousands of
// letters from more than its grammar allows and writes the ones it accepts,
// each with the text Slack shows. Here Chromium lays them out on a narrow and a
// wide page. Nothing below knows the grammar: it measures what is drawn.
//
// MAILTEXT_SEEDS=20 looks at twenty times as many: run it when the grammar
// changes.

type Letter = { html: string; text: string };

const REPO = path.join(__dirname, "../../..");

test("the HTML emails that Slack may approve show what their text says", async ({ page }, info) => {
  test.setTimeout(20 * 60_000);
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
  const problems: string[] = [];
  for (let from = 0; from < letters.length; from += 500) {
    problems.push(...(await page.evaluate(look, letters.slice(from, from + 500))));
  }
  // The shortest letter for each kind of fault.
  const kinds = new Map<string, string[]>();
  for (const p of problems.sort((a, b) => a.length - b.length)) {
    const kind = p.split(":")[0];
    kinds.set(kind, [...(kinds.get(kind) ?? []), p]);
  }
  const counts = [...kinds].map(([kind, list]) => `${kind} ${list.length}`).join(", ");
  expect([...kinds.values()].map((list) => list[0]).join("\n\n"), `${problems.length} of ${letters.length} letters: ${counts}`).toBe("");
});

/** Runs in the page: a line for each letter that shows something else than its text. */
function look(all: Letter[]): string[] {
  const frame = document.createElement("iframe");
  frame.setAttribute("scrolling", "no");
  frame.style.cssText = "height:900px;border:0";
  document.body.replaceChildren(frame);

  type Piece = { word: string; r: DOMRect; node: Node; at: number; block: Element; cell: Element | null; px: number };
  const NARROW = 360;
  const WIDE = 800;
  const spaces = /[\s\u00a0]/;

  const measure = (doc: Document, width: number): string | null => {
    const view = doc.defaultView!;
    const css = (el: Element) => view.getComputedStyle(el);
    const num = (v: string) => Number.parseFloat(v) || 0;
    const inline = (el: Element) => css(el).display === "inline";
    const content = (el: Element) => {
      const r = el.getBoundingClientRect();
      const s = css(el);
      return {
        left: r.left + num(s.borderLeftWidth) + num(s.paddingLeft),
        right: r.right - num(s.borderRightWidth) - num(s.paddingRight),
      };
    };
    // A cell with others beside it.
    const cellOf = (el: Element) => {
      for (let c = el.closest("td,th"); c; c = c.parentElement!.closest("td,th")) {
        if (c.parentElement!.children.length > 1) return c;
      }
      return null;
    };

    const pieces: Piece[] = [];
    const walk = doc.createTreeWalker(doc.body, NodeFilter.SHOW_TEXT);
    while (walk.nextNode()) {
      const node = walk.currentNode as Text;
      let block = node.parentElement!;
      const px = num(css(block).fontSize);
      while (inline(block)) block = block.parentElement!;
      const cell = cellOf(block);
      for (const m of node.data.matchAll(/[^\s\u00a0]+/g)) {
        const range = doc.createRange();
        range.setStart(node, m.index);
        range.setEnd(node, m.index + m[0].length);
        const boxes = [...range.getClientRects()].filter((r) => r.width > 0);
        if (boxes.length === 0) return `not drawn: ${m[0]}`;
        boxes.forEach((r) => pieces.push({ word: m[0], r, node, at: m.index, block, cell, px }));
      }
    }

    // ── Each word: large and dark enough, on the page, not far from its edges.
    let run: Piece | null = null; // where what cannot be broken began
    pieces.forEach((p, i) => {
      const prev = pieces[i - 1];
      let joined = prev?.block === p.block;
      if (joined && !(prev.node === p.node && prev.at === p.at)) {
        const between = doc.createRange();
        between.setStart(prev.node, prev.at + prev.word.length);
        between.setEnd(p.node, p.at);
        joined = !/[ \n\t]/.test(between.toString()) && !between.cloneContents().querySelector("br");
      }
      if (!joined || !run) run = p;
      (p as Piece & { run: Piece }).run = run;
    });
    // On a phone a word that is too long makes the whole table wider than the page.
    const wide = new Set<Element | null>();
    for (const p of pieces) {
      if (p.r.right > width && (p as Piece & { run: Piece }).run.r.left <= content(p.block).left + 2 * p.px) {
        for (let t = p.block.closest("table"); t; t = t.parentElement!.closest("table")) wide.add(t);
      }
    }
    let low = 0;
    let above: Piece | null = null;
    for (const p of pieces) {
      const { r, word, px } = p;
      const s = css(p.node.parentElement!);
      if (px < 9.9 || px > 40.1) return `size: ${word} is ${px}px`;
      const ratio = px / num(css(p.block).fontSize);
      if (ratio < 0.79 || ratio > 1.26) return `size in a line: ${word} is ${ratio.toFixed(2)} of its paragraph`;
      const [red, green, blue] = s.color.match(/\d+/g)!.map((v) => (Number(v) / 255 <= 0.04045 ? Number(v) / 255 / 12.92 : ((Number(v) / 255 + 0.055) / 1.055) ** 2.4));
      if (1.05 / (0.2126 * red + 0.7152 * green + 0.0722 * blue + 0.05) < 4.4) return `pale: ${word} is ${s.color}`;

      const box = content(p.block);
      const stuck = (p as Piece & { run: Piece }).run.r.left <= box.left + 2 * px; // it began a line, maybe after hard spaces, and is wider than the page
      if (r.left < -0.5) return `left of the page: ${word} at ${r.left}`;
      if (r.right > width + 0.5 && (width === WIDE || !(p.cell || stuck || wide.has(p.block.closest("table"))))) return `right of the page: ${word} ends at ${r.right} of ${width}`;
      if (width === NARROW && !p.cell && (box.left > 230 || (!p.block.closest("table") && width - (box.right - box.left) > 235))) {
        return `far from the edge: ${word}, between ${box.left} and ${box.right} of ${width}`;
      }

      // ── The way from the word before.
      if (r.top - low > 290) return `far down: ${word} is ${r.top - low} below`;
      if (above) {
        const line = above.r.bottom > r.top + 1 && above.r.top < r.bottom - 1;
        const row = above.cell && p.cell && above.cell.parentElement === p.cell.parentElement;
        if (!row && r.bottom <= above.r.top + 1) return `order: ${word} is above ${above.word}`;
        // Hebrew and Arabic run the other way, in Slack too.
        const turned = /[\u0590-\u08ff]/.test(above.word + word);
        if (line && !row && !turned && above.block === p.block && r.left - above.r.right > 3.1 * Math.max(px, above.px)) {
          return `far apart: ${above.word} and ${word}, ${r.left - above.r.right}`;
        }
      }
      above = p;
      low = Math.max(low, r.bottom);
    }

    // ── Cells: something between the words of two that stand beside each other.
    for (const row of doc.querySelectorAll("tr")) {
      const at = [...row.children].map((c) => pieces.filter((p) => c.contains(p.node)).map((p) => p.r));
      if (at.length > 1) {
        const tall = [...row.children].find((c) => c.innerHTML && (c as HTMLElement).innerText.trim().includes("\n"));
        if (tall) return `cells: several lines in ${row.innerText}`;
      }
      for (let i = 1; i < at.length; i++) {
        if (at[i - 1].length === 0 || at[i].length === 0) continue;
        const room = Math.min(...at[i].map((r) => r.left)) - Math.max(...at[i - 1].map((r) => r.right));
        // Two columns of several lines have to look like columns.
        const wraps = [at[i - 1], at[i]].some((list) => list.some((r) => r.top > list[0].bottom - 2));
        const [a, b] = [css(row.children[i - 1]), css(row.children[i])];
        const line = (width: string, colour: string) => num(width) > 0 && colour !== "rgb(255, 255, 255)";
        const lined = line(a.borderRightWidth, a.borderRightColor) || line(b.borderLeftWidth, b.borderLeftColor);
        const need = Math.max(num(a.fontSize), num(b.fontSize)) * (lined ? 0.95 : 1.45);
        if (room < Math.max(7.5, lined ? 0 : need / 2)) return `cells: ${room}px between ${row.innerText}`;
        if (wraps && room < need) return `columns: ${room}px between ${row.innerText}`;
      }
    }

    // ── Markers of lists: Chromium does not say where they are, so this is the
    // room each has and the box it takes, right before the first line.
    const pen = document.createElement("canvas").getContext("2d")!;
    const markers: { word: string; r: DOMRect }[] = [];
    for (const li of doc.querySelectorAll("li")) {
      const s = css(li);
      const list = li.parentElement!;
      const outside = content(list.parentElement!).left;
      const r = li.getBoundingClientRect();
      if (r.left - outside < 17.5) return `list: ${r.left - outside}px for the marker`;
      const text = s.listStyleType === "decimal" ? `${[...list.children].indexOf(li) + 1}. ` : "• ";
      pen.font = `${s.fontStyle} ${s.fontWeight} ${s.fontSize} ${s.fontFamily}`;
      const wide = pen.measureText(text).width;
      const first = pieces.find((p) => li.contains(p.node))?.r ?? new DOMRect(0, r.top, 0, num(s.fontSize));
      if (markers.some((m) => Math.abs(m.r.top - first.top) < 4)) return `list: two markers in a line at ${first.top}`;
      markers.push({ word: `marker ${text}`, r: new DOMRect(r.left - wide, first.top, wide - 2, first.height) });
      if (r.left - wide < -3) return `list: ${text} at ${r.left - wide}`;
    }
    for (const hr of doc.querySelectorAll("hr")) {
      const r = hr.getBoundingClientRect();
      if (r.width < 100 || r.height < 0.5) return `line: ${r.width} by ${r.height}`;
    }

    // ── Nothing on top of something else.
    const drawn = [...pieces, ...markers];
    for (let a = 0; a < drawn.length; a++) {
      for (let b = a + 1; b < drawn.length; b++) {
        const [r, o] = [drawn[a].r, drawn[b].r];
        const wide = Math.min(r.right, o.right) - Math.max(r.left, o.left);
        // A box is taller than its letters: at line-height 1 two overlap a little.
        const high = Math.min(r.bottom, o.bottom) - Math.max(r.top, o.top);
        if (wide > 1 && high > Math.min(r.height, o.height) / 2) return `covered: ${drawn[b].word} and ${drawn[a].word}`;
      }
    }
    return null;
  };

  // The whole text as the page has it: what is drawn in tags that hold no text
  // is written out, and the address of each link follows it.
  const read = (doc: Document): string => {
    const texts = (el: Element) => {
      const walk = doc.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      const out: Text[] = [];
      while (walk.nextNode()) if (/[^\s\u00a0]/.test((walk.currentNode as Text).data)) out.push(walk.currentNode as Text);
      return out;
    };
    const decimal = [...doc.querySelectorAll("li")].map((li) => doc.defaultView!.getComputedStyle(li).listStyleType === "decimal");
    const links = [...doc.querySelectorAll("a")];
    links.forEach((a, i) => {
      const inside = texts(a);
      const last = inside.at(-1)!;
      last.data = last.data.replace(/([^\s\u00a0])([\s\u00a0]*)$/, `$1\ue001${i}\ue002$2`);
      inside[0].data = inside[0].data.replace(/^([\s\u00a0]*)/, "$1\ue000");
    });
    doc.querySelectorAll("li").forEach((li, i) => {
      const marker = decimal[i] ? `${[...li.parentElement!.children].indexOf(li) + 1}. ` : "• ";
      const first = texts(li)[0];
      if (first) first.data = first.data.replace(/^([\s\u00a0]*)/, `$1${marker}`);
      else li.append(marker);
    });
    for (const row of doc.querySelectorAll("tr")) {
      if (row.children.length > 1) for (const c of row.children) if (texts(c).length === 0) c.textContent = "—";
    }
    for (const hr of [...doc.querySelectorAll("hr")]) {
      const line = doc.createElement("div");
      line.textContent = "---";
      hr.replaceWith(line);
    }
    let rest = doc.body.innerText.replace(/\t/g, " | ");
    let out = "";
    for (let m = /\ue000([^\ue001]*)\ue001(\d+)\ue002/.exec(rest); m; m = /\ue000([^\ue001]*)\ue001(\d+)\ue002/.exec(rest)) {
      out += rest.slice(0, m.index);
      rest = rest.slice(m.index + m[0].length);
      const href = links[Number(m[2])].getAttribute("href")!;
      const free = (c: string | undefined) => !c || spaces.test(c);
      const itself = m[1] === href || `mailto:${m[1]}` === href;
      out += m[1] + (itself && free(out.at(-1)) && free(rest.replace(/^\ue000/, "")[0]) ? "" : ` (${href})`);
    }
    return out + rest;
  };
  // Empty lines and the indent of a list in a list are not compared here.
  const lines = (text: string) =>
    text
      .replace(/[^\S\n]+/g, " ")
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean)
      .join("\n");

  const found: string[] = [];
  for (const { html, text } of all) {
    const problem = (() => {
      for (const width of [NARROW, WIDE]) {
        frame.style.width = `${width}px`;
        const doc = frame.contentDocument!;
        doc.open();
        doc.write(html);
        doc.close();
        const wrong = measure(doc, width);
        if (wrong) return `${wrong} (page of ${width})`;
      }
      const shown = lines(read(frame.contentDocument!));
      return shown === lines(text) ? null : `text: the email reads\n${shown.slice(0, 600)}`;
    })();
    if (problem) found.push(`${problem}\n--- HTML\n${html.slice(0, 1500)}\n--- text\n${text.slice(0, 600)}`);
  }
  return found;
}
