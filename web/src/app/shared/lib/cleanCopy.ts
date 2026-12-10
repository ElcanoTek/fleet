// cleanCopy — strip Fleet's theme/surface CSS and UI chrome when copying from
// chat transcripts so pasting into Teams, Outlook, Word, or Docs keeps clean
// structure (bold, lists, tables, links) without background highlights, dark/light
// text color bleed, font overrides, or stray Copy/toolbar buttons.

const SKIP_TAGS = new Set([
  "button",
  "svg",
  "style",
  "script",
  "noscript",
  "template",
  "iframe",
  "object",
  "embed",
  "canvas",
  "textarea",
  "select",
]);

const SKIP_CLASSES = [
  "assistant-markdown-pre-toolbar",
  "diff-block-toolbar",
  "reply-actions",
  "sr-only",
];

const BLOCK_TAGS = new Set([
  "p",
  "h1",
  "h2",
  "h3",
  "h4",
  "h5",
  "h6",
  "ul",
  "ol",
  "li",
  "blockquote",
  "pre",
  "hr",
  "table",
  "thead",
  "tbody",
  "tfoot",
  "tr",
  "th",
  "td",
]);

const INLINE_TAGS = new Set([
  "strong",
  "b",
  "em",
  "i",
  "u",
  "s",
  "del",
  "code",
  "a",
  "br",
  "sub",
  "sup",
]);

const ALLOWED_TAGS = new Set([...BLOCK_TAGS, ...INLINE_TAGS]);

const UNWRAPPED_BLOCK_TAGS = new Set([
  "div",
  "article",
  "section",
  "main",
  "header",
  "footer",
  "aside",
  "figure",
  "figcaption",
  "dl",
  "dt",
  "dd",
]);

const RICH_FORMATTING_TAGS = new Set([
  "strong",
  "b",
  "em",
  "i",
  "u",
  "s",
  "del",
  "a",
  "ul",
  "ol",
  "li",
  "h1",
  "h2",
  "h3",
  "h4",
  "h5",
  "h6",
  "blockquote",
  "pre",
  "code",
  "table",
  "hr",
  "sub",
  "sup",
  "br",
]);

const VOID_ALLOWED_TAGS = new Set(["br", "hr"]);

const ALLOWED_LINK_PROTOCOLS = new Set(["http:", "https:", "mailto:"]);

const INLINE_ANCESTOR_TAGS = new Set([
  "a",
  "strong",
  "b",
  "em",
  "i",
  "u",
  "s",
  "del",
  "code",
  "sub",
  "sup",
]);

function shouldSkipElement(el: Element): boolean {
  const tag = el.tagName.toLowerCase();
  if (SKIP_TAGS.has(tag)) return true;
  if (el.hasAttribute("hidden")) return true;
  if (el.getAttribute("aria-hidden") === "true") return true;
  if (el.getAttribute("role") === "button") return true;
  for (const cls of SKIP_CLASSES) {
    if (el.classList.contains(cls)) return true;
  }
  return false;
}

function resolveSafeHref(rawHref: string | null): string | null {
  if (!rawHref) return null;
  const trimmed = rawHref.trim();
  if (!trimmed) return null;
  try {
    const base =
      typeof window !== "undefined" &&
      window.location &&
      (window.location.protocol === "http:" || window.location.protocol === "https:")
        ? window.location.href
        : undefined;
    const parsed = base ? new URL(trimmed, base) : new URL(trimmed);
    if (!ALLOWED_LINK_PROTOCOLS.has(parsed.protocol)) return null;
    return parsed.href;
  } catch {
    return null;
  }
}

function isPositiveIntAboveOne(value: string | null): value is string {
  if (!value) return false;
  return /^[1-9]\d*$/.test(value) && value !== "1";
}

function isOrderedListStart(value: string | null): value is string {
  if (!value) return false;
  return /^(0|[1-9]\d*)$/.test(value) && value !== "1";
}

function hasBlockChild(nodes: Node[]): boolean {
  for (const n of nodes) {
    if (n.nodeType === Node.ELEMENT_NODE) {
      const tag = (n as Element).tagName.toLowerCase();
      if (BLOCK_TAGS.has(tag)) return true;
    }
  }
  return false;
}

