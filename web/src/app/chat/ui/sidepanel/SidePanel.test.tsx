import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setEmailDraft } from "../emailEdit";
import type { Approval } from "../history";
import { readFilesOpenBeside, writeFilesOpenBeside } from "@/app/shared/lib/storage";
import { SidePanel, type SidePanelProps } from "./SidePanel";
import { workbookBytes } from "./xlsx.testkit";

// A host a sample page loads parts from. Named here because stack-check reads a
// remote tag in any file of web/src as one that is served; these never are.
const ELSEWHERE = "https://cdn.example";

const email = (id: string, content: string, type = "text/plain") =>
  ({
    id,
    tool: "mcp_sendgrid_send_email",
    status: "pending",
    summary: { to: "ops@example.com", subject: `Subject ${id}`, content, content_type: type },
  }) as Approval;

const props = (over: Partial<SidePanelProps>): SidePanelProps => ({
  target: { kind: "email", id: "a", follow: true },
  email: null,
  chart: null,
  fileRevision: "1",
  storageScope: "c1",
  made: { convId: "c1", emails: [], charts: [] },
  canOpenFile: () => true,
  onOpenFile: vi.fn(() => true),
  onOpenChart: vi.fn(),
  onOpenList: vi.fn(),
  onOpenEmail: vi.fn(),
  onGoToCard: vi.fn(),
  onClose: vi.fn(),
  ...over,
});
const FILE = { kind: "file", path: "out/spend.csv", url: "/api/conversations/c1/workspace/out/spend.csv" } as const;

beforeEach(() => window.localStorage.clear());
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("SidePanel: an email", () => {
  it("shows the newest and says it was updated, for a while", () => {
    vi.useFakeTimers();
    const { rerender } = render(<SidePanel {...props({ email: { email: email("a", "First"), newer: null } })} />);
    expect(screen.getByText("First")).toBeTruthy();
    expect(screen.queryByTestId("side-panel-updated")).toBeNull();
    rerender(<SidePanel {...props({ email: { email: email("b", "Second"), newer: null } })} />);
    expect(screen.getByText("Second")).toBeTruthy();
    expect(screen.getByTestId("side-panel-updated")).toBeTruthy();
    act(() => void vi.advanceTimersByTime(6000));
    expect(screen.queryByTestId("side-panel-updated")).toBeNull();
  });

  it("shows what is being typed into its card", () => {
    render(<SidePanel {...props({ email: { email: email("a", "First"), newer: null } })} />);
    act(() => setEmailDraft("a", { base: { fields: { body: "First" } }, values: { subject: "Better", body: "Typed" } }));
    expect(screen.getByRole("heading", { name: "Better" })).toBeTruthy();
    expect(screen.getByText("Typed")).toBeTruthy();
    act(() => setEmailDraft("a", undefined));
  });

  it("shows a sent email as it was sent, not as it was staged", () => {
    const sent = { ...email("a", "Staged"), status: "approved", emailEdit: { to: ["bea@example.com"], subject: "Corrected", body: "As sent" } } as Approval;
    render(<SidePanel {...props({ email: { email: sent, newer: null } })} />);
    expect(screen.getByRole("heading", { name: "Corrected" })).toBeTruthy();
    expect(screen.getByText("As sent")).toBeTruthy();
    expect(screen.getByText("bea@example.com")).toBeTruthy();
    expect(screen.queryByText("Staged")).toBeNull();
  });

  it("links to its card and to a newer email", () => {
    const p = props({ email: { email: email("a", "First"), newer: email("b", "Second") } });
    render(<SidePanel {...p} />);
    fireEvent.click(screen.getByTestId("side-panel-go-to-card"));
    expect(p.onGoToCard).toHaveBeenCalledWith("a");
    fireEvent.click(screen.getByRole("button", { name: "Show it" }));
    expect(p.onOpenEmail).toHaveBeenCalledWith("b");
  });

  it("has no way to send from here", () => {
    render(<SidePanel {...props({ email: { email: email("a", "First"), newer: null } })} />);
    expect(screen.queryByRole("button", { name: /^send/i })).toBeNull();
  });
});

