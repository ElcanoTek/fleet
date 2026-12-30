import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { PatrolsView } from "./PatrolsView";
import { refreshPatrols, resetPatrolCacheForTests, type PatrolBrief } from "@/app/shared/sidebar/targets";
import { useBrowserLocale } from "@/test/browserLocale";

// The Patrols page (docs/SIDEBAR.md): the person's patrols and the ones
// teammates run in chats shared with them, steered and started from one
// place.

const navigate = vi.hoisted(() => vi.fn());
vi.mock("@/app/lib/navigation", async (original) => ({
  ...(await original<typeof import("@/app/lib/navigation")>()),
  navigate,
}));

const api = vi.hoisted(() => ({
  createSchedule: vi.fn(),
  deleteSchedule: vi.fn(),
  listSchedules: vi.fn(),
  runScheduleNow: vi.fn(),
  setScheduleAction: vi.fn(),
  updateSchedule: vi.fn(),
}));
vi.mock("@/app/shared/lib/patrolApi", async (original) => ({
  ...(await original<typeof import("@/app/shared/lib/patrolApi")>()),
  ...api,
}));

const openPatrolWizard = vi.hoisted(() => vi.fn());
const wizard = vi.hoisted(() => ({ open: false }));
vi.mock("@/app/launchpad/patrolWizard", async (original) => ({
  ...(await original<typeof import("@/app/launchpad/patrolWizard")>()),
  usePatrolWizardOpen: () => wizard.open,
  openPatrolWizard,
}));

// The page reads the clock while it renders; every test pins Date.now() to
// NOW (beforeEach), so a countdown here is exact rather than a few seconds
// short on a slow run. Only Date is faked: waitFor's timers stay real.
const NOW = Math.floor(Date.now() / 1000);

const patrol = (over: Partial<PatrolBrief>): PatrolBrief => ({
  id: "pt-1",
  conversation_id: "c-1",
  title: "Deal delivery check",
  conversation_title: "North Peak Deal Updates",
  cron: "0 */2 * * *",
  timezone: "America/Detroit",
  status: "active",
  next_run_at: NOW + 19 * 3600,
  run_count: 44,
  approval_mode: "auto",
  mine: true,
  ...over,
});

const MINE = patrol({});
const PAUSED = patrol({ id: "pt-2", conversation_id: "c-2", title: "Backfill scan", conversation_title: "Basis pacing", status: "paused", next_run_at: undefined });
const THEIRS = patrol({
  id: "pt-3",
  conversation_id: "t-1",
  title: "Hy-Vee deal insights",
  conversation_title: "Raptive Hy-Vee",
  mine: false,
  owner_email: "jeanne@example.com",
  team_visible: true,
});

type Call = { method: string; url: string; body?: unknown };
let calls: Call[] = [];
let list: PatrolBrief[] | "fail" = [];
let detail: Record<string, unknown> = {};
// While set, a patrol's detail read waits for it.
let detailGate: Promise<void> | null = null;
let createChat: () => Response = () => new Response(JSON.stringify({ id: "new-chat" }), { status: 200 });

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW * 1000);
  calls = [];
  detailGate = null;
  list = [MINE, PAUSED, THEIRS];
  detail = {
    "pt-1": {
      patrol: { ...MINE, prompt: "Goal: keep an eye on delivery." },
      runs: [
        { at: NOW - 3600, trigger: "schedule", outcome: "queued", run_number: 44 },
        { at: NOW - 7200, trigger: "manual", outcome: "queued", run_number: 43 },
        { at: NOW - 10800, trigger: "schedule", outcome: "busy", reason: "approval_pending" },
      ],
    },
    "pt-3": { patrol: THEIRS, runs: [{ at: NOW - 3600, trigger: "schedule", outcome: "queued", run_number: 20 }] },
  };
  createChat = () => new Response(JSON.stringify({ id: "new-chat" }), { status: 200 });
  for (const fn of Object.values(api)) fn.mockReset().mockResolvedValue({ schedule: { id: "pt-new" } });
  // A chat's patrols, as GET …/schedules lists them: none.
  api.listSchedules.mockResolvedValue({ schedules: [] });
  navigate.mockClear();
  openPatrolWizard.mockClear();
  wizard.open = false;
  resetPatrolCacheForTests();
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      calls.push({ method, url, body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined });
      const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
      if (url === "/api/patrols") return list === "fail" ? json({}, 500) : json({ patrols: list });
      if (url.startsWith("/api/patrols/")) {
        if (method === "GET" && detailGate) await detailGate;
        const d = detail[decodeURIComponent(url.slice("/api/patrols/".length))];
        return d ? json(d) : json({}, 404);
      }
      if (url === "/api/conversations" && method === "POST") return createChat();
      if (url === "/api/conversations") return json({ conversations: [{ id: "c-9", title: "Existing chat" }, { id: "c-8", title: "Sealed", lockdown: true }] });
      return json({});
    }),
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

function Page({ startAdding = false, canWrite }: { startAdding?: boolean; canWrite?: boolean }) {
  const [adding, setAdding] = useState(startAdding);
  return (
    <>
      <button type="button" data-testid="open-form" onClick={() => setAdding(true)}>
        New patrol
      </button>
      <PatrolsView adding={adding} setAdding={setAdding} canWrite={canWrite} />
    </>
  );
}

const card = (id: string) => document.querySelector<HTMLElement>(`[data-patrol-id="${id}"]`)!;
const expand = (id: string) => fireEvent.click(card(id).querySelector<HTMLElement>("button[aria-expanded]")!);