function hasNonWhitespaceContent(nodes: Node[]): boolean {
  for (const n of nodes) {
    if (n.nodeType === Node.TEXT_NODE) {
      if ((n.textContent ?? "").length > 0) return true;
    } else if (n.nodeType === Node.ELEMENT_NODE) {
      return true;
    }
  }
  return false;
}

function buildCodeBlock(text: string, doc: Document): HTMLElement {
  const pre = doc.createElement("pre");
  const code = doc.createElement("code");
  code.textContent = text;
  pre.appendChild(code);
  return pre;
}

function extractDiffLineText(el: Element): string {
  const type = el.getAttribute("data-diff-line-type");
  const body = el.querySelector(".diff-line-body") ?? el;
  const clone = body.cloneNode(true) as Element;
  for (const sr of Array.from(clone.querySelectorAll(".sr-only, [aria-hidden='true']"))) {
    sr.remove();
  }
  const rawBody = (clone.textContent ?? "").replace(/\u200b/g, "");
  if (type === "addition") return `+${rawBody}`;
  if (type === "deletion") return `-${rawBody}`;
  if (type === "context") return ` ${rawBody}`;
  return rawBody;
}

function sanitizeNode(
  node: Node,
  doc: Document,
  insideBlockText: boolean,
  fullElementCopy: boolean,
  preserveNewlines: boolean,
  afterBr: boolean,
  insideLink: boolean,
): Node[] {
  if (node.nodeType === Node.TEXT_NODE) {
    let text = node.textContent ?? "";
    if (afterBr && text.startsWith("\n")) {
      text = text.slice(1);
    }
    if (text.length === 0) return [];
    if (preserveNewlines && text.includes("\n")) {
      const parts = text.split("\n");
      const out: Node[] = [];
      for (let i = 0; i < parts.length; i++) {
        if (parts[i].length > 0) out.push(doc.createTextNode(parts[i]));
        if (i < parts.length - 1) out.push(doc.createElement("br"));
      }
      return out;
    }
    return [doc.createTextNode(text)];
  }
  if (node.nodeType !== Node.ELEMENT_NODE) {
    return [];
  }

  const el = node as Element;
  const tag = el.tagName.toLowerCase();

  // Preserve unified diff markers (`+`/`-`/`@@`). For full-reply copies, use
  // the exact raw diff stored on the wrapper. For partial selections that
  // cross into or out of a DiffBlock, reconstruct only the cloned diff rows so
  // unselected lines are never copied.
  if (el.hasAttribute("data-copy-diff")) {
    if (fullElementCopy) {
      const rawDiff = el.getAttribute("data-copy-diff") ?? "";
      return rawDiff.length > 0 ? [buildCodeBlock(rawDiff, doc)] : [];
    }
    const diffRows = Array.from(el.querySelectorAll("[data-diff-line-type]"));
    if (diffRows.length > 0) {
      const text = diffRows.map((row) => extractDiffLineText(row)).join("\n");
      return text.length > 0 ? [buildCodeBlock(text, doc)] : [];
    }
    return [];
  }

  // Partial selections of individual diff rows inside a DiffBlock.
  if (el.hasAttribute("data-diff-line-type")) {
    return [doc.createTextNode(`${extractDiffLineText(el)}\n`)];
  }

  if (tag === "img") {
    const alt = (el.getAttribute("alt") ?? "").trim();
    const safeSrc = resolveSafeHref(el.getAttribute("src"));
    if (insideLink) {
      const label = alt || safeSrc;
      return label ? [doc.createTextNode(label)] : [];
    }
    if (safeSrc) {
      const link = doc.createElement("a");
      link.setAttribute("href", safeSrc);
      link.textContent = alt || safeSrc;
      return [link];
    }
    return alt ? [doc.createTextNode(alt)] : [];
  }

  if (tag === "input") {
    if (el.getAttribute("type")?.toLowerCase() === "checkbox") {
      const checked = (el as HTMLInputElement).checked || el.hasAttribute("checked");
      return [doc.createTextNode(checked ? "[x] " : "[ ] ")];
    }
    return [];
  }

  if (shouldSkipElement(el)) {
    return [];
  }

  if (VOID_ALLOWED_TAGS.has(tag)) {
    return [doc.createElement(tag)];
  }

  const nextInsideBlockText =
    insideBlockText ||
    tag === "p" ||
    tag === "li" ||
    tag === "td" ||
    tag === "th" ||
    tag === "pre" ||
    /^h[1-6]$/.test(tag);

  // `.assistant-markdown-p` and `.whitespace-pre-wrap` user bubbles use
  // `white-space: pre-wrap` so single newlines render as line breaks; convert
  // them to `<br>` before dropping the class (never inside `<pre>` or `<code>`).
  const nextPreserveNewlines =
    tag === "pre" || tag === "code"
      ? false
      : preserveNewlines ||
        el.classList.contains("assistant-markdown-p") ||
        el.classList.contains("whitespace-pre-wrap");

  const nextInsideLink =
    insideLink || (tag === "a" && resolveSafeHref(el.getAttribute("href")) !== null);

  // For closed <details> (e.g. collapsed tool rows in AdminTranscript), only
  // traverse direct <summary> children so collapsed payloads are never copied.
  const childrenToVisit =
    tag === "details" && !el.hasAttribute("open")
      ? Array.from(el.children).filter((c) => c.tagName.toLowerCase() === "summary")
      : Array.from(el.childNodes);

  const sanitizedChildren: Node[] = [];
  let prevWasBr = false;
  for (const child of childrenToVisit) {
    const nextNodes = sanitizeNode(
      child,
      doc,
      nextInsideBlockText,
      fullElementCopy,
      nextPreserveNewlines,
      prevWasBr,
      nextInsideLink,
    );
    sanitizedChildren.push(...nextNodes);
    prevWasBr =
      child.nodeType === Node.ELEMENT_NODE &&
      (child as Element).tagName.toLowerCase() === "br";
  }

  // Structural table cells must be preserved even when empty so subsequent
  // cells in the same row do not shift under the wrong column header.
  if (tag === "td" || tag === "th") {
    const cleanCell = doc.createElement(tag);
    const colspan = el.getAttribute("colspan");
    const rowspan = el.getAttribute("rowspan");
    if (isPositiveIntAboveOne(colspan)) cleanCell.setAttribute("colspan", colspan);
    if (isPositiveIntAboveOne(rowspan)) cleanCell.setAttribute("rowspan", rowspan);
    for (const c of sanitizedChildren) cleanCell.appendChild(c);
    return [cleanCell];
  }

  if (!hasNonWhitespaceContent(sanitizedChildren)) {
    return [];
  }

  if (tag === "a") {
    const safeHref = resolveSafeHref(el.getAttribute("href"));
    if (!safeHref) {
      return sanitizedChildren;
    }
    const cleanA = doc.createElement("a");
    cleanA.setAttribute("href", safeHref);
    for (const c of sanitizedChildren) cleanA.appendChild(c);
    return [cleanA];
  }

  if (ALLOWED_TAGS.has(tag)) {
    const cleanEl = doc.createElement(tag);
    if (tag === "ol") {
      const start = el.getAttribute("start");
      if (isOrderedListStart(start)) cleanEl.setAttribute("start", start);
    }
    for (const c of sanitizedChildren) cleanEl.appendChild(c);
    return [cleanEl];
  }

  // Unwrapped block containers (<div>, <article>, <section>, …): if they hold
  // inline content at top level, keep them as <p> so adjacent blocks (such as
  // two messages or a user bubble + assistant reply) do not run together.
  if (UNWRAPPED_BLOCK_TAGS.has(tag) && !insideBlockText && !hasBlockChild(sanitizedChildren)) {
    const p = doc.createElement("p");
    for (const c of sanitizedChildren) p.appendChild(c);
    return [p];
  }

  return sanitizedChildren;
}