describe("SidePanel: a file", () => {
  const serve = (...answers: (string | number)[]) => {
    const fetched = vi.fn(async () => {
      const next = answers.length > 1 ? answers.shift()! : answers[0];
      return typeof next === "number" ? new Response("", { status: next }) : new Response(next);
    });
    vi.stubGlobal("fetch", fetched);
    return fetched;
  };

  it("is read again on a new revision, and redrawn only if it changed", async () => {
    const fetched = serve("a,b\n1,2\n", "a,b\n1,2\n", "a,b\n1,9\n");
    const { rerender } = render(<SidePanel {...props({ target: FILE })} />);
    expect(await screen.findByRole("cell", { name: "2" })).toBeTruthy();
    rerender(<SidePanel {...props({ target: FILE, fileRevision: "2" })} />);
    await waitFor(() => expect(fetched).toHaveBeenCalledTimes(2));
    expect(screen.queryByTestId("side-panel-updated")).toBeNull();
    rerender(<SidePanel {...props({ target: FILE, fileRevision: "3" })} />);
    expect(await screen.findByRole("cell", { name: "9" })).toBeTruthy();
    expect(screen.getByTestId("side-panel-updated")).toBeTruthy();
  });

  it("keeps what it shows when the file cannot be read again, and says so when it never could", async () => {
    const fetched = serve("a\n1\n", 404);
    const { rerender, unmount } = render(<SidePanel {...props({ target: FILE })} />);
    await screen.findByRole("cell", { name: "1" });
    rerender(<SidePanel {...props({ target: FILE, fileRevision: "2" })} />);
    await waitFor(() => expect(fetched).toHaveBeenCalledTimes(2));
    expect(screen.getByRole("cell", { name: "1" })).toBeTruthy();
    unmount();
    render(<SidePanel {...props({ target: FILE })} />);
    expect((await screen.findByRole("alert")).textContent).toMatch(/can’t be shown here/);
  });

  it("says once that files open here, and Download files instead turns that off", async () => {
    serve("a\n1\n");
    const p = props({ target: FILE });
    const { unmount } = render(<SidePanel {...p} />);
    const instead = screen.getByRole("link", { name: "Download files instead" });
    expect(instead.getAttribute("download")).toBe("spend.csv");
    fireEvent.click(instead);
    expect(readFilesOpenBeside()).toBe(false);
    expect(p.onClose).toHaveBeenCalled();
    unmount();
    writeFilesOpenBeside(true);
    render(<SidePanel {...p} />);
    expect(screen.queryByTestId("side-panel-files-notice")).toBeNull();
    await screen.findByRole("cell", { name: "1" });
  });
});

describe("SidePanel: a page and a PDF", () => {
  const page = (body: string, path = "out/report.html") => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(body)));
    return props({ target: { kind: "file", path, url: `/api/conversations/c1/workspace/${path}` } });
  };

  it("draws an HTML file in a frame that shares nothing with the app", async () => {
    render(<SidePanel {...page("<h1>Report</h1>")} />);
    const frame = await screen.findByTestId("side-panel-page");
    expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
    expect(frame.getAttribute("src")).toBe("/api/conversations/c1/preview/out/report.html");
    expect(frame.getAttribute("srcdoc")).toBeNull();
    expect(screen.queryByTestId("side-panel-outside-note")).toBeNull();
  });

  it("says when parts of it are loaded from elsewhere", async () => {
    render(<SidePanel {...page(`<script src="${ELSEWHERE}/chart.js"></script>`)} />);
    expect(await screen.findByTestId("side-panel-outside-note")).toBeTruthy();
  });

  it("puts the file back when a link takes its frame away, but not for ever", async () => {
    render(<SidePanel {...page("<a href='https://x.example'>x</a>")} />);
    const first = await screen.findByTestId("side-panel-page");
    fireEvent.load(first);
    expect(screen.queryByTestId("side-panel-link-note")).toBeNull();
    fireEvent.load(first);
    expect(screen.getByTestId("side-panel-link-note")).toBeTruthy();
    expect(screen.getByTestId("side-panel-page")).not.toBe(first);
    for (let i = 0; i < 20; i++) fireEvent.load(screen.getByTestId("side-panel-page"));
    const last = screen.getByTestId("side-panel-page");
    fireEvent.load(last);
    fireEvent.load(last);
    expect(screen.getByTestId("side-panel-page")).toBe(last);
  });

  it("leaves a PDF to the browser's viewer, and says so when there is none", async () => {
    vi.stubGlobal("navigator", { ...window.navigator, pdfViewerEnabled: true });
    const { unmount } = render(<SidePanel {...page("%PDF-1.4", "out/report.pdf")} />);
    expect((await screen.findByTestId("side-panel-pdf")).getAttribute("src")).toBe("/api/conversations/c1/preview/out/report.pdf");
    unmount();
    vi.stubGlobal("navigator", { ...window.navigator, pdfViewerEnabled: false });
    render(<SidePanel {...page("%PDF-1.4", "out/report.pdf")} />);
    expect(await screen.findByRole("alert")).toBeTruthy();
  });
});