describe("the Patrols page", () => {
  it("lists my patrols, then the ones shared with me, and counts them", async () => {
    render(<Page />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    expect(screen.getByTestId("patrols-count")).toHaveTextContent("3 patrols");
    expect(screen.getAllByTestId("patrol-card").map((c) => c.getAttribute("data-patrol-id"))).toEqual(["pt-1", "pt-2", "pt-3"]);
    expect(screen.getByText("Shared with you")).toBeInTheDocument();
    // Each row says its rhythm, its run and how much it may do alone, and its chat.
    expect(card("pt-1")).toHaveTextContent("Every 2h · Run #44 · Auto-approve");
    expect(card("pt-1")).toHaveTextContent("North Peak Deal Updates");
    expect(within(card("pt-1")).getByTestId("patrol-next")).toHaveTextContent("in 19h");
    expect(within(card("pt-2")).getByTestId("patrol-next")).toHaveTextContent("paused");
  });

  it("names a clock-time patrol's zone in a line that wraps instead of cutting off", async () => {
    list = [patrol({ cron: "30 7 * * 1-5", timezone: "America/Argentina/Buenos_Aires" })];
    render(<Page />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(1));
    const line = within(card("pt-1")).getByTestId("patrol-meta");
    expect(line).toHaveTextContent("Weekdays 07:30 · America/Argentina/Buenos_Aires · Run #44 · Auto-approve");
    // Cut off, the zone pushed the run count and the approval mode out of
    // sight; the line wraps between its pieces instead.
    expect(line).not.toHaveClass("sm:truncate");
    expect(line.children).toHaveLength(4);
  });

  it("counts down to the next run as the chat's Patrol bar does, not rounded to the hour", async () => {
    // QA #2102: the page said "in 8h" where the bar said "in 7h 53m".
    list = [patrol({ next_run_at: NOW + 7 * 3600 + 53 * 60 + 59 })];
    render(<Page />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(1));
    expect(within(card("pt-1")).getByTestId("patrol-next").textContent).toBe("in 7h 53m");
  });

  it("every row has the same way into its chat, without opening the row", async () => {
    render(<Page />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    // One link per row, the last control on each, mine and a teammate's alike.
    for (const id of ["pt-1", "pt-2", "pt-3"]) {
      const links = within(card(id)).getAllByRole("link");
      expect(links).toHaveLength(1);
      expect(links[0]).toHaveTextContent("Open chat");
      const controls = Array.from(card(id).querySelectorAll("button, a"));
      expect(controls[controls.length - 1]).toBe(links[0]);
    }
    // A real link (so it also opens in a new tab), named for its chat.
    const mine = within(card("pt-1")).getByTestId("patrol-open-chat");
    expect(mine).toHaveAttribute("href", "/chat?c=c-1");
    expect(mine).toHaveAccessibleName("Open chat: North Peak Deal Updates");
    // A teammate's chat shared with the team opens through the team link,
    // which decides between the viewer and the chat.
    expect(within(card("pt-3")).getByTestId("patrol-open-chat")).toHaveAttribute("href", "/chat?team=t-1");
    // The row is not opened by using it.
    fireEvent.click(mine);
    expect(navigate).toHaveBeenLastCalledWith("/chat?c=c-1", expect.anything());
    expect(card("pt-1").querySelector("button[aria-expanded]")).toHaveAttribute("aria-expanded", "false");
    expect(calls.some((c) => c.url === "/api/patrols/pt-1")).toBe(false);
  });

  it("a teammate's Multiplayer chat opens as the chat itself", async () => {
    list = [patrol({ id: "pt-4", conversation_id: "t-2", mine: false, owner_email: "roman@example.com", multiplayer: true, team_visible: true })];
    render(<Page />);
    await waitFor(() => expect(card("pt-4")).toBeTruthy());
    expect(within(card("pt-4")).getByTestId("patrol-open-chat")).toHaveAttribute("href", "/chat?c=t-2");
  });

  it("a teammate's patrol is there to read: its chat, nothing to steer", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-3")).toBeTruthy());
    const theirs = within(card("pt-3"));
    expect(theirs.queryByTestId("patrol-run-now")).toBeNull();
    expect(theirs.queryByTestId("patrol-pause")).toBeNull();
    expect(theirs.getByTestId("patrol-open-chat")).toBeInTheDocument();

    expand("pt-3");
    await waitFor(() => expect(theirs.getByTestId("patrol-runs")).toBeInTheDocument());
    expect(card("pt-3")).toHaveTextContent("jeanne@example.com set this patrol up.");
    expect(theirs.queryByTestId("patrol-prompt")).toBeNull();
    expect(theirs.queryByTestId("patrol-edit")).toBeNull();
    expect(theirs.queryByTestId("patrol-remove")).toBeNull();
    // Opening the row adds no second "Open chat": the one on the row is it.
    expect(theirs.getAllByText("Open chat")).toHaveLength(1);
  });

  it("opening a row loads what each run is asked to do and what recently happened", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expect(calls.some((c) => c.url === "/api/patrols/pt-1")).toBe(false);
    expand("pt-1");
    const mine = within(card("pt-1"));
    await waitFor(() => expect(mine.getByTestId("patrol-prompt")).toHaveTextContent("Goal: keep an eye on delivery."));
    const runs = within(mine.getByTestId("patrol-runs")).getAllByRole("listitem");
    expect(runs).toHaveLength(3);
    expect(runs[0]).toHaveTextContent("Ran on schedule · Run #44");
    expect(runs[1]).toHaveTextContent("Ran when asked (Run now) · Run #43");
    expect(runs[2]).toHaveTextContent("Skipped: an approval was waiting");
    expect(calls.filter((c) => c.url === "/api/patrols/pt-1")).toHaveLength(1);
  });

  it("while the first read of a row's history is out, it says Loading…, never No runs yet", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    const realFetch = globalThis.fetch;
    let release: () => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) =>
        String(input) === "/api/patrols/pt-1"
          ? new Promise<Response>((resolve) => (release = () => void realFetch(input, init).then(resolve)))
          : realFetch(input, init),
      ),
    );
    expand("pt-1");
    const mine = within(card("pt-1"));
    expect(mine.getByText("Loading…")).toBeInTheDocument();
    expect(mine.queryByText("No runs yet.")).toBeNull();
    release();
    await waitFor(() => expect(within(mine.getByTestId("patrol-runs")).getAllByRole("listitem")).toHaveLength(3));
  });

  it("the first read is one request, and the page draws the answer it judged by", async () => {
    // Only the first read succeeds: a second request on mount would have
    // thrown the good answer away and left the page failed or empty.
    let n = 0;
    const realFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        if (String(input) === "/api/patrols" && ++n > 1) return Promise.resolve(new Response("{}", { status: 500 }));
        return realFetch(input, init);
      }),
    );
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expect(card("pt-2")).toBeTruthy();
    expect(n).toBe(1);
  });

  it("a removed patrol is gone even when the list cannot be read back, and the page says the list may be out of date", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    list = "fail";
    const mine = within(card("pt-1"));
    fireEvent.click(await mine.findByRole("button", { name: "Remove patrol" }));
    fireEvent.click(mine.getByRole("button", { name: "Confirm remove" }));
    await waitFor(() => expect(document.querySelector('[data-patrol-id="pt-1"]')).toBeNull());
    expect(await screen.findByTestId("patrols-page-error")).toHaveTextContent("Done, but the list could not be refreshed");
    expect(api.deleteSchedule).toHaveBeenCalledTimes(1);
  });

  it("a read that succeeds on coming back to the page clears the failed state, even with no patrols", async () => {
    list = "fail";
    render(<Page />);
    expect(await screen.findByTestId("patrols-load-failed")).toBeInTheDocument();
    list = [];
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(screen.queryByTestId("patrols-load-failed")).toBeNull());
  });

  it("an open row reads its history again after a skipped slot (next check moves, no run)", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/patrols/pt-1")).toHaveLength(1));
    list = [{ ...MINE, next_run_at: (MINE.next_run_at ?? NOW) + 3600 }, PAUSED, THEIRS];
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/patrols/pt-1")).toHaveLength(2));
  });

  it("an open row reads its history again when the list says the patrol has run", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/patrols/pt-1")).toHaveLength(1));
    list = [{ ...MINE, run_count: (MINE.run_count ?? 0) + 1, last_run_at: NOW }, PAUSED, THEIRS];
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/patrols/pt-1")).toHaveLength(2));
  });

  it("closing the wizard shares the read its host starts, so a launched patrol shows even if a second read would fail", async () => {
    wizard.open = true;
    const view = render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    const launched = patrol({ id: "pt-new", conversation_id: "c-new", title: "Fresh watch" });
    list = [MINE, PAUSED, THEIRS, launched];
    const before = calls.filter((c) => c.url === "/api/patrols").length;
    // The host's close handler reads the patrols again; any read after it fails.
    const read = refreshPatrols();
    list = "fail";
    wizard.open = false;
    view.rerender(<Page />);
    await act(async () => {
      await read;
    });
    await waitFor(() => expect(card("pt-new")).toBeTruthy());
    expect(calls.filter((c) => c.url === "/api/patrols").length - before).toBe(1);
    expect(screen.queryByTestId("patrols-page-error")).toBeNull();
  });

  const modeCalls = () => calls.filter((c) => c.method === "POST" && c.url.endsWith("/auto-approve"));

  // An edit stays open, hidden, while other patrols are open; what changed
  // meanwhile and was left alone in the form is not put back by its save.
  it("an edit kept while another patrol was open sends only what was changed in it", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    const mine = within(card("pt-1"));
    await waitFor(() => expect(mine.getByTestId("patrol-edit")).toBeEnabled());
    fireEvent.click(mine.getByTestId("patrol-edit"));
    const label = () => mine.getByLabelText(/^Label/) as HTMLInputElement;
    await waitFor(() => expect(label()).toBeInTheDocument());
    expand("pt-2");
    await waitFor(() => expect(mine.getByTestId("patrol-editor")).not.toBeVisible());

    // Meanwhile the task and the chat's approval mode change elsewhere.
    list = [{ ...MINE, approval_mode: "manual" }, PAUSED, THEIRS];
    const pt1 = detail["pt-1"] as { patrol: PatrolBrief & { prompt: string } };
    detail["pt-1"] = { ...pt1, patrol: { ...pt1.patrol, approval_mode: "manual", prompt: "Goal: delivery and pacing." } };
    await act(async () => {
      await refreshPatrols();
    });
    expand("pt-1");
    await waitFor(() => expect(mine.getByTestId("patrol-editor")).toBeVisible());
    fireEvent.change(label(), { target: { value: "Delivery watch" } });
    fireEvent.click(mine.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(api.updateSchedule).toHaveBeenCalledTimes(1));
    expect(api.updateSchedule).toHaveBeenCalledWith("c-1", "pt-1", { title: "Delivery watch" });
    expect(modeCalls()).toHaveLength(0);
  });

  it("switching a running patrol's chat to Autonomous asks once more first", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    const mine = within(card("pt-1"));
    fireEvent.click(await mine.findByTestId("patrol-mode-autonomous"));
    // Nothing is sent until the person confirms.
    expect(mine.getByTestId("patrols-autonomous-confirm")).toBeInTheDocument();
    expect(modeCalls()).toHaveLength(0);
    fireEvent.click(mine.getByRole("button", { name: "Keep current" }));
    expect(mine.queryByTestId("patrols-autonomous-confirm")).toBeNull();
    expect(modeCalls()).toHaveLength(0);
    fireEvent.click(mine.getByTestId("patrol-mode-autonomous"));
    fireEvent.click(mine.getByRole("button", { name: "Switch to Autonomous" }));
    await waitFor(() => expect(modeCalls()).toHaveLength(1));
    expect(modeCalls()[0].body).toMatchObject({ approval_mode: "autonomous" });
  });

  it("the arrow keys move through a patrol's modes without sending one; Space or Enter picks", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-2")).toBeTruthy());
    expand("pt-2");
    const mine = within(card("pt-2"));
    const auto = await mine.findByTestId("patrol-mode-auto");
    auto.focus();
    fireEvent.keyDown(auto, { key: "ArrowRight" });
    expect(document.activeElement).toBe(mine.getByTestId("patrol-mode-autonomous"));
    fireEvent.keyDown(document.activeElement!, { key: "ArrowRight" });
    expect(document.activeElement).toBe(mine.getByTestId("patrol-mode-manual"));
    fireEvent.keyDown(document.activeElement!, { key: "End" });
    expect(modeCalls()).toHaveLength(0);
    expect(mine.getByTestId("patrol-mode-auto")).toHaveAttribute("aria-checked", "true");
    // Space or Enter is the button's click.
    fireEvent.click(document.activeElement!);
    await waitFor(() => expect(modeCalls()).toHaveLength(1));
    expect(modeCalls()[0].body).toMatchObject({ approval_mode: "autonomous" });
  });

  it("a paused patrol alone in its chat switches without the extra ask; other modes never ask", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-2")).toBeTruthy());
    expand("pt-2");
    fireEvent.click(await within(card("pt-2")).findByTestId("patrol-mode-autonomous"));
    await waitFor(() => expect(modeCalls()).toHaveLength(1));
    expect(within(card("pt-2")).queryByTestId("patrols-autonomous-confirm")).toBeNull();
  });

  it("a patrol I set up in a teammate's chat shows the chat's approval mode without a control", async () => {
    list = [patrol({ owns_chat: false })];
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    const mine = within(card("pt-1"));
    expect(await mine.findByTestId("patrol-mode-readonly")).toHaveTextContent("Only the chat's owner can change it.");
    expect(mine.queryByTestId("patrol-mode-autonomous")).toBeNull();
    // It is still mine to run, edit and remove.
    expect(mine.getByTestId("patrol-run-now")).toBeInTheDocument();
    await waitFor(() => expect(mine.getByTestId("patrol-edit")).toBeEnabled());
    fireEvent.click(mine.getByTestId("patrol-edit"));
    // The edit form leaves the mode out, so a save cannot half-fail on it.
    await waitFor(() => expect(mine.getByRole("button", { name: /save/i })).toBeInTheDocument());
    expect(mine.queryByText("Approval mode while patrolling")).toBeNull();
  });

  // #2105 QA: the rows take turns being open, so opening another patrol
  // closed this one's editor and threw away what was typed in it.
  it("an edit in progress is still there after another patrol was opened", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    const mine = within(card("pt-1"));
    await waitFor(() => expect(mine.getByTestId("patrol-edit")).toBeEnabled());
    fireEvent.click(mine.getByTestId("patrol-edit"));
    const label = () => mine.getByLabelText(/^Label/) as HTMLInputElement;
    await waitFor(() => expect(label()).toBeInTheDocument());
    fireEvent.change(label(), { target: { value: "Delivery watch" } });

    expand("pt-2");
    await waitFor(() => expect(mine.getByTestId("patrol-editor")).not.toBeVisible());
    expand("pt-1");
    expect(mine.getByTestId("patrol-editor")).toBeVisible();
    expect(label().value).toBe("Delivery watch");

    // A detail read that fails when the row opens again keeps the edit: it
    // does not take the patrol's detail, and the form with it, away.
    const good = detail["pt-1"];
    delete detail["pt-1"];
    expand("pt-2");
    await waitFor(() => expect(mine.getByTestId("patrol-editor")).not.toBeVisible());
    const reads = () => calls.filter((c) => c.url === "/api/patrols/pt-1").length;
    const before = reads();
    expand("pt-1");
    await waitFor(() => expect(reads()).toBe(before + 1));
    await act(async () => {});
    expect(mine.getByTestId("patrol-editor")).toBeVisible();
    expect(label().value).toBe("Delivery watch");
    // The failed answer was in when the editor was looked at: with the edit
    // cancelled, the row says the read failed straight away.
    fireEvent.click(mine.getByRole("button", { name: "Cancel" }));
    expect(mine.getByText(/Couldn't load this patrol's history\./)).toBeInTheDocument();
    detail["pt-1"] = good;

    // Closing the row itself still ends the edit, as it did.
    fireEvent.click(mine.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(mine.getByTestId("patrol-edit")).toBeEnabled());
    fireEvent.click(mine.getByTestId("patrol-edit"));
    await waitFor(() => expect(mine.getByTestId("patrol-editor")).toBeVisible());
    expand("pt-1");
    await waitFor(() => expect(mine.queryByTestId("patrol-editor")).toBeNull());
    expand("pt-1");
    expect(await mine.findByTestId("patrol-edit")).toBeInTheDocument();
    expect(mine.queryByTestId("patrol-editor")).toBeNull();
  });

  it("an edit in progress is still there after a search hid its row, or a read after Run now failed", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    const mine = within(card("pt-1"));
    await waitFor(() => expect(mine.getByTestId("patrol-edit")).toBeEnabled());
    fireEvent.click(mine.getByTestId("patrol-edit"));
    const label = () => mine.getByLabelText(/^Label/) as HTMLInputElement;
    await waitFor(() => expect(label()).toBeInTheDocument());
    fireEvent.change(label(), { target: { value: "Delivery watch" } });

    // A search that leaves the row out hides it; one that brings it back
    // shows the edit as it was.
    const search = screen.getByTestId("patrols-search");
    fireEvent.change(search, { target: { value: "Backfill" } });
    await waitFor(() => expect(card("pt-1")).not.toBeVisible());
    fireEvent.change(search, { target: { value: "zzz" } });
    expect(await screen.findByText("Nothing matches “zzz”.")).toBeInTheDocument();
    fireEvent.change(search, { target: { value: "" } });
    await waitFor(() => expect(card("pt-1")).toBeVisible());
    expect(within(card("pt-1")).getByTestId("patrol-editor")).toBeVisible();
    expect((within(card("pt-1")).getByLabelText(/^Label/) as HTMLInputElement).value).toBe("Delivery watch");

    // Run now reads the patrol again; a read that fails keeps the edit.
    delete detail["pt-1"];
    const reads = () => calls.filter((c) => c.url === "/api/patrols/pt-1").length;
    const before = reads();
    fireEvent.click(within(card("pt-1")).getByTestId("patrol-run-now"));
    await waitFor(() => expect(reads()).toBe(before + 1));
    await waitFor(() => expect(within(card("pt-1")).getByTestId("patrol-run-now")).toBeEnabled());
    expect((within(card("pt-1")).getByLabelText(/^Label/) as HTMLInputElement).value).toBe("Delivery watch");
    // Once the edit ends, the row is as a failed read always left it: no
    // task to edit until it can be read.
    fireEvent.click(within(card("pt-1")).getByRole("button", { name: "Cancel" }));
    expect(within(card("pt-1")).getByTestId("patrol-edit")).toBeDisabled();
  });

  it("a read-only Viewer is offered nothing that changes a patrol", async () => {
    render(<Page startAdding canWrite={false} />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    expect(screen.queryByTestId("patrol-run-now")).toBeNull();
    expect(screen.queryByTestId("patrol-pause")).toBeNull();
    expect(screen.queryByRole("button", { name: "Start patrol" })).toBeNull();
    expand("pt-1");
    const mine = within(card("pt-1"));
    await waitFor(() => expect(mine.getByTestId("patrol-prompt")).toBeInTheDocument());
    expect(mine.queryByTestId("patrol-mode-autonomous")).toBeNull();
    expect(mine.queryByTestId("patrol-edit")).toBeNull();
    expect(mine.queryByTestId("patrol-remove")).toBeNull();
    // Reading stays: the way into the chat.
    expect(mine.getByTestId("patrol-open-chat")).toBeInTheDocument();
  });

  it("says so, with a way to retry, when a patrol's history cannot be read", async () => {
    delete detail["pt-1"];
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    expect(await within(card("pt-1")).findByText(/Couldn't load this patrol's history\./)).toBeInTheDocument();
    // Editing needs the task, which did not load.
    expect(within(card("pt-1")).getByTestId("patrol-edit")).toBeDisabled();
  });

  it("after a failed read, shows no history or task from before while it reads again", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    const row = within(card("pt-1"));
    await waitFor(() => expect(row.getByTestId("patrol-edit")).toBeEnabled());
    expect(row.getByTestId("patrol-runs")).toBeInTheDocument();
    // Run now reads the patrol again, and the read fails.
    const good = detail["pt-1"];
    delete detail["pt-1"];
    fireEvent.click(row.getByTestId("patrol-run-now"));
    expect(await row.findByText(/Couldn't load this patrol's history\./)).toBeInTheDocument();
    expect(row.getByTestId("patrol-edit")).toBeDisabled();
    // Try again, the answer held: loading, and still nothing from before.
    let release = () => {};
    detailGate = new Promise((resolve) => (release = resolve));
    detail["pt-1"] = good;
    fireEvent.click(row.getByRole("button", { name: "Try again" }));
    expect(await row.findByText("Loading…")).toBeInTheDocument();
    expect(row.queryByTestId("patrol-runs")).toBeNull();
    expect(row.getByTestId("patrol-edit")).toBeDisabled();
    release();
    await waitFor(() => expect(row.getByTestId("patrol-edit")).toBeEnabled());
    expect(row.getByTestId("patrol-runs")).toBeInTheDocument();
  });

  it("Run now and Pause go to the patrol's own chat, then the list is read again", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    const reads = () => calls.filter((c) => c.url === "/api/patrols").length;
    const before = reads();
    fireEvent.click(within(card("pt-1")).getByTestId("patrol-run-now"));
    await waitFor(() => expect(api.runScheduleNow).toHaveBeenCalledWith("c-1", "pt-1"));
    await waitFor(() => expect(reads()).toBeGreaterThan(before));

    fireEvent.click(within(card("pt-1")).getByTestId("patrol-pause"));
    await waitFor(() => expect(api.setScheduleAction).toHaveBeenCalledWith("c-1", "pt-1", "pause"));
    fireEvent.click(within(card("pt-2")).getByTestId("patrol-pause"));
    await waitFor(() => expect(api.setScheduleAction).toHaveBeenCalledWith("c-2", "pt-2", "resume"));
  });

  it("a refused action is said on the page", async () => {
    api.runScheduleNow.mockRejectedValueOnce(new Error("The chat is busy."));
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    fireEvent.click(within(card("pt-1")).getByTestId("patrol-run-now"));
    expect(await screen.findByTestId("patrols-page-error")).toHaveTextContent("The chat is busy.");
  });

  it("removing a patrol takes a second click", async () => {
    render(<Page />);
    await waitFor(() => expect(card("pt-1")).toBeTruthy());
    expand("pt-1");
    const remove = await within(card("pt-1")).findByTestId("patrol-remove");
    fireEvent.click(remove);
    expect(api.deleteSchedule).not.toHaveBeenCalled();
    expect(remove).toHaveTextContent("Confirm remove");
    fireEvent.click(remove);
    await waitFor(() => expect(api.deleteSchedule).toHaveBeenCalledWith("c-1", "pt-1"));
  });

  it("search finds a patrol by its name, its chat, or whose it is", async () => {
    render(<Page />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    const search = screen.getByTestId("patrols-search");
    fireEvent.change(search, { target: { value: "basis" } });
    expect(screen.getAllByTestId("patrol-card").map((c) => c.getAttribute("data-patrol-id"))).toEqual(["pt-2"]);
    expect(screen.getByTestId("patrols-count")).toHaveTextContent("1 of 3");
    fireEvent.change(search, { target: { value: "jeanne" } });
    expect(screen.getAllByTestId("patrol-card").map((c) => c.getAttribute("data-patrol-id"))).toEqual(["pt-3"]);
  });

  it("with none yet, the guided setup is the way in and the plain form is a click away", async () => {
    list = [];
    render(<Page />);
    const empty = await screen.findByTestId("patrols-empty");
    expect(empty).toHaveTextContent("Set up your first patrol");
    // No time is promised for it: connecting a tool alone can take longer
    // than the "about two minutes" this used to say.
    expect(empty).toHaveTextContent("The guided setup walks you through each step.");
    expect(empty.textContent).not.toMatch(/minute/i);
    fireEvent.click(screen.getByTestId("patrols-first"));
    expect(openPatrolWizard).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByTestId("patrols-write"));
    expect(screen.queryByTestId("patrols-empty")).toBeNull();
    expect(screen.getByRole("button", { name: "Start patrol" })).toBeInTheDocument();
  });

  it("keeps a first patrol being written when a shared one appears beside it, or a read fails", async () => {
    list = [];
    render(<Page />);
    fireEvent.click(await screen.findByTestId("patrols-write"));
    const task = () => screen.getByRole("textbox", { name: "What to check & do each run" }) as HTMLTextAreaElement;
    fireEvent.change(task(), { target: { value: "Check the pacing of every open deal." } });
    list = "fail";
    fireEvent.focus(window);
    expect(await screen.findByTestId("patrols-load-failed")).toBeTruthy();
    expect(task().value).toBe("Check the pacing of every open deal.");
    list = [THEIRS];
    fireEvent.focus(window);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(1));
    expect(task().value).toBe("Check the pacing of every open deal.");
  });

  it("opens a new patrol asked for while the first read is out once that read answers", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const inner = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        if (String(input) === "/api/patrols") await gate;
        return inner(input, init);
      }),
    );
    list = [MINE];
    render(<Page startAdding />);
    expect(await screen.findByText("Loading…")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "New patrol" })).toBeNull();
    release();
    expect(await screen.findByRole("heading", { name: "New patrol" })).toBeTruthy();
  });

  it("opens a new patrol at once beside patrols already known while the page's own read is out", async () => {
    list = [MINE];
    await refreshPatrols();
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const inner = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        if (String(input) === "/api/patrols") await gate;
        return inner(input, init);
      }),
    );
    render(<Page startAdding />);
    expect(await screen.findByRole("heading", { name: "New patrol" })).toBeTruthy();
    expect(screen.getAllByTestId("patrol-card")).toHaveLength(1);
    release();
  });

  it("its forms are headed one level under the page's title, with no level skipped", async () => {
    // The page's title is its h1 (PageTopBar); the same form in the chat's
    // Patrols & timers dialog sits under that dialog's h2 and keeps its h3.
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    expect(screen.getByRole("heading", { name: "New patrol" })).toHaveProperty("tagName", "H2");
    expand("pt-1");
    fireEvent.click(await within(card("pt-1")).findByTestId("patrol-edit"));
    expect(await screen.findByRole("heading", { name: "Edit patrol" })).toHaveProperty("tagName", "H2");
  });

  it('"could not load" is never shown as "you have none"', async () => {
    list = "fail";
    render(<Page />);
    expect(await screen.findByTestId("patrols-load-failed")).toHaveTextContent("Couldn’t load your patrols.");
    expect(screen.queryByTestId("patrols-empty")).toBeNull();
    list = [MINE];
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(1));
  });
});

