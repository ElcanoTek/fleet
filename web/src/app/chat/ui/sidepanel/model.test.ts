import { describe, expect, it } from "vitest";
import type { Approval, Message } from "../history";
import { emailCards, loadsOutsideParts, madeAnything, previewUrl, resolveEmail, sidePanelFileType } from "./model";

// A host a sample page loads parts from. Named here because stack-check reads a
// remote tag in any file of web/src as one that is served; these never are.
const ELSEWHERE = "https://cdn.example";

const approval = (id: string, tool = "mcp_sendgrid_send_email") => ({ id, tool, status: "pending" }) as Approval;

describe("sidePanelFileType", () => {
  it.each([
    ["out/Chart.PNG", "image"],
    ["logo.svg", "image"],
    ["spend.csv", "table"],
    ["a.b.tsv", "table"],
    ["report.html", "page"],
    ["deck.pdf", "pdf"],
    ["deck.pptx", null],
    ["book.xlsx", null],
    ["csv", null],
    [".csv", null],
    ["out.csv/readme", null],
  ])("%s → %s", (path, type) => expect(sidePanelFileType(path)).toBe(type));
});

it("previewUrl swaps the route and nothing in the path", () => {
  expect(previewUrl("/api/conversations/c1/workspace/a/workspace/b.html")).toBe("/api/conversations/c1/preview/a/workspace/b.html");
});

describe("loadsOutsideParts", () => {
  it.each([
    [`<script src="${ELSEWHERE}/chart.js"></script>`, true],
    ["<img alt=x src=chart.png>", true],
    ['<img src="data:image/png;base64,AA">', false],
    [`<link rel="stylesheet" href="${ELSEWHERE}/a.css">`, true],
    ['<link rel="icon" href="data:,">', false],
    ['<script>const a = "https://x.example"</script><a href="https://x.example">x</a>', false],
    ['<img src="">', false],
  ])("%s → %s", (html, outside) => expect(loadsOutsideParts(html)).toBe(outside));
});

describe("madeAnything", () => {
  const reply = (content: string) => [{ id: 1, role: "assistant", content }] as Message[];
  it.each([
    ["see [spend.csv](spend.csv)", true],
    ["![chart](<out/a b.png>)", true],
    ["see [docs](https://x.example/a.csv), [mail](mailto:a@x.example), [top](#top)", false],
    ["plain words", false],
  ])("%s → %s", (text, made) => expect(madeAnything(reply(text), 0, 0)).toBe(made));
  it("counts cards, and not what the person wrote", () => {
    expect(madeAnything([], 1, 0)).toBe(true);
    expect(madeAnything([{ id: 1, role: "user", content: "[a](a.csv)" }] as Message[], 0, 0)).toBe(false);
  });
});

describe("emails", () => {
  const messages = [
    { id: 1, approvals: [approval("a"), approval("x", "bash")] },
    { id: 2 },
    { id: 3, approvals: [approval("b", "preview_email")] },
  ] as Message[];
  const emails = emailCards(messages);

  it("lists the email cards only, oldest first", () => {
    expect(emails.map((a) => a.id)).toEqual(["a", "b"]);
  });

  it("follows the newest when that is what was opened", () => {
    const next = [...emails, approval("c")];
    expect(resolveEmail({ kind: "email", id: "b", follow: true }, next)).toEqual({ email: next[2], newer: null });
  });

  it("keeps an older one opened on purpose, and names the newer", () => {
    expect(resolveEmail({ kind: "email", id: "a", follow: false }, emails)).toEqual({ email: emails[0], newer: emails[1] });
    expect(resolveEmail({ kind: "email", id: "b", follow: false }, emails)?.newer).toBeNull();
  });

  it("closes when its card is gone", () => {
    expect(resolveEmail({ kind: "email", id: "z", follow: true }, emails)).toBeNull();
  });
});
