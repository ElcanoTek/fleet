import { afterEach, describe, expect, it, vi } from "vitest";
import {
  buildCleanClipboardPayload,
  handleCleanCopy,
  serializeElementForClipboard,
} from "./cleanCopy";

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  document.body.replaceChildren();
});

function selectNodeContents(node: Node): Selection {
  const range = document.createRange();
  range.selectNodeContents(node);
  const sel = window.getSelection()!;
  sel.removeAllRanges();
  sel.addRange(range);
  return sel;
}

function makeFakeClipboardEvent(target: EventTarget) {
  const data = new Map<string, string>();
  const preventDefault = vi.fn();
  const event = {
    defaultPrevented: false,
    target,
    preventDefault,
    clipboardData: {
      setData: (type: string, value: string) => {
        data.set(type, value);
      },
    } as unknown as DataTransfer,
  };
  return { event, data, preventDefault };
}

describe("cleanCopy", () => {
  it("writes only plain text for a single plain paragraph with inline styles/classes", () => {
    const p = document.createElement("p");
    p.className = "assistant-markdown-p";
    p.style.backgroundColor = "rgb(245, 244, 240)";
    p.style.color = "rgb(30, 30, 30)";
    p.style.fontFamily = "Nebula Sans";
    p.textContent =
      "After reviewing the intake form, we'll optimize toward the $0.40 eCPDPV primary goal.";
    document.body.appendChild(p);

    const { event, data, preventDefault } = makeFakeClipboardEvent(p);
    selectNodeContents(p);
    handleCleanCopy(event);

    expect(preventDefault).toHaveBeenCalledTimes(1);
    expect(data.get("text/plain")).toBe(
      "After reviewing the intake form, we'll optimize toward the $0.40 eCPDPV primary goal.",
    );
    expect(data.has("text/html")).toBe(false);
  });

  it("strips styles, classes, and data attributes while keeping semantic formatting", () => {
    const wrapper = document.createElement("div");
    wrapper.className = "assistant-markdown";
    wrapper.style.backgroundColor = "rgb(24, 24, 27)";

    const p = document.createElement("p");
    p.className = "assistant-markdown-p";
    p.style.color = "rgb(244, 244, 245)";
    p.appendChild(document.createTextNode("Target "));

    const strong = document.createElement("strong");
    strong.className = "assistant-markdown-strong";
    strong.style.backgroundColor = "rgb(39, 39, 42)";
    strong.textContent = "$0.40 eCPDPV";
    p.appendChild(strong);

    p.appendChild(document.createTextNode(" and see "));

    const reportUrl = "https://example.com/report";
    const link = document.createElement("a");
    link.className = "assistant-markdown-link";
    link.setAttribute("href", reportUrl);
    link.dataset.testid = "report-link";
    link.textContent = "the report";
    p.appendChild(link);

    wrapper.appendChild(p);
    document.body.appendChild(wrapper);

    const { event, data, preventDefault } = makeFakeClipboardEvent(wrapper);
    selectNodeContents(wrapper);
    handleCleanCopy(event);

    expect(preventDefault).toHaveBeenCalledTimes(1);
    expect(data.get("text/plain")).toBe("Target $0.40 eCPDPV and see the report");
    expect(data.get("text/html")).toBe(
      '<p>Target <strong>$0.40 eCPDPV</strong> and see <a href="https://example.com/report">the report</a></p>',
    );
  });

  it("unwraps unsafe link protocols instead of emitting dangerous hrefs", () => {
    const wrapper = document.createElement("div");
    const p = document.createElement("p");

    const jsLink = document.createElement("a");
    jsLink.setAttribute("href", "javascript:alert(1)");
    jsLink.textContent = "click";
    p.appendChild(jsLink);

    p.appendChild(document.createTextNode(" and "));

    const strong = document.createElement("strong");
    strong.textContent = "bold";
    p.appendChild(strong);

    wrapper.appendChild(p);
    document.body.appendChild(wrapper);

    const payload = buildCleanClipboardPayload(selectNodeContents(wrapper));
    expect(payload?.html).toBe("<p>click and <strong>bold</strong></p>");
    expect(payload?.html).not.toContain("javascript:");
  });

  it("strips code block toolbars, Copy buttons, SVGs, and reply-actions chrome", () => {
    const article = document.createElement("article");

    const preWrap = document.createElement("div");
    preWrap.className = "assistant-markdown-pre-wrapper";

    const toolbar = document.createElement("div");
    toolbar.className = "assistant-markdown-pre-toolbar";
    const lang = document.createElement("span");
    lang.textContent = "python";
    const copyBtn = document.createElement("button");
    copyBtn.textContent = "Copy";
    toolbar.append(lang, copyBtn);

    const pre = document.createElement("pre");
    pre.className = "assistant-markdown-pre";
    const code = document.createElement("code");
    code.className = "assistant-markdown-code-block";
    const kw = document.createElement("span");
    kw.className = "hl-kw";
    kw.style.color = "rgb(147, 51, 234)";
    kw.textContent = "print";
    code.append(kw, document.createTextNode('("hi")'));
    pre.appendChild(code);

    preWrap.append(toolbar, pre);

    const actions = document.createElement("div");
    actions.className = "reply-actions";
    const replyCopy = document.createElement("button");
    replyCopy.textContent = "Copy";
    const regen = document.createElement("button");
    regen.textContent = "Regenerate";
    actions.append(replyCopy, regen);

    article.append(preWrap, actions);
    document.body.appendChild(article);

    const payload = buildCleanClipboardPayload(selectNodeContents(article));
    expect(payload).toEqual({
      plain: 'print("hi")',
      html: '<pre><code>print("hi")</code></pre>',
    });
  });

  it("wraps partial list-item selections in their parent list tag and preserves ol start", () => {
    const ol = document.createElement("ol");
    ol.className = "assistant-markdown-ol";
    ol.setAttribute("start", "3");
    const li1 = document.createElement("li");
    li1.textContent = "Third step";
    const li2 = document.createElement("li");
    li2.textContent = "Fourth step";
    const li3 = document.createElement("li");
    li3.textContent = "Fifth step";
    ol.append(li1, li2, li3);
    document.body.appendChild(ol);

    const range = document.createRange();
    range.setStartBefore(li1);
    range.setEndAfter(li2);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    const payload = buildCleanClipboardPayload(sel);
    expect(payload).toEqual({
      plain: "3. Third step\n4. Fourth step",
      html: '<ol start="3"><li>Third step</li><li>Fourth step</li></ol>',
    });
  });

  it("serializes tables cleanly with tab-separated plain text and style-free HTML", () => {
    const table = document.createElement("table");
    table.className = "assistant-markdown-table";
    const thead = document.createElement("thead");
    const hr = document.createElement("tr");
    const th1 = document.createElement("th");
    th1.textContent = "Metric";
    const th2 = document.createElement("th");
    th2.textContent = "Goal";
    hr.append(th1, th2);
    thead.appendChild(hr);

    const tbody = document.createElement("tbody");
    const br = document.createElement("tr");
    const td1 = document.createElement("td");
    td1.textContent = "eCPDPV";
    const td2 = document.createElement("td");
    td2.textContent = "$0.40";
    br.append(td1, td2);
    tbody.appendChild(br);

    table.append(thead, tbody);
    document.body.appendChild(table);

    const payload = buildCleanClipboardPayload(selectNodeContents(table));
    expect(payload).toEqual({
      plain: "Metric\tGoal\neCPDPV\t$0.40",
      html: "<table><thead><tr><th>Metric</th><th>Goal</th></tr></thead><tbody><tr><td>eCPDPV</td><td>$0.40</td></tr></tbody></table>",
    });
  });

  it("converts task-list checkboxes to readable markers", () => {
    const ul = document.createElement("ul");
    const li1 = document.createElement("li");
    const cb1 = document.createElement("input");
    cb1.type = "checkbox";
    cb1.checked = true;
    li1.append(cb1, document.createTextNode("Done"));

    const li2 = document.createElement("li");
    const cb2 = document.createElement("input");
    cb2.type = "checkbox";
    cb2.checked = false;
    li2.append(cb2, document.createTextNode("Pending"));

    ul.append(li1, li2);
    document.body.appendChild(ul);

    const payload = buildCleanClipboardPayload(selectNodeContents(ul));
    expect(payload).toEqual({
      plain: "- [x] Done\n- [ ] Pending",
      html: "<ul><li>[x] Done</li><li>[ ] Pending</li></ul>",
    });
  });

  it("does not intercept copies inside textarea or input elements", () => {
    const ta = document.createElement("textarea");
    ta.value = "Draft reply";
    document.body.appendChild(ta);
    ta.focus();

    const p = document.createElement("p");
    p.textContent = "Other text";
    document.body.appendChild(p);
    selectNodeContents(p);

    const { event, data, preventDefault } = makeFakeClipboardEvent(ta);
    handleCleanCopy(event);

    expect(preventDefault).not.toHaveBeenCalled();
    expect(data.size).toBe(0);
  });

  it("serializeElementForClipboard returns null for plain text and clean HTML for formatted replies", () => {
    const plainWrap = document.createElement("div");
    const p = document.createElement("p");
    p.className = "assistant-markdown-p";
    p.textContent = "Just one plain sentence.";
    plainWrap.appendChild(p);
    expect(serializeElementForClipboard(plainWrap)).toBeNull();

    const richWrap = document.createElement("div");
    const h2 = document.createElement("h2");
    h2.className = "assistant-markdown-h2";
    h2.textContent = "Summary";
    const p2 = document.createElement("p");
    p2.className = "assistant-markdown-p";
    p2.textContent = "Ready to launch.";
    richWrap.append(h2, p2);
    expect(serializeElementForClipboard(richWrap)).toBe("<h2>Summary</h2><p>Ready to launch.</p>");
  });

  it("preserves empty table cells so values do not shift under the wrong header", () => {
    const table = document.createElement("table");
    const tbody = document.createElement("tbody");
    const tr = document.createElement("tr");
    const emptyTd = document.createElement("td");
    const valTd = document.createElement("td");
    valTd.textContent = "42";
    tr.append(emptyTd, valTd);
    tbody.appendChild(tr);
    table.appendChild(tbody);
    document.body.appendChild(table);

    const payload = buildCleanClipboardPayload(selectNodeContents(table));
    expect(payload).toEqual({
      plain: "\t42",
      html: "<table><tbody><tr><td></td><td>42</td></tr></tbody></table>",
    });
  });

  it("restores enclosing semantic ancestors for selections inside a link or bold span", () => {
    const reportUrl = "https://example.com/report";
    const p = document.createElement("p");
    const strong = document.createElement("strong");
    const link = document.createElement("a");
    link.setAttribute("href", reportUrl);
    link.textContent = "quarterly report";
    strong.appendChild(link);
    p.appendChild(strong);
    document.body.appendChild(p);

    const textNode = link.firstChild!;
    const range = document.createRange();
    range.setStart(textNode, 0);
    range.setEnd(textNode, 9); // "quarterly"
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    const payload = buildCleanClipboardPayload(sel);
    expect(payload).toEqual({
      plain: "quarterly",
      html: '<strong><a href="https://example.com/report">quarterly</a></strong>',
    });
  });

  it("offsets ordered-list start when copying a slice after the first item", () => {
    const ol = document.createElement("ol");
    ol.setAttribute("start", "3");
    const li1 = document.createElement("li");
    li1.textContent = "Third";
    const li2 = document.createElement("li");
    li2.textContent = "Fourth";
    const li3 = document.createElement("li");
    li3.textContent = "Fifth";
    ol.append(li1, li2, li3);
    document.body.appendChild(ol);

    const range = document.createRange();
    range.setStartBefore(li2);
    range.setEndAfter(li3);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    const payload = buildCleanClipboardPayload(sel);
    expect(payload).toEqual({
      plain: "4. Fourth\n5. Fifth",
      html: '<ol start="4"><li>Fourth</li><li>Fifth</li></ol>',
    });
  });

  it("preserves unified diff markers in both full reply copies and partial diff selections", () => {
    const wrap = document.createElement("div");
    const diff = document.createElement("div");
    diff.className = "diff-block-wrapper";
    diff.setAttribute("data-copy-diff", "@@ -1,2 +1,2 @@\n-old line\n+new line");
    const body = document.createElement("div");
    body.className = "diff-block-body";

    const delRow = document.createElement("div");
    delRow.className = "diff-line diff-line-deletion";
    delRow.setAttribute("data-diff-line-type", "deletion");
    const delGutter = document.createElement("span");
    delGutter.className = "diff-gutter";
    delGutter.setAttribute("aria-hidden", "true");
    delGutter.textContent = "-";
    const delBody = document.createElement("span");
    delBody.className = "diff-line-body";
    const delSr = document.createElement("span");
    delSr.className = "sr-only";
    delSr.textContent = "removed line: ";
    delBody.append(delSr, document.createTextNode("old line"));
    delRow.append(delGutter, delBody);

    const addRow = document.createElement("div");
    addRow.className = "diff-line diff-line-addition";
    addRow.setAttribute("data-diff-line-type", "addition");
    const addGutter = document.createElement("span");
    addGutter.className = "diff-gutter";
    addGutter.setAttribute("aria-hidden", "true");
    addGutter.textContent = "+";
    const addBody = document.createElement("span");
    addBody.className = "diff-line-body";
    addBody.textContent = "new line";
    addRow.append(addGutter, addBody);

    body.append(delRow, addRow);
    diff.appendChild(body);
    wrap.appendChild(diff);
    document.body.appendChild(wrap);

    expect(serializeElementForClipboard(wrap)).toBe(
      "<pre><code>@@ -1,2 +1,2 @@\n-old line\n+new line</code></pre>",
    );

    const range = document.createRange();
    range.setStartBefore(delRow);
    range.setEndAfter(addRow);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);
    const partial = buildCleanClipboardPayload(sel);
    expect(partial).toEqual({
      plain: "-old line\n+new line",
      html: "<pre><code>-old line\n+new line</code></pre>",
    });
  });

  it("keeps nested list items and surrounding paragraphs in original DOM order", () => {
    const ul = document.createElement("ul");
    const li = document.createElement("li");
    const beforeP = document.createElement("p");
    beforeP.textContent = "Before";
    const nested = document.createElement("ul");
    const nestedLi = document.createElement("li");
    nestedLi.textContent = "Nested";
    nested.appendChild(nestedLi);
    const afterP = document.createElement("p");
    afterP.textContent = "After";
    li.append(beforeP, nested, afterP);
    ul.appendChild(li);
    document.body.appendChild(ul);

    const payload = buildCleanClipboardPayload(selectNodeContents(ul));
    expect(payload?.plain).toBe("- Before\n  - Nested\n  After");
    expect(payload?.html).toBe("<ul><li><p>Before</p><ul><li>Nested</li></ul><p>After</p></li></ul>");
  });

  it("restricts diff reconstruction to only the selected rows when selection crosses prose and diff", () => {
    const container = document.createElement("div");
    const intro = document.createElement("p");
    intro.textContent = "Summary:";

    const diff = document.createElement("div");
    diff.className = "diff-block-wrapper";
    diff.setAttribute("data-copy-diff", "-first\n+second\n+unselected third");
    const body = document.createElement("div");
    body.className = "diff-block-body";

    const row1 = document.createElement("div");
    row1.setAttribute("data-diff-line-type", "deletion");
    row1.textContent = "first";
    const row2 = document.createElement("div");
    row2.setAttribute("data-diff-line-type", "addition");
    row2.textContent = "second";
    const row3 = document.createElement("div");
    row3.setAttribute("data-diff-line-type", "addition");
    row3.textContent = "unselected third";

    body.append(row1, row2, row3);
    diff.appendChild(body);
    container.append(intro, diff);
    document.body.appendChild(container);

    const range = document.createRange();
    range.setStartBefore(intro);
    range.setEndAfter(row2);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    const payload = buildCleanClipboardPayload(sel);
    expect(payload).toEqual({
      plain: "Summary:\n\n-first\n+second",
      html: "<p>Summary:</p><pre><code>-first\n+second</code></pre>",
    });
    expect(payload?.plain).not.toContain("unselected third");
    expect(payload?.html).not.toContain("unselected third");
  });

  it("preserves images as labeled links instead of silently dropping them", () => {
    const chartUrl = "https://fleet.example/api/conversations/c1/workspace/chart.png";
    const wrap = document.createElement("div");
    const p = document.createElement("p");
    p.textContent = "Performance chart:";
    const img = document.createElement("img");
    img.setAttribute("alt", "ROAS trend chart");
    img.setAttribute("src", chartUrl);
    wrap.append(p, img);
    document.body.appendChild(wrap);

    expect(serializeElementForClipboard(wrap)).toBe(
      '<p>Performance chart:</p><a href="https://fleet.example/api/conversations/c1/workspace/chart.png">ROAS trend chart</a>',
    );
  });

  it("converts preserved single newlines in assistant paragraphs into <br> without doubling <br>\\n", () => {
    const p = document.createElement("p");
    p.className = "assistant-markdown-p";
    const s1 = document.createElement("strong");
    s1.textContent = "Name:";
    const s2 = document.createElement("strong");
    s2.textContent = "Email:";
    p.append(
      s1,
      document.createTextNode(" Alice\n"),
      s2,
      document.createTextNode(" alice@example.com"),
      document.createElement("br"),
      document.createTextNode("\nNotes"),
    );
    document.body.appendChild(p);

    const payload = buildCleanClipboardPayload(selectNodeContents(p));
    expect(payload).toEqual({
      plain: "Name: Alice\nEmail: alice@example.com\nNotes",
      html: "<strong>Name:</strong> Alice<br><strong>Email:</strong> alice@example.com<br>Notes",
    });
  });

  it("falls back to plain-text Markdown when a reply contains an HTML preview iframe", () => {
    const wrap = document.createElement("div");
    const h2 = document.createElement("h2");
    h2.textContent = "Report";
    const iframe = document.createElement("iframe");
    wrap.append(h2, iframe);

    expect(serializeElementForClipboard(wrap)).toBeNull();
  });

  it("preserves the outer link destination when an image is wrapped inside an anchor", () => {
    const reportUrl = "https://fleet.example/report.pdf";
    const thumbUrl = "https://fleet.example/thumb.png";
    const wrap = document.createElement("div");
    const link = document.createElement("a");
    link.setAttribute("href", reportUrl);
    const img = document.createElement("img");
    img.setAttribute("alt", "Report");
    img.setAttribute("src", thumbUrl);
    link.appendChild(img);
    wrap.appendChild(link);

    expect(serializeElementForClipboard(wrap)).toBe(
      '<a href="https://fleet.example/report.pdf">Report</a>',
    );
  });

  it("preserves zero-based ordered-list numbering", () => {
    const ol = document.createElement("ol");
    ol.setAttribute("start", "0");
    const li0 = document.createElement("li");
    li0.textContent = "Initialize";
    const li1 = document.createElement("li");
    li1.textContent = "Run";
    ol.append(li0, li1);
    document.body.appendChild(ol);

    const payload = buildCleanClipboardPayload(selectNodeContents(ol));
    expect(payload).toEqual({
      plain: "0. Initialize\n1. Run",
      html: '<ol start="0"><li>Initialize</li><li>Run</li></ol>',
    });
  });

  it("excludes collapsed <details> bodies while keeping their summary", () => {
    const wrap = document.createElement("div");
    const details = document.createElement("details");
    const summary = document.createElement("summary");
    summary.textContent = "Tool call: list_deals";
    const body = document.createElement("pre");
    body.textContent = '{"secret_arg": "hidden"}';
    details.append(summary, body);
    wrap.appendChild(details);
    document.body.appendChild(wrap);

    const payload = buildCleanClipboardPayload(selectNodeContents(wrap));
    expect(payload?.plain).toBe("Tool call: list_deals");
    expect(payload?.plain).not.toContain("hidden");
    expect(payload?.html).toBeNull();
  });

  it("preserves line breaks in multiline whitespace-pre-wrap user bubbles", () => {
    const wrap = document.createElement("div");
    const userBubble = document.createElement("div");
    userBubble.className = "whitespace-pre-wrap";
    userBubble.textContent = "Line one\nLine two";
    const assistantP = document.createElement("p");
    assistantP.className = "assistant-markdown-p";
    const strong = document.createElement("strong");
    strong.textContent = "Reply";
    assistantP.appendChild(strong);
    wrap.append(userBubble, assistantP);
    document.body.appendChild(wrap);

    const payload = buildCleanClipboardPayload(selectNodeContents(wrap));
    expect(payload).toEqual({
      plain: "Line one\nLine two\n\nReply",
      html: "<p>Line one<br>Line two</p><p><strong>Reply</strong></p>",
    });
  });
});