describe("starting a patrol from the page", () => {
  const fillAndStart = async () => {
    const form = screen.getByRole("button", { name: "Start patrol" }).closest("form") as HTMLElement;
    const task = within(form).getAllByRole("textbox")[0];
    fireEvent.change(task, { target: { value: "Check delivery and flag anything under 90%." } });
    await waitFor(() => expect(within(form).getByRole("button", { name: "Start patrol" })).toBeEnabled());
    fireEvent.click(within(form).getByRole("button", { name: "Start patrol" }));
  };

  it("in a new chat: makes the chat, then arms the patrol in it", async () => {
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    await fillAndStart();
    await waitFor(() => expect(api.createSchedule).toHaveBeenCalledTimes(1));
    const made = calls.find((c) => c.method === "POST" && c.url === "/api/conversations");
    // No label typed: the placeholder name only stands in until the first
    // run names the chat.
    expect(made?.body).toMatchObject({ title: "Recurring Patrol" });
    expect(made?.body).not.toHaveProperty("keep_title");
    const [conversationId, body] = api.createSchedule.mock.calls[0];
    expect(conversationId).toBe("new-chat");
    expect(body).toMatchObject({ prompt: "Check delivery and flag anything under 90%.", approval_mode: "auto", auto_approve: true });
    // Added, never changing in place a patrol set in the new chat from
    // another tab in the meantime.
    expect(body.allow_multiple).toBe(true);
    // The form closes and the list is read again.
    await waitFor(() => expect(screen.queryByRole("button", { name: "Start patrol" })).toBeNull());
  });

  it("in a new chat: a typed label is the chat's name, kept past the first run", async () => {
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    const form = screen.getByRole("button", { name: "Start patrol" }).closest("form") as HTMLElement;
    fireEvent.change(within(form).getByPlaceholderText("Recurring Patrol"), { target: { value: "Delivery watch" } });
    await fillAndStart();
    await waitFor(() => expect(api.createSchedule).toHaveBeenCalledTimes(1));
    const made = calls.find((c) => c.method === "POST" && c.url === "/api/conversations");
    expect(made?.body).toMatchObject({ title: "Delivery watch", keep_title: true });
  });

  // The page makes the chat before it arms the patrol, so a schedule the
  // server would refuse is held at the form, with the reason beside Start.
  it("a custom schedule the server would refuse holds Start, and no chat is made", async () => {
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    const form = screen.getByRole("button", { name: "Start patrol" }).closest("form") as HTMLElement;
    fireEvent.change(within(form).getAllByRole("textbox")[0], { target: { value: "Check delivery." } });
    fireEvent.click(within(form).getByRole("radio", { name: "Custom" }));
    fireEvent.click(within(form).getByText("Advanced cron"));
    fireEvent.change(within(form).getByTestId("patrol-popover-schedule-raw-cron"), { target: { value: "*/2 * * * *" } });
    const start = within(form).getByRole("button", { name: "Start patrol" });
    expect(start).toBeDisabled();
    // Said once, under the schedule, and that line describes Start.
    const problem = within(form).getByTestId("patrol-popover-schedule-problem");
    expect(problem).toHaveTextContent("A patrol can run at most once every 5 minutes, and this schedule runs more often.");
    expect(within(form).getAllByText(/at most once every 5 minutes/)).toHaveLength(1);
    expect(start.getAttribute("aria-describedby")).toBe(problem.id);
    fireEvent.submit(form);
    await new Promise((r) => setTimeout(r, 0));
    expect(calls.some((c) => c.method === "POST" && c.url === "/api/conversations")).toBe(false);
    expect(api.createSchedule).not.toHaveBeenCalled();

    fireEvent.change(within(form).getByTestId("patrol-popover-schedule-raw-cron"), { target: { value: "*/10 * * * *" } });
    expect(start).toBeEnabled();
    expect(within(form).getByTestId("patrol-form-summary")).toHaveTextContent("Every 10m");
  });

  it("a chat made for a patrol that could not be armed is taken back out", async () => {
    api.createSchedule.mockRejectedValueOnce(new Error("Schedules are full."));
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    await fillAndStart();
    expect(await screen.findByTestId("patrols-page-error")).toHaveTextContent("Schedules are full.");
    expect(calls.some((c) => c.method === "DELETE" && c.url === "/api/conversations/new-chat")).toBe(true);
    // The form stays, with what was typed, for another try.
    expect(screen.getByRole("button", { name: "Start patrol" })).toBeInTheDocument();
  });

  it("a refused patrol armed nothing, so the chat is taken out without looking for one", async () => {
    const { PatrolApiError } = await import("@/app/shared/lib/patrolApi");
    api.createSchedule.mockRejectedValueOnce(new PatrolApiError("invalid chat schedule: over the cap", 400));
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    await fillAndStart();
    await screen.findByTestId("patrols-page-error");
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url === "/api/conversations/new-chat")).toBe(true));
    expect(api.listSchedules).not.toHaveBeenCalled();
    expect(api.setScheduleAction).not.toHaveBeenCalled();
  });

  // The server may arm the patrol and the answer still never arrive: where
  // chats are soft-deleted, deleting the chat alone would leave it armed.
  it("a patrol armed although its answer was lost is cancelled before the chat is taken out", async () => {
    api.createSchedule.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    api.listSchedules.mockResolvedValueOnce({ schedules: [{ id: "pt-lost", kind: "patrol", status: "active" }] });
    const order: string[] = [];
    api.setScheduleAction.mockImplementation(async (...args: unknown[]) => {
      order.push(`cancel ${args.join(" ")}${calls.some((c) => c.method === "DELETE") ? " after the delete" : ""}`);
      return {};
    });
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    await fillAndStart();
    await screen.findByTestId("patrols-page-error");
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url === "/api/conversations/new-chat")).toBe(true));
    expect(api.listSchedules).toHaveBeenCalledWith("new-chat");
    expect(order).toEqual(["cancel new-chat pt-lost cancel"]);
  });

  it("a server error on the arm request may have armed the patrol, so it is cancelled before the chat is taken out", async () => {
    const { PatrolApiError } = await import("@/app/shared/lib/patrolApi");
    api.createSchedule.mockRejectedValueOnce(new PatrolApiError("internal error", 500));
    api.listSchedules.mockResolvedValueOnce({ schedules: [{ id: "pt-5xx", kind: "patrol", status: "active" }] });
    api.setScheduleAction.mockResolvedValue({});
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    await fillAndStart();
    expect(await screen.findByTestId("patrols-page-error")).toHaveTextContent("internal error");
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url === "/api/conversations/new-chat")).toBe(true));
    expect(api.setScheduleAction).toHaveBeenCalledWith("new-chat", "pt-5xx", "cancel");
  });

  // Where chats are soft-deleted, deleting the chat would leave a patrol in it
  // armed, out of sight: so the chat stays, and the person is told.
  it.each([
    ["its patrols cannot be read", () => api.listSchedules.mockRejectedValueOnce(new Error("Failed to fetch"))],
    [
      "its patrol cannot be cancelled",
      () => {
        api.listSchedules.mockResolvedValueOnce({ schedules: [{ id: "pt-lost", kind: "patrol", status: "active" }] });
        api.setScheduleAction.mockRejectedValueOnce(new Error("Failed to fetch"));
      },
    ],
  ] as const)("keeps the chat, and says which and why, when %s", async (_, arrange) => {
    api.createSchedule.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    arrange();
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    await fillAndStart();
    expect(await screen.findByTestId("patrols-page-error")).toHaveTextContent(
      "The patrol may have been armed in “Recurring Patrol”, but that couldn’t be checked or undone, so the chat was kept. Open it from your Chat list and look in Patrols & timers (More options → Patrol & schedule) to keep or remove it.",
    );
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    // The form stays for another try.
    expect(screen.getByRole("button", { name: "Start patrol" })).toBeInTheDocument();
  });

  it("in an existing chat: adds a patrol beside the ones already there, and a sealed chat is not offered", async () => {
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    fireEvent.click(screen.getByRole("button", { name: "An existing chat" }));
    const picker = await screen.findByTestId("patrols-new-chat");
    await waitFor(() => expect(within(picker).getByRole("option", { name: "Existing chat" })).toBeInTheDocument());
    expect(within(picker).queryByRole("option", { name: "Sealed" })).toBeNull();
    fireEvent.change(picker, { target: { value: "c-9" } });
    await fillAndStart();
    await waitFor(() => expect(api.createSchedule).toHaveBeenCalledTimes(1));
    expect(api.createSchedule.mock.calls[0][0]).toBe("c-9");
    expect(api.createSchedule.mock.calls[0][1].allow_multiple).toBe(true);
    expect(calls.some((c) => c.method === "POST" && c.url === "/api/conversations")).toBe(false);
  });

  it("a chat list that failed to load is offered again once a retry succeeds", async () => {
    let failChats = true;
    const base = globalThis.fetch as unknown as (input: string, init?: RequestInit) => Promise<Response>;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        if (String(input) === "/api/conversations" && (init?.method ?? "GET") === "GET" && failChats) {
          return new Response("{}", { status: 500 });
        }
        return base(input, init);
      }),
    );
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    fireEvent.click(screen.getByRole("button", { name: "An existing chat" }));
    expect(await screen.findByText("Couldn't load your chats.")).toBeInTheDocument();
    failChats = false;
    fireEvent.click(screen.getByRole("button", { name: "A new chat" }));
    fireEvent.click(screen.getByRole("button", { name: "An existing chat" }));
    const picker = await screen.findByTestId("patrols-new-chat");
    await waitFor(() => expect(within(picker).getByRole("option", { name: "Existing chat" })).toBeInTheDocument());
    expect(screen.queryByText("Couldn't load your chats.")).toBeNull();
  });

  it("the guided setup is one click from the form", async () => {
    render(<Page startAdding />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
    fireEvent.click(screen.getByTestId("patrols-guided"));
    expect(openPatrolWizard).toHaveBeenCalledTimes(1);
  });
});

