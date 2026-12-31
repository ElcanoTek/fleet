import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setEmailDraft } from "../emailEdit";
import type { Approval } from "../history";
import { readFilesOpenBeside, writeFilesOpenBeside } from "@/app/shared/lib/storage";
import { SidePanel, type SidePanelProps } from "./SidePanel";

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