function computePartialOrderedListStart(listAncestor: Element, range: Range | null): number {
  const baseAttr = Number.parseInt(listAncestor.getAttribute("start") ?? "1", 10);
  const baseStart = Number.isFinite(baseAttr) && baseAttr >= 0 ? baseAttr : 1;
  if (!range) return baseStart;

  let firstLi: Element | null = null;
  if (range.startContainer === listAncestor) {
    let node: ChildNode | null = listAncestor.childNodes[range.startOffset] ?? null;
    while (node && (node.nodeType !== Node.ELEMENT_NODE || (node as Element).tagName.toLowerCase() !== "li")) {
      node = node.nextSibling;
    }
    if (node && node.nodeType === Node.ELEMENT_NODE) {
      firstLi = node as Element;
    }
  } else {
    const startEl =
      range.startContainer.nodeType === Node.ELEMENT_NODE
        ? (range.startContainer as Element)
        : range.startContainer.parentElement;
    let cur = startEl?.closest("li") ?? null;
    while (cur && cur.parentElement !== listAncestor) {
      cur = cur.parentElement?.closest("li") ?? null;
    }
    firstLi = cur;
  }

  if (!firstLi) return baseStart;

  let preceding = 0;
  let sib = firstLi.previousElementSibling;
  while (sib) {
    if (sib.tagName.toLowerCase() === "li") preceding += 1;
    sib = sib.previousElementSibling;
  }
  return baseStart + preceding;
}