// QA #2102 follow-up: the next run's full date and time, on hover over the
// countdown, was written in the browser's language, not the page's.
describe("the next run's date on hover, in each interface language", () => {
  for (const lang of ["en", "es", "pt"] as const) {
    it(`${lang}, in a German browser`, async () => {
      useBrowserLocale("de-DE");
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { PatrolsView: Localized } = await import("./PatrolsView");
        render(<Localized adding={false} setAdding={() => {}} />);
        await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(3));
        const at = new Date(MINE.next_run_at! * 1000);
        const title = within(card("pt-1")).getByTestId("patrol-next").getAttribute("title");
        expect(title).toBe(at.toLocaleString(lang));
        expect(title).not.toBe(at.toLocaleString("de-DE"));
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});

describe("how a patrol is doing (docs/PATROL-ALERTS.md)", () => {
  const dotTone = (id: string) => within(card(id)).getByTestId("patrol-dot").getAttribute("data-tone");
  const health = (id: string) => within(card(id)).queryByTestId("patrol-health");
  const shown = async () => {
    render(<Page />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card").length).toBeGreaterThan(0));
  };

  it("is green only after a run that went well, and neutral before the first result", async () => {
    list = [MINE, patrol({ id: "pt-ok", last_result: "succeeded" }), PAUSED];
    await shown();
    expect(dotTone("pt-1")).toBe("none");
    expect(dotTone("pt-ok")).toBe("ok");
    expect(dotTone("pt-2")).toBe("paused");
    for (const id of ["pt-1", "pt-ok", "pt-2"]) expect(health(id)).toBeNull();
  });

  it("is red with the reason after a failed run, and red when fleet paused it", async () => {
    list = [
      patrol({ last_result: "failed", last_cause: "model_unavailable" }),
      patrol({ id: "pt-2", status: "paused", last_result: "failed", last_cause: "time_limit", pause_reason: "failures", pause_cause: "time_limit" }),
    ];
    await shown();
    expect(dotTone("pt-1")).toBe("bad");
    expect(health("pt-1")).toHaveTextContent("The last run failed. The AI model did not answer.");
    expect(dotTone("pt-2")).toBe("bad");
    expect(health("pt-2")).toHaveTextContent("Paused because its runs kept failing. The run reached its time limit.");
  });

  it("a person's own pause stays a ring though the last run failed", async () => {
    list = [patrol({ status: "paused", last_result: "failed", last_cause: "internal" })];
    await shown();
    expect(dotTone("pt-1")).toBe("paused");
  });

  it("is amber when a connector needs signing in, with the way there for its person only", async () => {
    const problem = { last_result: "problem", last_cause: "connector_sign_in" };
    list = [patrol({ ...problem, last_detail: "Google Ads" }), { ...THEIRS, ...problem }];
    await shown();
    expect(dotTone("pt-1")).toBe("warn");
    expect(health("pt-1")).toHaveTextContent("The last run finished with a problem. Needs signing in again: Google Ads");
    expect(within(health("pt-1")!).getByRole("link", { name: "Sign in again" })).toHaveAttribute("href", "/settings/connections");
    expect(health("pt-3")).toHaveTextContent("A connector needs signing in again.");
    expect(within(health("pt-3")!).queryByRole("link")).toBeNull();
  });

  it("the run history says how each run ended, and a run without a result says only that it ran", async () => {
    const run = (n: number, over: object) => ({ at: NOW - n * 3600, trigger: "schedule", outcome: "queued", run_number: 50 - n, ...over });
    detail["pt-1"] = {
      patrol: MINE,
      runs: [
        run(1, { result: "failed", cause: "credits_exhausted" }),
        run(2, { result: "stopped" }),
        run(3, { result: "interrupted" }),
        run(4, { result: "succeeded" }),
        run(5, {}),
      ],
    };
    await shown();
    expand("pt-1");
    const runs = await within(card("pt-1")).findByTestId("patrol-runs");
    const rows = [...runs.querySelectorAll("li")];
    expect(rows.map((r) => r.lastElementChild!.textContent)).toEqual([
      "Ran on schedule · Run #49 · Failed: The AI provider account is out of credits.",
      "Ran on schedule · Run #48 · Stopped by a person",
      "Ran on schedule · Run #47 · Cut off by a restart",
      "Ran on schedule · Run #46",
      "Ran on schedule · Run #45",
    ]);
    const green = rows.map((r) => r.firstElementChild!.className.includes("--color-state-ok"));
    expect(green).toEqual([false, false, false, true, false]);
  });

  // Neither moves the run count, the last run's time, the status or the next run.
  it.each([
    ["failed", { run_pending: true, last_result: "failed", last_result_at: NOW }, { result: "failed", cause: "credits_exhausted" }, "Failed: The AI provider account is out of credits."],
    ["was stopped", { run_pending: false }, { result: "stopped" }, "Stopped by a person"],
  ] as const)("an open run history follows a run that %s", async (_, ended, result, text) => {
    const run = { at: NOW - 60, trigger: "schedule", outcome: "queued", run_number: 44 };
    list = [patrol({ run_pending: true })];
    detail["pt-1"] = { patrol: MINE, runs: [{ ...run, result: "running" }] };
    render(<Page />);
    await waitFor(() => expect(screen.getAllByTestId("patrol-card")).toHaveLength(1));
    expand("pt-1");
    expect(await within(card("pt-1")).findByTestId("patrol-runs")).toHaveTextContent("Still running");

    list = [patrol(ended)];
    detail["pt-1"] = { patrol: MINE, runs: [{ ...run, ...result }] };
    await act(async () => {
      await refreshPatrols();
    });
    await waitFor(() => expect(within(card("pt-1")).getByTestId("patrol-runs")).toHaveTextContent(text));
    expect(within(card("pt-1")).getByTestId("patrol-runs")).not.toHaveTextContent("Still running");
  });

  it("tells the server that what went wrong was seen, for the person's own patrols only", async () => {
    list = [patrol({ last_result: "failed", alert_unseen: true }), patrol({ id: "pt-2" }), THEIRS];
    await shown();
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/patrols/seen")).toHaveLength(1));
    expect(calls.find((c) => c.url === "/api/patrols/seen")).toMatchObject({ method: "POST", body: { ids: ["pt-1"] } });
  });
});
