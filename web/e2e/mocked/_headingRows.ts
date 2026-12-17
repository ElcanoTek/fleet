import type { Page } from "@playwright/test";

// The heading-row checks of layout-long-values.spec.ts (docs/WEB-UI-RULES.md,
// "Heading rows"), measured in the page. For every visible heading (h1–h3,
// role=heading, a dialog's title):
//
// - no word has its letters on two lines (a Range per word; two line boxes
//   are told apart by more than half a line's height, and a word whose
//   letters sit in two inline elements, as in <b>Nue</b>va, is one word);
// - no heading of ours is cut short by a box that clips it;
// - everything in the rows the heading sits in (its flex-row ancestors, up
//   to three levels, never past a dialog or the page's main) ends inside
//   that row, inside the nearest box outside the row that clips it, and on
//   screen: a heading that keeps its width must not push what sits beside it
//   out of the box;
// - a close button in one of those rows stays at the row's end, beside the
//   heading: it never drops to a line of its own.
//
// `values` are texts that may be cut short (a chat's or a connector's name);
// a word longer than 30 characters is a value too and may break.
export async function headingProblems(page: Page, values: string[]): Promise<string[]> {
  return page.evaluate((values) => {
    const out: string[] = [];
    const viewport = document.documentElement.clientWidth;
    const shown = (el: Element) => {
      if (!el.checkVisibility({ checkVisibilityCSS: true }) || el.closest(".sr-only")) return false;
      const box = el.getBoundingClientRect();
      // A heading squeezed to no width at all is the worst case, so only a
      // box that is small both ways (for screen readers only) is left out.
      return box.width > 1 || box.height > 1;
    };
    const describe = (el: Element) => {
      const text = (el.getAttribute("aria-label") ?? el.textContent ?? "").trim().replace(/\s+/g, " ");
      return `<${el.tagName.toLowerCase()}>${text ? ` "${text.slice(0, 40)}"` : ""}`;
    };
    const px = (v: string) => Number.parseFloat(v) || 0;

    const heads = new Set<HTMLElement>(
      Array.from(document.querySelectorAll<HTMLElement>('h1, h2, h3, [role="heading"], [data-slot$="-title"]')),
    );
    for (const dialog of Array.from(document.querySelectorAll('[role="dialog"], [role="alertdialog"]'))) {
      for (const id of (dialog.getAttribute("aria-labelledby") ?? "").split(/\s+/)) {
        const title = id ? document.getElementById(id) : null;
        if (title) heads.add(title);
      }
    }

    // The words of a heading, as Ranges: text nodes that share a line box
    // (the same nearest ancestor that is not display: inline) are read as one
    // text, so a word is found across the elements it is set in.
    const words = (head: HTMLElement) => {
      const ranges: Array<{ word: string; range: Range; lineHeight: number }> = [];
      const blockOf = (node: Node) => {
        let el = node.parentElement;
        while (el && el !== head && getComputedStyle(el).display === "inline") el = el.parentElement;
        return el;
      };
      const runs: Text[][] = [];
      let runBlock: Element | null = null;
      const walker = document.createTreeWalker(head, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode() as Text | null; node; node = walker.nextNode() as Text | null) {
        const parent = node.parentElement;
        if (!parent || !shown(parent)) {
          runBlock = null;
          continue;
        }
        const block = blockOf(node);
        if (block && block === runBlock) runs[runs.length - 1].push(node);
        else runs.push([node]);
        runBlock = block;
      }
      for (const run of runs) {
        const text = run.map((n) => n.data).join("");
        const at = (offset: number): [Text, number] => {
          let rest = offset;
          for (const n of run) {
            if (rest <= n.data.length) return [n, rest];
            rest -= n.data.length;
          }
          const last = run[run.length - 1];
          return [last, last.data.length];
        };
        const block = blockOf(run[0]) ?? head;
        const style = getComputedStyle(block);
        const lineHeight = style.lineHeight === "normal" ? px(style.fontSize) * 1.2 : px(style.lineHeight);
        for (const match of text.matchAll(/[^\s\-‐–—/]+/g)) {
          if (match[0].length > 30) continue;
          const range = document.createRange();
          range.setStart(...at(match.index));
          range.setEnd(...at(match.index + match[0].length));
          ranges.push({ word: match[0], range, lineHeight });
        }
      }
      return ranges;
    };

    // The flex rows a heading sits in, nearest first.
    const rowsOf = (head: HTMLElement) => {
      const rows: HTMLElement[] = [];
      let el = head.parentElement;
      for (let level = 0; el && level < 3; level++, el = el.parentElement) {
        if (el.matches('[role="dialog"], [role="alertdialog"], main, body')) break;
        const style = getComputedStyle(el);
        if ((style.display === "flex" || style.display === "inline-flex") && style.flexDirection.startsWith("row")) rows.push(el);
      }
      return rows;
    };

    const checkedRows = new Set<HTMLElement>();
    const checkRow = (row: HTMLElement, name: string) => {
      if (checkedRows.has(row) || !shown(row)) return;
      checkedRows.add(row);
      const box = row.getBoundingClientRect();
      let left = Math.max(box.left, 0);
      let right = Math.min(box.right, viewport);
      for (let a = row.parentElement; a && a !== document.body; a = a.parentElement) {
        if (getComputedStyle(a).overflowX !== "visible") {
          const clip = a.getBoundingClientRect();
          left = Math.max(left, clip.left);
          right = Math.min(right, clip.right);
          break;
        }
      }
      for (const el of Array.from(row.querySelectorAll<HTMLElement>("*"))) {
        if (el instanceof SVGElement && !(el instanceof SVGSVGElement)) continue;
        if (!shown(el)) continue;
        // What a box inside the row clips on purpose (a line cut short, a
        // scroller) and what is placed out of the flow are not measured.
        let skip = false;
        for (let a: HTMLElement | null = el; a && a !== row; a = a.parentElement) {
          const style = getComputedStyle(a);
          if (style.position === "absolute" || style.position === "fixed" || (a !== el && style.overflowX !== "visible")) {
            skip = true;
            break;
          }
        }
        if (skip) continue;
        const b = el.getBoundingClientRect();
        if (b.right > right + 1 || b.left < left - 1) {
          out.push(
            `${describe(el)} beside ${name} sticks out of its box (${Math.round(b.left)}–${Math.round(b.right)}px in ${Math.round(left)}–${Math.round(right)}px)`,
          );
        }
      }
    };

    for (const head of heads) {
      if (!shown(head)) continue;
      const text = (head.textContent ?? "").trim().replace(/\s+/g, " ");
      const name = `<${head.tagName.toLowerCase()}> "${text.slice(0, 50)}"`;
      const style = getComputedStyle(head);
      const value = values.some((v) => text.includes(v));
      if (!value && (style.overflowX === "hidden" || style.overflowX === "clip") && head.scrollWidth > head.clientWidth + 1) {
        out.push(`${name} is cut short (${head.scrollWidth}px in ${head.clientWidth}px)`);
      }
      for (const { word, range, lineHeight } of words(head)) {
        const tops = Array.from(range.getClientRects())
          .filter((r) => r.width > 0)
          .map((r) => r.top)
          .sort((a, b) => a - b);
        let lines = tops.length > 0 ? 1 : 0;
        for (let i = 1; i < tops.length; i++) if (tops[i] - tops[i - 1] > lineHeight / 2) lines++;
        if (lines > 1) out.push(`the word "${word}" in ${name} is split across ${lines} lines`);
      }
      const headBox = head.getBoundingClientRect();
      for (const row of rowsOf(head)) {
        checkRow(row, name);
        const rowBox = row.getBoundingClientRect();
        const rowStyle = getComputedStyle(row);
        const end = rowBox.right - px(rowStyle.paddingRight) - px(rowStyle.borderRightWidth);
        for (const child of Array.from(row.children)) {
          if (!child.matches('button:has(> svg > use[href$="#close"])') || !shown(child)) continue;
          const x = child.getBoundingClientRect();
          if (end - x.right > 2 || x.top > headBox.bottom) {
            out.push(
              `the close button beside ${name} left its corner (at ${Math.round(x.left)},${Math.round(x.top)}; the row ends at ${Math.round(end)}, the heading at ${Math.round(headBox.bottom)})`,
            );
          }
        }
      }
    }
    return out;
  }, values);
}