function wrapSemanticAncestors(container: HTMLElement, ancestor: Node | null, doc: Document): void {
  if (!ancestor || container.childNodes.length === 0) return;
  const startEl =
    ancestor.nodeType === Node.ELEMENT_NODE
      ? (ancestor as Element)
      : ancestor.parentElement;
  if (!startEl) return;

  // If the selection is inside a DiffBlock's rows, wrap the extracted diff
  // lines in a clean <pre><code> block.
  if (startEl.closest(".diff-block-body") && !container.querySelector("pre")) {
    const text = (container.textContent ?? "").replace(/\n$/, "");
    if (text) {
      container.replaceChildren(buildCodeBlock(text, doc));
    }
    return;
  }

  // Only wrap when the selection itself does not already contain block tags
  // (e.g. selecting a phrase inside <a>, <strong>, <em>, <code>, <pre><code>).
  if (hasBlockChild(Array.from(container.childNodes))) return;

  const ancestorsToWrap: Element[] = [];
  let cur: Element | null = startEl;
  while (cur) {
    const tag = cur.tagName.toLowerCase();
    if (INLINE_ANCESTOR_TAGS.has(tag)) {
      ancestorsToWrap.push(cur);
    } else if (tag === "pre") {
      ancestorsToWrap.push(cur);
      break;
    } else if (BLOCK_TAGS.has(tag) || UNWRAPPED_BLOCK_TAGS.has(tag)) {
      break;
    }
    cur = cur.parentElement;
  }

  if (ancestorsToWrap.length === 0) return;

  for (const anc of ancestorsToWrap) {
    const tag = anc.tagName.toLowerCase();
    if (tag === "a") {
      const safeHref = resolveSafeHref(anc.getAttribute("href"));
      if (!safeHref) continue;
      const cleanA = doc.createElement("a");
      cleanA.setAttribute("href", safeHref);
      while (container.firstChild) cleanA.appendChild(container.firstChild);
      container.appendChild(cleanA);
      continue;
    }
    const wrapper = doc.createElement(tag);
    while (container.firstChild) wrapper.appendChild(container.firstChild);
    container.appendChild(wrapper);
  }
}