describe("SidePanel: everything made in the chat", () => {
  const outputs = (...names: string[]) => ({
    outputs: names.map((name, i) => ({ path: `out/${name}`, name, size: 2048, modified_at: 1000 + i, shared: true })),
    total: names.length,
    shared_count: 0,
    team_visible: false,
    truncated: false,
  });
  const list = (over: Partial<SidePanelProps> = {}) => props({ target: { kind: "list" }, ...over });
  const answer = (...bodies: (object | number)[]) => {
    const fetched = vi.fn(async (_url: string) => {
      const next = bodies.length > 1 ? bodies.shift()! : bodies[0];
      return typeof next === "number" ? new Response("", { status: next }) : new Response(JSON.stringify(next));
    });
    vi.stubGlobal("fetch", fetched);
    return fetched;
  };

  it("lists emails and files newest first, and opens the one clicked", async () => {
    const fetched = answer(outputs("old.csv", "new.html"));
    const p = list({ made: { convId: "c1", emails: [email("a", "x"), email("b", "y")], charts: [] } });
    render(<SidePanel {...p} />);
    await screen.findByText("new.html");
    expect(fetched.mock.calls[0][0]).toBe("/api/conversations/c1/outputs");
    const rows = screen.getByTestId("side-panel-made").querySelectorAll("button");
    expect([...rows].map((r) => r.textContent!.match(/Subject \w|new\.html|old\.csv/)![0])).toEqual(["Subject b", "Subject a", "new.html", "old.csv"]);
    fireEvent.click(rows[1]);
    expect(p.onOpenEmail).toHaveBeenCalledWith("a");
    fireEvent.click(rows[2]);
    expect(p.onOpenFile).toHaveBeenCalledWith("/api/conversations/c1/workspace/out/new.html");
  });

  it("downloads a file the panel cannot show", async () => {
    answer(outputs("deck.pptx"));
    render(<SidePanel {...list({ canOpenFile: () => false })} />);
    const link = (await screen.findByText("deck.pptx")).closest("a")!;
    expect(link.getAttribute("download")).toBe("deck.pptx");
    expect(link.getAttribute("href")).toBe("/api/conversations/c1/workspace/out/deck.pptx");
  });

  it("follows the chat, keeps what it shows when it cannot, and says when it never could", async () => {
    const fetched = answer(outputs("a.csv"), outputs("a.csv", "b.csv"), 500);
    const { rerender, unmount } = render(<SidePanel {...list()} />);
    await screen.findByText("a.csv");
    rerender(<SidePanel {...list({ fileRevision: "2" })} />);
    await screen.findByText("b.csv");
    rerender(<SidePanel {...list({ fileRevision: "3" })} />);
    await waitFor(() => expect(fetched).toHaveBeenCalledTimes(3));
    expect(screen.getByText("b.csv")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    unmount();
    render(<SidePanel {...list()} />);
    expect(await screen.findByRole("alert")).toBeTruthy();
  });

  it("is one button away from an open item, and not from itself", () => {
    const p = props({ email: { email: email("a", "First"), newer: null } });
    const { unmount } = render(<SidePanel {...p} />);
    fireEvent.click(screen.getByTestId("side-panel-list"));
    expect(p.onOpenList).toHaveBeenCalled();
    unmount();
    answer(outputs());
    render(<SidePanel {...list()} />);
    expect(screen.queryByTestId("side-panel-list")).toBeNull();
  });
});

describe("SidePanel: the frame", () => {
  it("resizes with the keyboard within its limits, and remembers", () => {
    const p = props({ email: { email: email("a", "First"), newer: null } });
    const { unmount } = render(<SidePanel {...p} />);
    const divider = screen.getByTestId("side-panel-resize");
    const now = () => screen.getByTestId("side-panel-resize").getAttribute("aria-valuenow");
    expect(now()).toBe("50");
    fireEvent.keyDown(divider, { key: "ArrowLeft" });
    expect(now()).toBe("54");
    fireEvent.keyDown(divider, { key: "End" });
    fireEvent.keyDown(divider, { key: "ArrowLeft" });
    expect(now()).toBe("70");
    unmount();
    render(<SidePanel {...p} />);
    expect(now()).toBe("70");
    fireEvent.keyDown(screen.getByTestId("side-panel-resize"), { key: "Enter" });
    expect(now()).toBe("50");
  });
});

describe("SidePanel: an Excel workbook", () => {
  const BOOK = { kind: "file", path: "out/book.xlsx", url: "/api/conversations/c1/workspace/out/book.xlsx" } as const;
  const rows = (text: string, value = 5) => `<row r="2"><c r="A2" t="inlineStr"><is><t>${text}</t></is></c><c r="B2"><v>${value}</v></c></row>`;
  const serve = (...bodies: BodyInit[]) =>
    vi.stubGlobal("fetch", vi.fn(async () => new Response(bodies.length > 1 ? bodies.shift() : bodies[0])));

  it("shows one sheet at a time, under Excel's own letters and numbers", async () => {
    serve(workbookBytes({ sheets: [{ name: "Deals", rows: rows("Display") }, { name: "Days", rows: rows("Monday") }] }));
    render(<SidePanel {...props({ target: BOOK })} />);
    expect(await screen.findByRole("cell", { name: "Display" })).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: "B" })).toBeTruthy();
    expect(screen.getByRole("rowheader", { name: "2" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Deals" }).getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Days" }));
    expect(await screen.findByRole("cell", { name: "Monday" })).toBeTruthy();
    expect(screen.queryByRole("cell", { name: "Display" })).toBeNull();
  });

  it("stays on the open sheet when the file changes, or goes to the first when that sheet is gone", async () => {
    const two = (text: string) => workbookBytes({ sheets: [{ name: "Deals", rows: rows("Display") }, { name: "Days", rows: rows(text) }] });
    serve(two("Monday"), two("Tuesday"), workbookBytes({ sheets: [{ name: "Deals", rows: rows("Only") }] }));
    const { rerender } = render(<SidePanel {...props({ target: BOOK })} />);
    fireEvent.click(await screen.findByRole("button", { name: "Days" }));
    await screen.findByRole("cell", { name: "Monday" });
    rerender(<SidePanel {...props({ target: BOOK, fileRevision: "2" })} />);
    await screen.findByRole("cell", { name: "Tuesday" });
    rerender(<SidePanel {...props({ target: BOOK, fileRevision: "3" })} />);
    await screen.findByRole("cell", { name: "Only" });
    expect(screen.queryByTestId("side-panel-sheets")).toBeNull();
  });

  it("says what it leaves out", async () => {
    serve(
      workbookBytes({
        sheets: [
          { name: "Deals", rows: `<row r="1"><c r="A1"><f>SUM(B1:B2)</f></c></row>`, after: `<drawing r:id="d"/>` },
          { name: "Notes", rows: "", state: "hidden" },
        ],
      }),
    );
    render(<SidePanel {...props({ target: BOOK })} />);
    expect(await screen.findByRole("cell", { name: "=SUM(B1:B2)" })).toBeTruthy();
    const note = screen.getByTestId("side-panel-table-size").textContent;
    expect(note).toMatch(/shown as written/);
    expect(note).toMatch(/hidden in the file/);
    expect(note).toMatch(/Charts and pictures/);
    expect(screen.queryByText("Notes")).toBeNull();
  });

  it("offers the download when it cannot be read", async () => {
    serve("not a workbook");
    render(<SidePanel {...props({ target: BOOK })} />);
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByTestId("side-panel-download")).toBeTruthy();
  });

  it("is announced once, also to someone who has seen the first notice", async () => {
    window.localStorage.setItem("fleet.sidePanel.filesNotice", "1");
    serve(workbookBytes({ sheets: [{ name: "Deals", rows: rows("Display") }] }));
    const { unmount } = render(<SidePanel {...props({ target: BOOK })} />);
    expect(screen.getByTestId("side-panel-files-notice").textContent).toMatch(/Excel/);
    fireEvent.click(screen.getByRole("button", { name: "Got it" }));
    unmount();
    render(<SidePanel {...props({ target: BOOK })} />);
    expect(screen.queryByTestId("side-panel-files-notice")).toBeNull();
  });
});