function wrapOrphanedStructure(
  container: HTMLElement,
  ancestor: Node | null,
  range: Range | null,
  doc: Document,
): void {
  const elements = Array.from(container.children);
  if (elements.length === 0) return;

  const ancestorEl =
    ancestor?.nodeType === Node.ELEMENT_NODE
      ? (ancestor as Element)
      : ancestor?.parentElement ?? null;

  // Partial selection of list items (<li>...</li>) -> wrap in <ul> or <ol>.
  if (elements.every((el) => el.tagName.toLowerCase() === "li")) {
    const listAncestor = ancestorEl?.closest("ul, ol");
    const listTag = listAncestor?.tagName.toLowerCase() === "ol" ? "ol" : "ul";
    const list = doc.createElement(listTag);
    if (listTag === "ol" && listAncestor) {
      const effectiveStart = computePartialOrderedListStart(listAncestor, range);
      if (effectiveStart !== 1) list.setAttribute("start", String(effectiveStart));
    }
    while (container.firstChild) list.appendChild(container.firstChild);
    container.appendChild(list);
    return;
  }

  // Partial or full inner selection of table sections (<thead>/<tbody>/<tfoot>)
  // -> wrap in <table>...</table>.
  if (
    elements.every((el) => {
      const t = el.tagName.toLowerCase();
      return t === "thead" || t === "tbody" || t === "tfoot";
    })
  ) {
    const table = doc.createElement("table");
    while (container.firstChild) table.appendChild(container.firstChild);
    container.appendChild(table);
    return;
  }

  // Partial selection of table rows or cells -> wrap in <table><tbody>...
  if (elements.every((el) => el.tagName.toLowerCase() === "tr")) {
    const table = doc.createElement("table");
    const tbody = doc.createElement("tbody");
    while (container.firstChild) tbody.appendChild(container.firstChild);
    table.appendChild(tbody);
    container.appendChild(table);
    return;
  }

  if (elements.every((el) => el.tagName.toLowerCase() === "td" || el.tagName.toLowerCase() === "th")) {
    const table = doc.createElement("table");
    const tbody = doc.createElement("tbody");
    const tr = doc.createElement("tr");
    while (container.firstChild) tr.appendChild(container.firstChild);
    tbody.appendChild(tr);
    table.appendChild(tbody);
    container.appendChild(table);
  }
}

function hasRichFormatting(root: HTMLElement): boolean {
  let paragraphCount = 0;
  const walk = (node: Node): boolean => {
    for (const child of Array.from(node.childNodes)) {
      if (child.nodeType !== Node.ELEMENT_NODE) continue;
      const tag = (child as Element).tagName.toLowerCase();
      if (RICH_FORMATTING_TAGS.has(tag)) return true;
      if (tag === "p") {
        paragraphCount += 1;
        if (paragraphCount > 1) return true;
      }
      if (walk(child)) return true;
    }
    return false;
  };
  return walk(root);
}

function serializePlainText(root: Node): string {
  const serializeList = (list: Element, depth: number): string => {
    const isOrdered = list.tagName.toLowerCase() === "ol";
    const startAttr = Number.parseInt(list.getAttribute("start") ?? "1", 10);
    let idx = Number.isFinite(startAttr) && startAttr >= 0 ? startAttr : 1;
    const indent = "  ".repeat(depth);
    const lines: string[] = [];

    for (const child of Array.from(list.children)) {
      if (child.tagName.toLowerCase() !== "li") continue;
      const marker = isOrdered ? `${idx}. ` : "- ";
      const continuationIndent = `${indent}${" ".repeat(marker.length)}`;
      idx += 1;

      let markerEmitted = false;
      let inlineBuf = "";

      const emitTextLine = (raw: string) => {
        const text = raw.trim();
        if (!text) return;
        const prefix = markerEmitted ? continuationIndent : `${indent}${marker}`;
        markerEmitted = true;
        lines.push(`${prefix}${text}`);
      };

      const flushInline = () => {
        if (inlineBuf.length > 0) {
          emitTextLine(inlineBuf);
          inlineBuf = "";
        }
      };

      // Walk list-item children in DOM order so text before, between, and
      // after nested lists preserves its original sequence and block breaks.
      for (const liChild of Array.from(child.childNodes)) {
        if (liChild.nodeType === Node.TEXT_NODE) {
          inlineBuf += liChild.textContent ?? "";
          continue;
        }
        if (liChild.nodeType !== Node.ELEMENT_NODE) continue;
        const liEl = liChild as Element;
        const liTag = liEl.tagName.toLowerCase();
        if (liTag === "ul" || liTag === "ol") {
          flushInline();
          const nested = serializeList(liEl, depth + 1);
          if (nested) {
            if (!markerEmitted) {
              lines.push(`${indent}${marker}`.trimEnd());
              markerEmitted = true;
            }
            lines.push(nested);
          }
        } else if (BLOCK_TAGS.has(liTag)) {
          flushInline();
          const blockText =
            liTag === "table"
              ? serializeTable(liEl)
              : liTag === "pre"
                ? (liEl.textContent ?? "").replace(/\n$/, "")
                : liTag === "blockquote"
                  ? serializePlainText(liEl)
                  : serializeInline(liEl);
          emitTextLine(blockText);
        } else {
          inlineBuf += serializeInline(liEl);
        }
      }
      flushInline();
    }
    return lines.join("\n");
  };

  const serializeTable = (table: Element): string => {
    const rows: string[] = [];
    for (const tr of Array.from(table.querySelectorAll("tr"))) {
      const cells = Array.from(tr.children)
        .filter((c) => {
          const t = c.tagName.toLowerCase();
          return t === "td" || t === "th";
        })
        .map((c) => serializeInline(c).replace(/\s+/g, " ").trim());
      if (cells.length > 0) rows.push(cells.join("\t"));
    }
    return rows.join("\n");
  };

  const serializeInline = (node: Node): string => {
    if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
    if (node.nodeType !== Node.ELEMENT_NODE) return "";
    const el = node as Element;
    const tag = el.tagName.toLowerCase();
    if (tag === "br") return "\n";
    if (tag === "hr") return "---";
    if (tag === "pre") return el.textContent ?? "";
    if (tag === "ul" || tag === "ol") return serializeList(el, 0);
    if (tag === "table") return serializeTable(el);
    let out = "";
    for (const child of Array.from(el.childNodes)) {
      out += serializeInline(child);
    }
    return out;
  };

  const blocks: string[] = [];
  let inlineBuffer = "";
  const flushInline = () => {
    if (inlineBuffer.length > 0) {
      blocks.push(inlineBuffer);
      inlineBuffer = "";
    }
  };

  for (const child of Array.from(root.childNodes)) {
    if (child.nodeType === Node.TEXT_NODE) {
      inlineBuffer += child.textContent ?? "";
      continue;
    }
    if (child.nodeType !== Node.ELEMENT_NODE) continue;
    const el = child as Element;
    const tag = el.tagName.toLowerCase();
    if (BLOCK_TAGS.has(tag)) {
      flushInline();
      let blockText = "";
      if (tag === "ul" || tag === "ol") {
        blockText = serializeList(el, 0);
      } else if (tag === "table") {
        blockText = serializeTable(el);
      } else if (tag === "pre") {
        blockText = (el.textContent ?? "").replace(/\n$/, "");
      } else if (tag === "hr") {
        blockText = "---";
      } else if (tag === "blockquote") {
        blockText = serializePlainText(el);
      } else {
        blockText = serializeInline(el);
      }
      if (blockText.length > 0) blocks.push(blockText);
    } else {
      inlineBuffer += serializeInline(el);
    }
  }
  flushInline();

  // If the selection is a single inline fragment, preserve it verbatim; for
  // multi-block selections join blocks with blank lines.
  if (blocks.length <= 1) return blocks[0] ?? "";
  return blocks.join("\n\n");
}

function buildSanitizedContainer(
  fragment: DocumentFragment,
  ancestor: Node | null,
  range: Range | null,
  doc: Document,
  restoreAncestors: boolean,
  fullElementCopy: boolean,
): HTMLElement {
  const ancestorEl =
    ancestor?.nodeType === Node.ELEMENT_NODE
      ? (ancestor as Element)
      : ancestor?.parentElement ?? null;
  const preserveTopNewlines =
    !fullElementCopy &&
    Boolean(ancestorEl?.closest(".assistant-markdown-p, .whitespace-pre-wrap")) &&
    !ancestorEl?.closest("pre, code");

  const insideAncestorLink =
    !fullElementCopy && Boolean(ancestorEl?.closest("a[href]"));

  const container = doc.createElement("div");
  let prevWasBr = false;
  for (const child of Array.from(fragment.childNodes)) {
    for (const clean of sanitizeNode(
      child,
      doc,
      false,
      fullElementCopy,
      preserveTopNewlines,
      prevWasBr,
      insideAncestorLink,
    )) {
      container.appendChild(clean);
    }
    prevWasBr =
      child.nodeType === Node.ELEMENT_NODE &&
      (child as Element).tagName.toLowerCase() === "br";
  }
  wrapOrphanedStructure(container, ancestor, range, doc);
  if (restoreAncestors) {
    wrapSemanticAncestors(container, ancestor, doc);
  }
  return container;
}

/**
 * Serialize a rendered markdown element (such as an assistant reply body) into
 * clean, style-free semantic HTML suitable for `ClipboardItem("text/html")`.
 * Returns `null` when the content has no rich formatting, is empty, or contains
 * an embedded HTML preview iframe whose source is not represented in the DOM
 * (falling back to plain-text Markdown so no content is lost).
 */
export function serializeElementForClipboard(element: Element): string | null {
  if (element.querySelector("iframe")) return null;
  const doc = element.ownerDocument;
  const fragment = doc.createDocumentFragment();
  for (const child of Array.from(element.childNodes)) {
    fragment.appendChild(child.cloneNode(true));
  }
  const container = buildSanitizedContainer(fragment, element, null, doc, false, true);
  if (!hasRichFormatting(container)) return null;
  const html = container.innerHTML.trim();
  return html.length > 0 ? html : null;
}

/**
 * Build a clean `{ plain, html }` clipboard payload from the active browser
 * selection. `html` is `null` when the selection has no rich formatting, so
 * plain-text selections paste with the destination app's native styling.
 */
export function buildCleanClipboardPayload(
  selection: Selection,
  doc: Document = document,
): { plain: string; html: string | null } | null {
  if (selection.isCollapsed || selection.rangeCount === 0) return null;

  const fragment = doc.createDocumentFragment();
  let firstRange: Range | null = null;
  let commonAncestor: Node | null = null;
  let nonCollapsedRanges = 0;

  for (let i = 0; i < selection.rangeCount; i++) {
    const range = selection.getRangeAt(i);
    if (range.collapsed) continue;
    nonCollapsedRanges += 1;
    if (!firstRange) {
      firstRange = range;
      commonAncestor = range.commonAncestorContainer;
    }
    fragment.appendChild(range.cloneContents());
  }

  if (fragment.childNodes.length === 0) return null;

  const container = buildSanitizedContainer(
    fragment,
    commonAncestor,
    nonCollapsedRanges === 1 ? firstRange : null,
    doc,
    nonCollapsedRanges === 1,
    false,
  );
  const plain = serializePlainText(container);
  if (!plain) return null;

  const html = hasRichFormatting(container) ? container.innerHTML : null;
  return { plain, html };
}

function isEditableNode(target: EventTarget | null): boolean {
  if (!target || typeof Node === "undefined" || !(target instanceof Node)) return false;
  const el = target.nodeType === Node.ELEMENT_NODE ? (target as Element) : target.parentElement;
  if (!el) return false;
  if (el.closest("input, textarea, [contenteditable='true'], [contenteditable='']")) {
    return true;
  }
  return (el as HTMLElement).isContentEditable === true;
}

/**
 * `onCopy` handler for chat transcript containers. Replaces the browser's
 * inline-styled HTML copy (which carries Fleet's background color as a text
 * highlight into Teams/Outlook/Word) with clean semantic HTML + plain text.
 */
export function handleCleanCopy(event: {
  defaultPrevented: boolean;
  clipboardData: DataTransfer | null;
  preventDefault: () => void;
  target: EventTarget | null;
}): void {
  if (event.defaultPrevented || !event.clipboardData) return;
  if (typeof window === "undefined" || typeof document === "undefined") return;
  if (isEditableNode(event.target) || isEditableNode(document.activeElement)) return;

  const selection = window.getSelection();
  if (!selection) return;

  const payload = buildCleanClipboardPayload(selection, document);
  if (!payload) return;

  event.preventDefault();
  event.clipboardData.setData("text/plain", payload.plain);
  if (payload.html) {
    event.clipboardData.setData("text/html", payload.html);
  }
}
