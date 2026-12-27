import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";

const navigateMock = vi.fn();
vi.mock("@/app/lib/navigation", () => ({ navigate: (href: string) => navigateMock(href) }));
// Whether the last press was a finger's (a phone), for the focus moves that
// would open the on-screen keyboard.
const input = vi.hoisted(() => ({ touch: false }));
vi.mock("@/app/chat/ui/toolsPicker", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/app/chat/ui/toolsPicker")>()),
  openedByTouch: () => input.touch,
}));

import { activeMemories, LAUNCHPAD_LAUNCHED_ITEM, PatrolLaunchpad, progressItem, recoveryItem, withMemory } from "./PatrolLaunchpad";
import { invalidateMe } from "@/app/shared/lib/account";
import { translate } from "@/app/lib/i18n";
import es from "@/app/lib/i18n/es.json";
import pt from "@/app/lib/i18n/pt.json";
import { jsonResponse, textResponse } from "@/test/fetch";

// The Patrol Launchpad end to end against a stubbed API
// (docs/PATROL-LAUNCHPAD.md): it walks every step, saves a non-negotiable
// as a pinned memory, launches through the same endpoints "Start patrol"
// uses — in order, with the picked connectors and autonomy — and opens the
// patrol chat. "Draft it with AI" replaces the template draft, and a failed
// draft keeps it.

type Call = { url: string; method: string; body?: unknown };

type Opts = {
  userPersonasNull?: boolean;
  memoriesRefreshHang?: boolean;
  alwaysOnLater?: boolean;
  memoriesFail?: boolean;
  hangDraft?: boolean;
  // "fail": the model failed (502); "busy": another draft is being written
  // (429, with the server's reason); "drop": no answer at all.
  draft?: "ok" | "fail" | "busy" | "drop" | "garbled";
  catalog?: "ok" | "fail";
  // How many catalog reads fail before they work.
  catalogFailures?: number;
  // The catalog's servers, instead of the default three.
  servers?: unknown[];
  // Results of the catalog reads after the first one (focus refreshes, the
  // launch-time re-read); beyond the list, reads succeed.
  catalogLater?: ("ok" | "fail")[];
  pin?: "ok" | "fail";
  // "drop": the request never gets an answer (a lost connection).
  runNow?: "ok" | "fail" | "drop";
  // How many times DELETE of the half-created chat fails before it works.
  deleteFailures?: number;
  tools?: "ok" | "fail";
  memories?: unknown[];
  hangConversation?: boolean;
  // How many creates commit on the server but lose their reply.
  createRepliesLost?: number;
  // The memory save commits but its reply is lost.
  memoryReplyLost?: boolean;
  role?: string;
  autonomousAccepted?: boolean;
  // Holds the memory POST until this resolves.
  memoryPostGate?: Promise<void>;
  // The chat a rollback reads before it removes anything
  // (GET /api/conversations/conv-9?limit=1): its messages and name; and its
  // live patrols and timers (GET /api/conversations/conv-9/schedules).
  chatHistory?: unknown[];
  chatTitle?: string;
  chatSchedules?: unknown[];
  // How many of those reads fail before one works.
  chatReadFailures?: number;
  // How many reads of the chat's schedules fail before one works.
  scheduleReadFailures?: number;
  // Holds that read until this resolves.
  chatReadGate?: Promise<void>;
  // The chat is already gone: that read answers 404.
  chatGone?: boolean;
  // Holds the schedule cancel (PATCH …/schedules/s-1) until this resolves.
  cancelGate?: Promise<void>;
  // The server refuses to arm the patrol with this 400 body.
  scheduleRefusal?: string;
  // The server arms the patrol with this status, then answers it.
  scheduleStatus?: number;
  // The server arms the patrol, but its reply never arrives.
  scheduleReplyLost?: boolean;
  // The request to arm the patrol never gets an answer.
  hangSchedule?: boolean;
};

function mockApi(opts: Opts = {}) {
  const calls: Call[] = [];
  let memoryGets = 0;
  let catalogGets = 0;
  const keyed = new Map<string, string>();
  const savedMemories: { id: string; content: string }[] = [];
  const fn = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const json = (body: unknown) => (jsonResponse(body));
    if (url === "/api/mcp-servers") {
      if (opts.alwaysOnLater && catalogGets > 0) {
        return json({
          servers: [
            { name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true },
            { name: "dealdesk", display_name: "Deal Desk", description: "PMP deal management", enabled: false },
            { name: "files", display_name: "Workspace files", description: "Shared reports", always_on: true, enabled: true },
          ],
        });
      }
      const n = catalogGets++;
      if (n > 0 && opts.catalogLater?.[n - 1] === "fail") {
        return textResponse("down", 500);
      }
      if (opts.catalog === "fail") return textResponse("down", 500);
      if ((opts.catalogFailures ?? 0) > 0) {
        opts.catalogFailures = (opts.catalogFailures ?? 0) - 1;
        return textResponse("down", 500);
      }
      if (opts.servers) return json({ servers: opts.servers });
      return json({
        servers: [
          { name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true },
          { name: "dealdesk", display_name: "Deal Desk", description: "PMP deal management", enabled: false },
          { name: "trade", display_name: "Trade Desk", description: "DSP", status: "needs_setup" },
        ],
      });
    }
    if (url === "/api/memories" && method === "GET" && opts.memoriesRefreshHang && memoryGets++ > 0) {
      return new Promise(() => {});
    }
    if (url === "/api/memories" && method === "GET" && opts.memoriesFail) {
      return textResponse("", 500);
    }
    if (url === "/api/memories" && method === "GET") return json({ memories: [...(opts.memories ?? []), ...savedMemories] });
    if (url === "/api/memories/m1" && method === "PATCH" && opts.pin === "fail") {
      return textResponse("", 500);
    }
    if (url === "/api/memories" && method === "POST" && opts.memoryReplyLost) {
      opts.memoryReplyLost = false;
      savedMemories.push({ id: "m1", content: (JSON.parse(String(init?.body)) as { content: string }).content });
      throw new TypeError("Failed to fetch");
    }
    if (url === "/api/memories" && method === "POST") {
      if (opts.memoryPostGate) await opts.memoryPostGate;
      return json({ id: "m1", content: "x" });
    }
    if (url === "/api/me") {
      return json({
        email: "e2e@example.com",
        role: opts.role ?? "member",
        autonomous_accepted: opts.autonomousAccepted === true,
      });
    }
    if (url === "/api/chat/autonomous-accept" && method === "POST") {
      opts.autonomousAccepted = true;
      return json({ autonomous_accepted: true, autonomous_policy_version: 1 });
    }
    if (url === "/api/personas") {
      return json({ personas: ["assistant", "trader"], default: "assistant", user_personas: opts.userPersonasNull ? null : [] });
    }
    if (url === "/api/patrol-draft" && opts.hangDraft) return new Promise(() => {});
    if (url === "/api/patrol-draft") {
      if (opts.draft === "fail") return textResponse("the assistant could not draft this patrol; try again or edit the draft yourself", 502);
      if (opts.draft === "busy") return textResponse("a draft is already being written; wait for it to finish", 429);
      if (opts.draft === "drop") throw new TypeError("Failed to fetch");
      if (opts.draft === "garbled") return textResponse("<html>not a draft</html>");
      return json({ title: "Deal & inbox sweep", prompt: "**Mission**\nAI-written.", summary: "Every morning I check." });
    }
    if (url === "/api/conversations" && method === "POST") {
      if (opts.hangConversation) return new Promise(() => {});
      // Like the server: a create keyed with a client_request_id it has seen
      // answers with that chat instead of making another.
      const key = (JSON.parse(String(init?.body)) as { client_request_id?: string }).client_request_id ?? "";
      if (key && !keyed.has(key)) keyed.set(key, "conv-9");
      if ((opts.createRepliesLost ?? 0) > 0) {
        opts.createRepliesLost = (opts.createRepliesLost ?? 0) - 1;
        throw new TypeError("Failed to fetch");
      }
      return json({ id: "conv-9" });
    }
    if (url.endsWith("/mcp-servers") && method === "POST" && opts.tools === "fail") {
      return textResponse("tools down", 500);
    }
    if (url.endsWith("/run-now") && opts.runNow === "drop") throw new TypeError("Failed to fetch");
    if (url === "/api/conversations/conv-9" && method === "DELETE" && (opts.deleteFailures ?? 0) > 0) {
      opts.deleteFailures = (opts.deleteFailures ?? 0) - 1;
      return textResponse("", 500);
    }
    if (url.endsWith("/run-now") && opts.runNow === "fail") {
      return textResponse("queue full", 429);
    }
    if (url.endsWith("/schedules") && method === "POST" && opts.scheduleRefusal) {
      return textResponse(opts.scheduleRefusal, 400);
    }
    if (url.endsWith("/schedules") && method === "POST" && opts.hangSchedule) return new Promise(() => {});
    if (url.endsWith("/schedules") && method === "POST" && opts.scheduleReplyLost) throw new TypeError("Failed to fetch");
    if (url.endsWith("/schedules") && method === "POST" && opts.scheduleStatus) return textResponse("", opts.scheduleStatus);
    if (url.endsWith("/schedules") && method === "POST") return json({ schedule: { id: "s-1" } });
    if (url === "/api/conversations/conv-9/schedules" && method === "GET") {
      if ((opts.scheduleReadFailures ?? 0) > 0) {
        opts.scheduleReadFailures = (opts.scheduleReadFailures ?? 0) - 1;
        return textResponse("", 500);
      }
      return json({ schedules: opts.chatSchedules ?? [] });
    }
    if (url === "/api/conversations/conv-9/schedules/s-1" && method === "PATCH" && opts.cancelGate) {
      await opts.cancelGate;
    }
    if (url.startsWith("/api/conversations/conv-9?") && method === "GET") {
      if (opts.chatReadGate) await opts.chatReadGate;
      if (opts.chatGone) return textResponse("", 404);
      if ((opts.chatReadFailures ?? 0) > 0) {
        opts.chatReadFailures = (opts.chatReadFailures ?? 0) - 1;
        return textResponse("", 500);
      }
      return json({
        conversation: { id: "conv-9", title: opts.chatTitle ?? "Deals & inbox patrol" },
        history: opts.chatHistory ?? [],
        schedules: opts.chatSchedules ?? [],
      });
    }
    return json({});
  });
  vi.stubGlobal("fetch", fn);
  return calls;
}

const next = () => fireEvent.click(screen.getByTestId("launchpad-next"));

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  invalidateMe();
});

afterEach(() => {
  cleanup();
  navigateMock.mockReset();
  input.touch = false;
});

async function walkToLaunch(calls: Call[], onClose: () => void = () => {}) {
  render(<PatrolLaunchpad onClose={onClose} />);
  void calls;
  // The preamble: the expanding-mind ladder and the trust path.
  expect(screen.getByTestId("launchpad-mind").querySelectorAll("li")).toHaveLength(4);
  expect(screen.getByTestId("launchpad-trust-path").textContent).toContain("Suggest & ask");
  // Each rung renders its own Expanding Brain meme panel image (no text tags like "Small brain" or "Galaxy brain").
  const arts = screen.getAllByTestId("launchpad-mind-art");
  expect(arts.map((img) => img.tagName)).toEqual(["IMG", "IMG", "IMG", "IMG"]);
  expect(arts.map((img) => img.getAttribute("data-level"))).toEqual(["1", "2", "3", "4"]);
  expect(new Set(arts.map((img) => img.getAttribute("src"))).size).toBe(4);
  expect(screen.queryByText(/Small brain|Bigger brain|Glowing brain|Galaxy brain/i)).toBeNull();
  expect(screen.queryByText(/Ethan Mollick|capability overhang/i)).toBeNull();
  next();
  await screen.findByTestId("launchpad-readiness");
  await waitFor(() => expect(screen.getByTestId("launchpad-readiness").textContent).not.toMatch(/Checking tools/));
  next();

  // Tools: Gmail is pre-ticked (on by default), Deal Desk is ticked by hand,
  // and the connector that needs setup links to its setup page.
  if (screen.queryByTestId("launchpad-tool-gmail")) {
    const gmail = screen.getByTestId("launchpad-tool-gmail") as HTMLInputElement;
    expect(gmail.checked).toBe(true);
    fireEvent.click(screen.getByTestId("launchpad-tool-dealdesk"));
    expect(screen.getByRole("link", { name: /Set up/ }).getAttribute("href")).toBe(
      "/settings/connections?connector=trade",
    );
  }
  next();

  // Ground rules: a persona, and a non-negotiable saved as a pinned memory.
  fireEvent.change(screen.getByTestId("launchpad-persona"), { target: { value: "trader" } });
  fireEvent.change(screen.getByTestId("launchpad-memory-input"), {
    target: { value: "Never pause a campaign without asking me" },
  });
  fireEvent.click(screen.getByTestId("launchpad-memory-add"));
  await waitFor(() => expect(calls.some((c) => c.url === "/api/memories/m1" && c.method === "PATCH")).toBe(true));
  expect(calls.find((c) => c.url === "/api/memories" && c.method === "POST")?.body).toEqual({
    content: "Never pause a campaign without asking me",
    kind: "constraint",
  });
  expect(calls.find((c) => c.url === "/api/memories/m1")?.body).toEqual({ pinned: true });
  next();

  // Watch list: nothing picked means no Next.
  expect((screen.getByTestId("launchpad-next") as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(screen.getByTestId("launchpad-goal-deals"));
  fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
  expect(screen.getByTestId("launchpad-mode-nudge").textContent).toContain("turn on ⚡ Auto-approve");
  fireEvent.click(screen.getByTestId("launchpad-mode-act"));
  expect(screen.getByTestId("launchpad-mode-nudge").textContent).toContain("turn ⚡ Auto-approve off");
  next();

  // Schedule: pick a preset.
  fireEvent.click(screen.getByTestId("launchpad-cadence-every-2h"));
  next();
  await screen.findByTestId("launchpad-step-launch");
}

describe("PatrolLaunchpad", () => {
  it("walks from nothing to a launched patrol and opens its chat", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);

    expect((screen.getByTestId("launchpad-title") as HTMLInputElement).value).toBe("Deals & inbox patrol");
    const prompt = (screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value;
    expect(prompt).toMatch(/\. Use Deal Desk\./);
    expect(prompt).toMatch(/\. Use Gmail\./);
    expect(screen.getByTestId("launchpad-summary").textContent).toContain("Gmail, Deal Desk");
    // Honest about what already exists: the non-negotiable saved earlier.
    expect(screen.getByTestId("launchpad-step-launch").textContent).toContain(
      "the non-negotiable you saved on Ground rules is already in your memories",
    );
    // It says where the patrol will live: in Chat, under its name.
    expect(screen.getByTestId("launchpad-where").textContent).toMatch(/In Chat.*as Deals & inbox patrol/);

    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByTestId("launchpad-done");
    // Already acting on its own: no "next rung" nudge toward auto-approve.
    expect(screen.queryByText(/Next rung of the ladder/)).toBeNull();

    const writes = calls.filter((c) => c.method === "POST" && !c.url.startsWith("/api/memories"));
    expect(writes.map((c) => c.url)).toEqual([
      "/api/conversations",
      "/api/conversations/conv-9/mcp-servers",
      "/api/conversations/conv-9/schedules",
      "/api/conversations/conv-9/schedules/s-1/run-now",
    ]);
    expect(writes[0].body).toMatchObject({ title: "Deals & inbox patrol", persona: "trader" });
    // The patrol's name stays the chat's name past its first run.
    expect(writes[0].body).toMatchObject({ keep_title: true });
    expect(writes[1].body).toEqual({ enabled_optional: ["gmail", "dealdesk"], accounts: {} });
    expect(writes[2].body).toMatchObject({ cron: "0 */2 * * *", auto_approve: true, title: "Deals & inbox patrol" });
    expect((writes[2].body as { prompt: string }).prompt).toContain("You may take routine, reversible actions");

    // Launch clears the saved progress and remembers that a patrol launched.
    expect(window.sessionStorage.getItem(progressItem())).toBeNull();
    expect(window.localStorage.getItem(LAUNCHPAD_LAUNCHED_ITEM)).toBe("1");

    fireEvent.click(screen.getByTestId("launchpad-open"));
    expect(navigateMock).toHaveBeenCalledWith("/chat?c=conv-9");
  });

  it("lets the assistant write the instructions, and keeps the template when it cannot", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-draft-ai"));
    await screen.findByTestId("launchpad-ai-summary");
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value).toBe("**Mission**\nAI-written.");
    expect((screen.getByTestId("launchpad-title") as HTMLInputElement).value).toBe("Deal & inbox sweep");
    const req = calls.find((c) => c.url === "/api/patrol-draft")?.body as Record<string, unknown>;
    expect(req).toMatchObject({ mode: "act", persona: "trader", cadence: expect.stringContaining("Every 2 hours") });
    expect(req.connectors).toEqual([
      { name: "Gmail", description: "Read and search mail" },
      { name: "Deal Desk", description: "PMP deal management" },
    ]);
    expect((req.goals as string[])[0]).toMatch(/^Catch misconfigured deals: /);
  });

  it("keeps the template draft when the assistant cannot draft", async () => {
    const calls = mockApi({ draft: "fail" });
    await walkToLaunch(calls);
    const before = (screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value;
    fireEvent.click(screen.getByTestId("launchpad-draft-ai"));
    expect(await screen.findByRole("alert")).toHaveProperty("textContent", expect.stringContaining("still here"));
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value).toBe(before);
  });

  it("remembers progress across a close and reopen", async () => {
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    await screen.findByTestId("launchpad-step-welcome");
    next();
    await screen.findByTestId("launchpad-step-tools");
    next();
    await screen.findByTestId("launchpad-step-rules");
    cleanup();
    render(<PatrolLaunchpad onClose={() => {}} />);
    expect(await screen.findByTestId("launchpad-step-rules")).toBeTruthy();
  });

  it("reports a failed launch and offers the way back", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(async () => textResponse("cron too frequent", 400)),
    );
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("cron too frequent");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    expect(await screen.findByTestId("launchpad-step-launch")).toBeTruthy();
  });

  // ── Codex review findings (PR #1917) ──

  it("adds a new pinned memory at the front, so the drafter's 50-memory window keeps it", () => {
    const roster = [
      { id: "p1", content: "pinned", pinned: true },
      ...Array.from({ length: 60 }, (_, i) => ({ id: `u${i}`, content: `unpinned ${i}` })),
    ];
    const pinned = withMemory(roster, { id: "new", content: "Never pause", pinned: true });
    expect(pinned[0].id).toBe("new");
    expect(pinned.slice(0, 50).some((m) => m.id === "new")).toBe(true);
    const unpinned = withMemory(roster, { id: "n2", content: "loose" });
    expect(unpinned[1].id).toBe("n2"); // after the pinned block
    expect(withMemory(pinned, { id: "new", content: "dup", pinned: true })).toBe(pinned);
  });

  it("leaves memories to the server: the draft request carries none", async () => {
    expect(
      activeMemories([
        { id: "a", content: "keep" },
        { id: "b", content: "retired", retired_at: 5 },
        { id: "c", content: "proposal", source: "proposed" },
      ]).map((m) => m.id),
    ).toEqual(["a"]);
    const calls = mockApi({ memories: [{ id: "a", content: "Report in USD" }] });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-draft-ai"));
    await screen.findByTestId("launchpad-ai-summary");
    const req = calls.find((c) => c.url === "/api/patrol-draft")?.body as Record<string, unknown>;
    expect(req).not.toHaveProperty("memories");
    expect(req.goals).toBeTruthy();
  });

  it("says when the first check could not start, instead of claiming it is running", async () => {
    const calls = mockApi({ runNow: "fail" });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect(await screen.findByTestId("launchpad-first-run-refused")).toBeTruthy();
    expect(screen.queryByText(/is running its first check right now/)).toBeNull();
  });

  it("reports a non-negotiable that saved but could not be pinned", async () => {
    const calls = mockApi({ pin: "fail" });
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    next();
    await screen.findByTestId("launchpad-step-tools");
    next();
    fireEvent.change(screen.getByTestId("launchpad-memory-input"), { target: { value: "Ask before pausing" } });
    fireEvent.click(screen.getByTestId("launchpad-memory-add"));
    expect(await screen.findByText(/could not be pinned/)).toBeTruthy();
    expect(calls.some((c) => c.url === "/api/memories/m1" && c.method === "PATCH")).toBe(true);
  });

  it("keeps the instructions live when only the name is edited, and flags custom ones the plan outgrew", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    fireEvent.change(screen.getByTestId("launchpad-title"), { target: { value: "My sweep" } });
    // Back to the watch list: add a goal.
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-goal-reports"));
    next();
    next();
    expect((screen.getByTestId("launchpad-title") as HTMLInputElement).value).toBe("My sweep");
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value).toMatch(/recurring reports/);
    expect(screen.queryByTestId("launchpad-prompt-stale")).toBeNull();

    // Custom instructions, then a plan change: the mismatch is pointed out.
    fireEvent.change(screen.getByTestId("launchpad-prompt"), { target: { value: "Just check deals." } });
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-goal-optimize"));
    next();
    next();
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value).toBe("Just check deals.");
    expect(screen.getByTestId("launchpad-prompt-stale")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Rewrite from the plan" }));
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value).toMatch(/optimizations/);
  });

  it("rolls back a half-finished launch before returning to the plan", async () => {
    const calls = mockApi({ tools: "fail" });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("tools down");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await screen.findByTestId("launchpad-step-launch");
    expect(calls.some((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE")).toBe(true);
    expect(calls.some((c) => c.url.endsWith("/schedules") && c.method === "POST")).toBe(false);
  });

  // The browser judges zones with its own database, so the server can still
  // refuse a schedule the Rhythm step let through: the way back then leads to
  // Rhythm, with the server's reason, after the same rollback.
  it("goes back to Rhythm with the server's reason when the server refuses the schedule", async () => {
    const calls = mockApi({ scheduleRefusal: 'invalid chat schedule: invalid timezone "America/Ciudad_Juarez"' });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain(
      'Could not arm the patrol: invalid chat schedule: invalid timezone "America/Ciudad_Juarez"',
    );
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await screen.findByTestId("launchpad-step-schedule");
    expect(calls.some((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE")).toBe(true);
    expect(screen.getByTestId("launchpad-schedule-refusal").textContent).toContain('invalid timezone "America/Ciudad_Juarez"');
    fireEvent.click(screen.getByTestId("launchpad-cadence-hourly"));
    expect(screen.queryByTestId("launchpad-schedule-refusal")).toBeNull();
  });

  it("cannot be dismissed while a launch is in flight", async () => {
    const onClose = vi.fn();
    const calls = mockApi({ hangConversation: true });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByTestId("launchpad-launching");
    const [closeButton, ...scrims] = screen
      .getAllByRole("button", { name: "Close the Patrol Launchpad" })
      .sort((a) => (a.closest('[role="dialog"]') ? -1 : 1)) as HTMLButtonElement[];
    expect(closeButton.closest('[role="dialog"]')).not.toBeNull();
    expect(closeButton.disabled).toBe(true);
    for (const scrim of scrims) fireEvent.click(scrim);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).not.toHaveBeenCalled();
  });

  it("keeps the server's default connectors when the catalog never loaded", async () => {
    const calls = mockApi({ catalog: "fail" });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByTestId("launchpad-done");
    expect(calls.some((c) => c.url.endsWith("/mcp-servers") && c.method === "POST")).toBe(false);
    expect(calls.some((c) => c.url.endsWith("/schedules") && c.method === "POST")).toBe(true);
  });

  it("keeps saved answers to the account that wrote them", () => {
    window.sessionStorage.setItem("fleet.launchpad.v1:someone-else@example.com", JSON.stringify({ step: "launch", notes: "secret" }));
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    expect(screen.getByTestId("launchpad-step-why")).toBeTruthy();
    expect(progressItem()).not.toBe("fleet.launchpad.v1:someone-else@example.com");
  });

  it("stops a read-only viewer at the preamble with an explanation", async () => {
    const calls = mockApi({ role: "viewer" });
    const onClose = vi.fn();
    render(<PatrolLaunchpad onClose={onClose} />);
    expect(await screen.findByTestId("launchpad-readonly")).toBeTruthy();
    expect(screen.queryByTestId("launchpad-next")).toBeNull();
    fireEvent.click(screen.getByTestId("launchpad-readonly-close"));
    expect(onClose).toHaveBeenCalled();
    expect(calls.some((c) => c.method !== "GET")).toBe(false);
  });

  it("does not launch while the assistant is still drafting", async () => {
    const calls = mockApi({ hangDraft: true });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-draft-ai"));
    await waitFor(() => expect((screen.getByTestId("launchpad-launch") as HTMLButtonElement).disabled).toBe(true));
    // The plan cannot change under a draft in flight.
    expect((screen.getByTestId("launchpad-back") as HTMLButtonElement).disabled).toBe(true);
    // The fields the draft will replace are read-only meanwhile.
    expect((screen.getByTestId("launchpad-title") as HTMLInputElement).readOnly).toBe(true);
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).readOnly).toBe(true);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect(calls.some((c) => c.url === "/api/conversations" && c.method === "POST")).toBe(false);
  });

  it("Use a preset leaves a preset selected rather than the custom schedule", async () => {
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    for (let i = 0; i < 4; i++) next();
    fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
    next();
    await screen.findByTestId("launchpad-step-schedule");
    fireEvent.click(screen.getByTestId("launchpad-cadence-custom"));
    // Make the schedule a custom one (weekdays 07:15 is no preset)…
    fireEvent.change(screen.getByTestId("launchpad-schedule-time"), { target: { value: "07:15" } });
    expect(screen.getAllByRole("radio").filter((r) => r.getAttribute("aria-checked") === "true")).toHaveLength(0);
    // …then go back to presets: one must be selected, and it is what launches.
    fireEvent.click(screen.getByTestId("launchpad-cadence-custom"));
    expect(screen.getByTestId("launchpad-cadence-weekday-morning").getAttribute("aria-checked")).toBe("true");
    expect(screen.getByTestId("launchpad-cadence-custom").textContent).toContain("Custom schedule");
    const checked = screen.getAllByRole("radio").filter((r) => r.getAttribute("aria-checked") === "true");
    expect(checked).toHaveLength(1);
  });

  it("keeps the custom schedule builder open across Next and Back", async () => {
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    for (let i = 0; i < 4; i++) next();
    fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
    next();
    await screen.findByTestId("launchpad-step-schedule");
    // Opened on a preset schedule, left as it is.
    fireEvent.click(screen.getByTestId("launchpad-cadence-custom"));
    expect(screen.getByTestId("launchpad-cadence-custom").textContent).toContain("Use a preset");
    next();
    fireEvent.click(await screen.findByTestId("launchpad-back"));
    await screen.findByTestId("launchpad-step-schedule");
    expect(screen.getByTestId("launchpad-cadence-custom").textContent).toContain("Use a preset");
    expect(screen.getByTestId("launchpad-schedule-time")).toBeTruthy();
  });

  it("keeps the builder a saved schedule opened it on while the schedule passes through a preset, and across Next and Back", async () => {
    window.sessionStorage.setItem(
      progressItem(),
      JSON.stringify({ step: "schedule", goals: ["inbox"], cron: "0 7 * * 1-5", timezone: "UTC" }),
    );
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-schedule");
    const time = () => screen.getByTestId("launchpad-schedule-time") as HTMLInputElement;
    // 08:00 on weekdays is the Weekday mornings preset.
    fireEvent.change(time(), { target: { value: "08:00" } });
    expect(time().value).toBe("08:00");
    expect(screen.getByTestId("launchpad-cadence-custom").textContent).toContain("Use a preset");
    next();
    fireEvent.click(await screen.findByTestId("launchpad-back"));
    await screen.findByTestId("launchpad-step-schedule");
    expect(time().value).toBe("08:00");
  });

  // The launch creates the chat before it arms the patrol, so a schedule the
  // server refuses must be stopped before Launch, in the person's words, not
  // after the chat exists (QA #2102 A3).
  it("holds Next on Rhythm while the schedule breaks the server's rules", async () => {
    window.sessionStorage.setItem(
      progressItem(),
      JSON.stringify({ step: "schedule", goals: ["inbox"], cron: "*/2 * * * *", timezone: "UTC" }),
    );
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-schedule");
    const nextButton = screen.getByTestId("launchpad-next") as HTMLButtonElement;
    expect(nextButton.disabled).toBe(true);
    expect(nextButton.getAttribute("aria-describedby")).toBe("launchpad-schedule-problem");
    expect(document.getElementById("launchpad-schedule-problem")?.textContent).toContain(
      "at most once every 5 minutes",
    );

    const cron = screen.getByTestId("launchpad-schedule-raw-cron");
    fireEvent.change(cron, { target: { value: "61 * * * *" } });
    expect(screen.getByTestId("launchpad-schedule-problem").textContent).toBe(
      "The minute field allows 0–59; 61 is out of range.",
    );
    expect(nextButton.disabled).toBe(true);
    fireEvent.change(cron, { target: { value: "*/15 * * * *" } });
    expect(nextButton.disabled).toBe(false);
    expect(nextButton.getAttribute("aria-describedby")).toBeNull();

    // A custom zone the server does not know holds it too, even after going
    // back to a preset (the zone stays).
    fireEvent.click(screen.getByText("Custom zone"));
    fireEvent.change(screen.getByTestId("launchpad-schedule-timezone-custom"), { target: { value: "Mars/Olympus" } });
    expect(nextButton.disabled).toBe(true);
    fireEvent.click(screen.getByTestId("launchpad-cadence-custom"));
    expect(document.getElementById("launchpad-schedule-problem")?.textContent).toContain("“Mars/Olympus”");
    expect(nextButton.disabled).toBe(true);
  });

  it("never launches a saved schedule the server would refuse", async () => {
    window.sessionStorage.setItem(
      progressItem(),
      JSON.stringify({ step: "launch", goals: ["inbox"], cron: "61 * * * *", timezone: "UTC" }),
    );
    const calls = mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-launch");
    const launch = screen.getByTestId("launchpad-launch") as HTMLButtonElement;
    expect(launch.disabled).toBe(true);
    expect(screen.getByRole("alert").textContent).toContain("61 is out of range");
    const describedBy = launch.getAttribute("aria-describedby");
    expect(describedBy && document.getElementById(describedBy)?.textContent).toBe(
      "The minute field allows 0–59; 61 is out of range.",
    );
    fireEvent.click(launch);
    expect(calls.some((c) => c.url === "/api/conversations" && c.method === "POST")).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Change the rhythm" }));
    expect(await screen.findByTestId("launchpad-step-schedule")).toBeTruthy();
  });

  it("never reads a failed memories load as zero memories, and pauses the AI draft", async () => {
    const calls = mockApi({ memoriesFail: true });
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    expect(await screen.findByText("Couldn’t check memories")).toBeTruthy();
    expect(screen.queryByText("0 memories saved")).toBeNull();
    for (let i = 0; i < 3; i++) next();
    fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
    next();
    next();
    await screen.findByTestId("launchpad-step-launch");
    // Marked disabled, and a press does nothing.
    const draft = screen.getByTestId("launchpad-draft-ai");
    expect(draft.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(draft);
    expect(screen.getByTestId("launchpad-memories-failed")).toBeTruthy();
    expect(calls.some((c) => c.url === "/api/patrol-draft")).toBe(false);
  });

  it("Reset to template rewrites the instructions but keeps a name the person chose", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    fireEvent.change(screen.getByTestId("launchpad-title"), { target: { value: "My own name" } });
    fireEvent.change(screen.getByTestId("launchpad-prompt"), { target: { value: "custom" } });
    fireEvent.click(screen.getByRole("button", { name: "Reset to template" }));
    expect((screen.getByTestId("launchpad-title") as HTMLInputElement).value).toBe("My own name");
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value).toContain("**Mission**");
  });

  it("forgets a saved persona that no longer exists, instead of launching a stale ref", async () => {
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "rules", persona: "user:deleted" }));
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-rules");
    await waitFor(() => expect((screen.getByTestId("launchpad-persona") as HTMLSelectElement).value).toBe(""));
  });

  it("cannot be dismissed while an AI draft is in flight", async () => {
    const onClose = vi.fn();
    const calls = mockApi({ hangDraft: true });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-draft-ai"));
    await waitFor(() => expect((screen.getByTestId("launchpad-launch") as HTMLButtonElement).disabled).toBe(true));
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).not.toHaveBeenCalled();
  });

  it("keeps the next rule being typed while the previous one saves", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((r) => (release = r));
    mockApi({ memoryPostGate: gate });
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "rules" }));
    render(<PatrolLaunchpad onClose={() => {}} />);
    const input = (await screen.findByTestId("launchpad-memory-input")) as HTMLInputElement;
    fireEvent.change(input, { target: { value: "Rule one" } });
    fireEvent.click(screen.getByTestId("launchpad-memory-add"));
    // While the save is in flight, the person starts the next rule.
    fireEvent.change(input, { target: { value: "Rule two" } });
    release();
    await waitFor(() => expect(screen.getByTestId("launchpad-memory-add")).toBeTruthy());
    await new Promise((r) => setTimeout(r, 0));
    expect(input.value).toBe("Rule two");
  });

  // #2105 QA: Next and Back unmount a step. A rule typed on Ground rules but
  // not added, and a save of one still on its way, outlast a look at the
  // next step while the Launchpad is open.
  it("keeps a rule being typed, and a save on its way, across Next and Back", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((r) => (release = r));
    const calls = mockApi({ memoryPostGate: gate });
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "rules" }));
    render(<PatrolLaunchpad onClose={() => {}} />);
    const input = () => screen.getByTestId("launchpad-memory-input") as HTMLInputElement;
    const add = () => screen.getByTestId("launchpad-memory-add") as HTMLButtonElement;
    fireEvent.change(await screen.findByTestId("launchpad-memory-input"), { target: { value: "Rule one" } });
    fireEvent.click(add());
    await waitFor(() => expect(calls.some((c) => c.url === "/api/memories" && c.method === "POST")).toBe(true));
    fireEvent.change(input(), { target: { value: "Rule two" } });
    next();
    fireEvent.click(await screen.findByTestId("launchpad-back"));
    expect(input().value).toBe("Rule two");
    // Still saving: not offered again.
    fireEvent.click(add());
    release();
    await waitFor(() => expect(calls.some((c) => c.url === "/api/memories/m1" && c.method === "PATCH")).toBe(true));
    expect(calls.filter((c) => c.url === "/api/memories" && c.method === "POST")).toHaveLength(1);
    expect(input().value).toBe("Rule two");
  });

  it("sends a viewer with saved progress back to the preamble", async () => {
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "launch" }));
    mockApi({ role: "viewer" });
    render(<PatrolLaunchpad onClose={() => {}} />);
    expect(await screen.findByTestId("launchpad-step-why")).toBeTruthy();
    expect(await screen.findByTestId("launchpad-readonly")).toBeTruthy();
  });

  it("counts an always-on connector that appears after the person ticked boxes", async () => {
    const calls = mockApi({ alwaysOnLater: true });
    await walkToLaunch(calls);
    // Back from the other tab: the catalog refreshes on focus.
    fireEvent.focus(window);
    await waitFor(() => expect(screen.getByTestId("launchpad-summary").textContent).toContain("Workspace files"));
  });

  it("re-reads the catalog at launch when a refresh failed, so a ticked tool is not dropped", async () => {
    const calls = mockApi({ catalogLater: ["fail"] });
    await walkToLaunch(calls);
    fireEvent.focus(window); // the refresh fails: the catalog is unknown again
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/mcp-servers").length).toBe(2));
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByTestId("launchpad-done");
    const tools = calls.find((c) => c.url.endsWith("/mcp-servers") && c.method === "POST")?.body as {
      enabled_optional: string[];
    };
    expect(tools.enabled_optional).toContain("dealdesk");
  });

  it("stops the launch before creating anything when the tools still cannot be confirmed", async () => {
    const calls = mockApi({ catalogLater: ["fail", "fail"] });
    await walkToLaunch(calls);
    fireEvent.focus(window);
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/mcp-servers").length).toBe(2));
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("Couldn’t confirm the tools you picked");
    expect(calls.some((c) => c.url === "/api/conversations" && c.method === "POST")).toBe(false);
  });

  it("keeps a saved personal persona when the personal roster could not be read", async () => {
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "rules", persona: "user:my-twin" }));
    mockApi({ userPersonasNull: true });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-rules");
    // Wait until the roster has loaded; the saved ref must survive "unknown".
    await screen.findByRole("option", { name: "Trader" });
    const saved = JSON.parse(window.sessionStorage.getItem(progressItem()) ?? "{}") as { persona?: string };
    expect(saved.persona).toBe("user:my-twin");
  });

  it("rolls back a half-finished launch when the dialog is closed on the error", async () => {
    const onClose = vi.fn();
    const calls = mockApi({ tools: "fail" });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("tools down");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(calls.some((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE")).toBe(true);
  });

  it("keeps the dialog open, and retries, when the rollback itself fails", async () => {
    const onClose = vi.fn();
    const calls = mockApi({ tools: "fail", deleteFailures: 1 });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("tools down");
    // First close: the DELETE fails, so the dialog stays and says what is left.
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Couldn’t remove the half-created patrol chat"));
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Open the chat" })).toBeTruthy();
    // Second close retries, succeeds, and closes.
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(calls.filter((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE")).toHaveLength(2);
  });

  it("does not suggest Run now when the first run's answer was lost", async () => {
    const calls = mockApi({ runNow: "drop" });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    const note = await screen.findByTestId("launchpad-first-run-unknown");
    expect(note.textContent).toContain("couldn’t confirm its first check started");
    expect(screen.queryByTestId("launchpad-first-run-refused")).toBeNull();
  });

  it("retries a create whose reply was lost with the same key, and gets the one chat it made", async () => {
    const calls = mockApi({ createRepliesLost: 1 });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByTestId("launchpad-done");
    const creates = calls.filter((c) => c.url === "/api/conversations" && c.method === "POST");
    expect(creates).toHaveLength(2);
    const keys = creates.map((c) => (c.body as { client_request_id?: string }).client_request_id);
    expect(keys[0]).toMatch(/^launchpad-/);
    expect(keys[1]).toBe(keys[0]); // the retry is the same request
  });

  it("keeps the dialog open while a create cannot be confirmed, then settles and rolls it back", async () => {
    const onClose = vi.fn();
    // The first two creates (the attempt and its immediate retry) lose their reply.
    const calls = mockApi({ createRepliesLost: 2 });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("Couldn’t confirm whether the patrol chat");
    // Closing settles it first (same key: the server returns the chat it made),
    // then rolls that chat back, then closes.
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    const creates = calls.filter((c) => c.url === "/api/conversations" && c.method === "POST");
    expect(new Set(creates.map((c) => (c.body as { client_request_id?: string }).client_request_id)).size).toBe(1);
    expect(calls.some((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE")).toBe(true);
  });

  it("treats a memory save whose reply was lost as saved once it shows up, and never saves the same rule twice", async () => {
    const calls = mockApi({ memoryReplyLost: true });
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "rules" }));
    render(<PatrolLaunchpad onClose={() => {}} />);
    const input = (await screen.findByTestId("launchpad-memory-input")) as HTMLInputElement;
    fireEvent.change(input, { target: { value: "Never pause without asking" } });
    fireEvent.click(screen.getByTestId("launchpad-memory-add"));
    // The save committed although its reply was lost: it is found and pinned.
    await waitFor(() => expect(calls.some((c) => c.url === "/api/memories/m1" && c.method === "PATCH")).toBe(true));
    // The same rule again is refused locally, with no second save.
    fireEvent.change(input, { target: { value: "never pause without asking " } });
    fireEvent.click(screen.getByTestId("launchpad-memory-add"));
    expect(await screen.findByText("That one is already saved.")).toBeTruthy();
    expect(calls.filter((c) => c.url === "/api/memories" && c.method === "POST")).toHaveLength(1);
  });

  it("after a reload, an unfinished launch comes back on its error screen and is cleaned up on close", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    const onClose = vi.fn();
    const calls = mockApi({ chatSchedules: [{ id: "s-1", kind: "patrol", status: "active" }] });
    render(<PatrolLaunchpad onClose={onClose} />);
    expect((await screen.findByRole("alert")).textContent).toContain("Your last launch didn’t finish");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(calls.some((c) => c.url.endsWith("/schedules/s-1") && c.method === "PATCH")).toBe(true);
    expect(calls.some((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE")).toBe(true);
    expect(window.sessionStorage.getItem(recoveryItem())).toBeNull();
  });

  it("after a reload, an unconfirmed create is settled with its own key and rolled back", async () => {
    window.sessionStorage.setItem(
      recoveryItem(),
      JSON.stringify({ conversationId: "", scheduleId: "", pendingCreate: { body: { title: "P", client_request_id: "launchpad-k" } } }),
    );
    const onClose = vi.fn();
    const calls = mockApi();
    render(<PatrolLaunchpad onClose={onClose} />);
    await screen.findByRole("alert");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    const create = calls.find((c) => c.url === "/api/conversations" && c.method === "POST");
    expect((create?.body as { client_request_id?: string } | undefined)?.client_request_id).toBe("launchpad-k");
    // A create saved before keep_title existed is sent with it too.
    expect(create?.body).toMatchObject({ title: "P", keep_title: true });
    expect(calls.some((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE")).toBe(true);
  });

  // ── QA #2102: a chat the person has taken is never rolled back ──

  const deletes = (calls: Call[]) => calls.filter((c) => c.url === "/api/conversations/conv-9" && c.method === "DELETE");
  const cancels = (calls: Call[]) => calls.filter((c) => c.url.includes("/schedules/") && c.method === "PATCH");

  it("Open the chat after a failed launch hands the chat over, so closing the wizard later never deletes it", async () => {
    const onClose = vi.fn();
    const calls = mockApi({ tools: "fail" });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("tools down");
    fireEvent.click(screen.getByRole("button", { name: "Open the chat" }));
    expect(onClose).toHaveBeenCalled();
    expect(navigateMock).toHaveBeenCalledWith("/chat?c=conv-9");
    expect(window.sessionStorage.getItem(recoveryItem())).toBeNull();

    // Later, in the same tab, the wizard opens again: on the plan, not on a
    // recovery screen, and closing it removes nothing.
    cleanup();
    const reopenedClose = vi.fn();
    render(<PatrolLaunchpad onClose={reopenedClose} />);
    expect(await screen.findByTestId("launchpad-step-launch")).toBeTruthy();
    expect(screen.queryByText(/Your last launch didn’t finish/)).toBeNull();
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(reopenedClose).toHaveBeenCalled());
    expect(deletes(calls)).toHaveLength(0);
  });

  it("Open the chat on the recovery screen after a reload hands the chat over with its patrol still on", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    const onClose = vi.fn();
    const calls = mockApi();
    render(<PatrolLaunchpad onClose={onClose} />);
    expect((await screen.findByRole("alert")).textContent).toContain("Your last launch didn’t finish");
    fireEvent.click(screen.getByRole("button", { name: "Open the chat" }));
    expect(onClose).toHaveBeenCalled();
    expect(navigateMock).toHaveBeenCalledWith("/chat?c=conv-9");
    expect(window.sessionStorage.getItem(recoveryItem())).toBeNull();
    await new Promise((r) => setTimeout(r, 0));
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
  });

  it("keeps a chat that has messages in it instead of rolling it back, and says so", async () => {
    // A reload left the launch unsettled; meanwhile the person used the chat
    // from the Chat list (or another tab) and renamed it.
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "" }));
    const onClose = vi.fn();
    const calls = mockApi({
      chatHistory: [{ id: 1, role: "user", type: "text", content: { text: "What changed overnight?" } }],
      chatTitle: "Overnight check",
    });
    render(<PatrolLaunchpad onClose={onClose} />);
    await screen.findByRole("alert");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe(
        "“Overnight check” has messages in it now, so it was kept. You’ll find it in your Chat list.",
      ),
    );
    expect(onClose).not.toHaveBeenCalled();
    expect(deletes(calls)).toHaveLength(0);
    expect(window.sessionStorage.getItem(recoveryItem())).toBeNull();
    expect(screen.getByRole("button", { name: "Open the chat" })).toBeTruthy();
    // Settled: the next close just closes.
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(deletes(calls)).toHaveLength(0);
  });

  it("keeps a chat whose patrol already ran, patrol and all, and says the patrol is still on", async () => {
    // A reload landed while the first check was being started: the schedule
    // is armed and its first run has written to the chat.
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    const calls = mockApi({
      chatHistory: [{ id: 1, role: "user", type: "text", content: { text: "Run the patrol." } }],
      chatSchedules: [{ id: "s-1", kind: "patrol", status: "active" }],
    });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("its patrol is still on"));
    expect(screen.getByRole("alert").textContent).toContain("“Deals & inbox patrol”");
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
    // Back to the plan again goes back, with nothing more sent.
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    expect(await screen.findByTestId("launchpad-step-launch")).toBeTruthy();
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
  });

  it("does not delete a chat it could not read, and tries again on the next close", async () => {
    const onClose = vi.fn();
    const calls = mockApi({ tools: "fail", chatReadFailures: 1 });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("tools down");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Couldn’t remove the half-created patrol chat"));
    expect(onClose).not.toHaveBeenCalled();
    expect(deletes(calls)).toHaveLength(0);
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(deletes(calls)).toHaveLength(1);
  });

  it("runs one rollback at a time: while it runs, Open the chat, Back and close wait for it", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((r) => (release = r));
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    const onClose = vi.fn();
    const calls = mockApi({ cancelGate: gate, chatSchedules: [{ id: "s-1", kind: "patrol", status: "active" }] });
    render(<PatrolLaunchpad onClose={onClose} />);
    await screen.findByRole("alert");
    const back = screen.getByRole("button", { name: "Back to the plan" });
    fireEvent.click(back);
    // The rollback has read the chat and is cancelling its patrol; the chat's
    // DELETE comes next.
    await waitFor(() => expect(cancels(calls)).toHaveLength(1));
    const open = screen.getByRole("button", { name: "Open the chat" });
    expect(back.getAttribute("aria-disabled")).toBe("true");
    expect(open.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(open);
    fireEvent.click(back);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(navigateMock).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    release();
    expect(await screen.findByTestId("launchpad-step-launch")).toBeTruthy();
    // One rollback: one read, one cancel, one delete, and no handover.
    expect(calls.filter((c) => c.url.startsWith("/api/conversations/conv-9?"))).toHaveLength(1);
    expect(cancels(calls)).toHaveLength(1);
    expect(deletes(calls)).toHaveLength(1);
    expect(navigateMock).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("carries on with the rollback, and closes, when the chat is already gone", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "" }));
    const onClose = vi.fn();
    mockApi({ chatGone: true });
    render(<PatrolLaunchpad onClose={onClose} />);
    await screen.findByRole("alert");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(window.sessionStorage.getItem(recoveryItem())).toBeNull();
  });

  it("does not call a one-shot timer a patrol when it keeps a chat", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "" }));
    mockApi({
      chatHistory: [{ id: 1, role: "user", type: "text", content: { text: "Remind me in an hour." } }],
      chatTitle: "Reminder chat",
      chatSchedules: [{ id: "t-1", kind: "timer", status: "active" }],
    });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe(
        "“Reminder chat” has messages in it now, so it was kept. You’ll find it in your Chat list.",
      ),
    );
  });

  // ── A rollback cancels the launch's own patrol, even when its ID never
  // arrived, and never one the person set (follow-up to QA #2102) ──

  const armBody = (calls: Call[]) =>
    calls.find((c) => c.url === "/api/conversations/conv-9/schedules" && c.method === "POST")?.body as Record<string, string>;
  // A live patrol as the server lists it, made from the arm request's body.
  const patrolFrom = (id: string, body: Record<string, string>, over: Record<string, unknown> = {}) => ({
    id,
    kind: "patrol",
    status: "active",
    title: body.title,
    prompt: body.prompt,
    cron: body.cron,
    timezone: body.timezone,
    ...over,
  });
  const theirsKept =
    "“Deals & inbox patrol” now has a patrol or timer you set or changed yourself, so it was kept. You’ll find it in your Chat list.";
  const theirsKeptOwnOn =
    "“Deals & inbox patrol” now has a patrol or timer you set or changed yourself, so it was kept, and the patrol the launch armed is still on. Open the chat to pause it from the Patrol bar.";

  it.each([
    ["its reply was lost", { scheduleReplyLost: true }],
    ["the server failed after arming it", { scheduleStatus: 500 }],
  ] as const)("cancels the patrol the launch armed when %s, then deletes the chat", async (_, how) => {
    const opts: Opts = { ...how };
    const calls = mockApi(opts);
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    // The chat is new: its patrol is added, never one set there meanwhile
    // changed in place.
    expect((armBody(calls) as Record<string, unknown>).allow_multiple).toBe(true);
    // The server armed it; the wizard never learned its ID.
    opts.chatSchedules = [patrolFrom("s-7", armBody(calls))];
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await screen.findByTestId("launchpad-step-launch");
    expect(cancels(calls).map((c) => [c.url, c.body])).toEqual([["/api/conversations/conv-9/schedules/s-7", { action: "cancel" }]]);
    expect(calls.findIndex((c) => c.method === "DELETE")).toBeGreaterThan(calls.findIndex((c) => c.method === "PATCH"));
    expect(deletes(calls)).toHaveLength(1);
    expect(window.sessionStorage.getItem(recoveryItem())).toBeNull();
  });

  it("after a reload while arming, finds the patrol by what it sent and cancels it", async () => {
    const calls = mockApi({ hangSchedule: true });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await waitFor(() => expect(armBody(calls)).toBeTruthy());
    const body = armBody(calls);
    // What it asked for is saved before the request goes out.
    expect(JSON.parse(window.sessionStorage.getItem(recoveryItem()) ?? "{}")).toMatchObject({
      conversationId: "conv-9",
      scheduleId: "",
      phase: "schedule",
      armed: { title: body.title, prompt: body.prompt, cron: body.cron, timezone: body.timezone },
    });
    cleanup(); // the reload
    const onClose = vi.fn();
    const after = mockApi({ chatSchedules: [patrolFrom("s-7", body)] });
    render(<PatrolLaunchpad onClose={onClose} />);
    expect((await screen.findByRole("alert")).textContent).toContain("Your last launch didn’t finish");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(cancels(after).map((c) => c.url)).toEqual(["/api/conversations/conv-9/schedules/s-7"]);
    expect(deletes(after)).toHaveLength(1);
  });

  // The server stores a custom cadence without its CRON_TZ= prefix (the
  // patrol's zone is the one the launch sends), and lists it that way.
  it("finds the patrol it armed with a CRON_TZ= prefixed cadence, as the server stores it", async () => {
    window.sessionStorage.setItem(
      progressItem(),
      JSON.stringify({ step: "launch", goals: ["inbox"], cron: "CRON_TZ=Europe/Madrid 0 9 * * 1-5", timezone: "UTC" }),
    );
    const opts: Opts = { scheduleReplyLost: true };
    const calls = mockApi(opts);
    render(<PatrolLaunchpad onClose={() => {}} />);
    fireEvent.click(await screen.findByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    const body = armBody(calls);
    expect(body).toMatchObject({ cron: "CRON_TZ=Europe/Madrid 0 9 * * 1-5", timezone: "UTC" });
    opts.chatSchedules = [patrolFrom("s-7", body, { cron: "0 9 * * 1-5" })];
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await screen.findByTestId("launchpad-step-launch");
    expect(cancels(calls).map((c) => c.url)).toEqual(["/api/conversations/conv-9/schedules/s-7"]);
    expect(deletes(calls)).toHaveLength(1);
  });

  it("keeps a chat with a patrol the person set in it by hand, cancels nothing, and does not call it the launch's", async () => {
    // The launch failed before arming; meanwhile, from another tab, the
    // person set a patrol of their own in the chat (no message written).
    const onClose = vi.fn();
    const opts: Opts = { tools: "fail" };
    const calls = mockApi(opts);
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByRole("alert")).textContent).toContain("tools down");
    opts.chatSchedules = [
      { id: "p-1", kind: "patrol", status: "active", title: "My check", prompt: "Look at the inbox.", cron: "0 9 * * *", timezone: "UTC" },
    ];
    fireEvent.keyDown(document, { key: "Escape" });
    // Their patrol is on, and theirs to keep running: nothing tells them to
    // pause it.
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(theirsKept));
    expect(onClose).not.toHaveBeenCalled();
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
    expect(window.sessionStorage.getItem(recoveryItem())).toBeNull();
    // Settled: the next close just closes.
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(deletes(calls)).toHaveLength(0);
  });

  it("keeps a chat with a timer the person set in it, and says so without calling it a patrol", async () => {
    const opts: Opts = { tools: "fail" };
    const calls = mockApi(opts);
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    opts.chatSchedules = [{ id: "t-1", kind: "timer", status: "active", title: "Nudge", prompt: "Remind me.", timezone: "UTC" }];
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(theirsKept));
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
  });

  it("keeps a chat with messages and a patrol the person set, without telling them to pause theirs", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "" }));
    const calls = mockApi({
      chatHistory: [{ id: 1, role: "user", type: "text", content: { text: "Watch the inbox." } }],
      chatSchedules: [{ id: "p-1", kind: "patrol", status: "active", title: "My check", prompt: "Look.", cron: "0 9 * * *", timezone: "UTC" }],
    });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe(
        "“Deals & inbox patrol” has messages in it now, so it was kept. You’ll find it in your Chat list.",
      ),
    );
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
  });

  it("cancels the launch's patrol by its ID even when it was changed since, then deletes the chat", async () => {
    // A reload while the first check was being started; the person then
    // changed the patrol's cadence from the chat. The ID is the launch's.
    const opts: Opts = {};
    const calls = mockApi(opts);
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByTestId("launchpad-done");
    const body = armBody(calls);
    cleanup();
    window.sessionStorage.setItem(
      recoveryItem(),
      JSON.stringify({
        conversationId: "conv-9",
        scheduleId: "s-1",
        phase: "first-run",
        armed: { title: body.title, prompt: body.prompt, cron: body.cron, timezone: body.timezone },
      }),
    );
    const after = mockApi({ chatSchedules: [patrolFrom("s-1", body, { cron: "0 7 * * *" })] });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await screen.findByTestId("launchpad-step-launch");
    expect(cancels(after).map((c) => c.url)).toEqual(["/api/conversations/conv-9/schedules/s-1"]);
    expect(deletes(after)).toHaveLength(1);
  });

  it("keeps the chat when two patrols both look like the launch's, since it cannot tell which is its own", async () => {
    const opts: Opts = { scheduleReplyLost: true };
    const calls = mockApi(opts);
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    const body = armBody(calls);
    opts.chatSchedules = [patrolFrom("s-7", body), patrolFrom("s-8", body)];
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    // One of the two is the launch's, and it is on.
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(theirsKeptOwnOn));
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
  });

  it("after a refused arm, looks for nothing: the same patrol set by hand keeps the chat", async () => {
    const opts: Opts = { scheduleRefusal: "invalid chat schedule: over the cap" };
    const calls = mockApi(opts);
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    // A refusal armed nothing, so there is nothing of the launch's to find.
    expect(JSON.parse(window.sessionStorage.getItem(recoveryItem()) ?? "{}").armed).toBeUndefined();
    // The person then set the very same patrol in the chat by hand.
    opts.chatSchedules = [patrolFrom("p-1", armBody(calls))];
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(theirsKept));
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
  });

  it("with only the ID saved, cancels that schedule whatever it has become, then deletes the chat", async () => {
    // Saved by an older build: the ID, nothing of what it sent.
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    const calls = mockApi({ chatSchedules: [{ id: "s-1", kind: "timer", status: "active", duration_seconds: 600 }] });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await screen.findByTestId("launchpad-step-launch");
    expect(cancels(calls).map((c) => c.url)).toEqual(["/api/conversations/conv-9/schedules/s-1"]);
    expect(deletes(calls)).toHaveLength(1);
  });

  it("does not cancel a launch patrol that is already off; it deletes the chat", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    const onClose = vi.fn();
    // The list holds live schedules only; one that is off never counts,
    // whoever stopped it.
    const calls = mockApi({ chatSchedules: [{ id: "s-1", kind: "patrol", status: "cancelled" }, { id: "p-2", kind: "patrol", status: "completed" }] });
    render(<PatrolLaunchpad onClose={onClose} />);
    await screen.findByRole("alert");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(1);
  });

  it("says the patrol may still be on when a launch whose reply was lost cannot read the chat", async () => {
    const opts: Opts = { scheduleReplyLost: true };
    const calls = mockApi(opts);
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    opts.chatReadFailures = 1;
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Couldn’t stop the half-launched patrol."));
    expect(cancels(calls)).toHaveLength(0);
    expect(deletes(calls)).toHaveLength(0);
  });

  it("does not delete a chat whose patrols it could not read, and tries again on the next close", async () => {
    const onClose = vi.fn();
    const calls = mockApi({ tools: "fail", scheduleReadFailures: 1 });
    await walkToLaunch(calls, onClose);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("Couldn’t remove the half-created patrol chat"));
    expect(onClose).not.toHaveBeenCalled();
    expect(deletes(calls)).toHaveLength(0);
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(deletes(calls)).toHaveLength(1);
  });

  it("names an unnamed patrol 'My patrol' on the success screen, as it is saved", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    fireEvent.change(screen.getByTestId("launchpad-title"), { target: { value: "   " } });
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    const done = await screen.findByTestId("launchpad-done");
    expect(done.parentElement?.textContent).toContain("My patrol");
    const create = calls.find((c) => c.url === "/api/conversations" && c.method === "POST");
    expect((create?.body as { title?: string } | undefined)?.title).toBe("My patrol");
  });

  it("asks again before launching an Autonomous patrol restored from saved progress, even after an earlier acceptance", async () => {
    window.sessionStorage.setItem(
      progressItem(),
      JSON.stringify({ step: "launch", mode: "autonomous", goals: ["deals"], cron: "0 * * * *" }),
    );
    const calls = mockApi({ autonomousAccepted: true });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-launch");
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect(await screen.findByTestId("autonomous-risk-modal")).toBeTruthy();
    // Nothing is created until the person confirms.
    expect(calls.some((c) => c.url === "/api/conversations" && c.method === "POST")).toBe(false);
    fireEvent.click(screen.getByTestId("autonomous-risk-accept"));
    await screen.findByTestId("launchpad-done");
    const sched = calls.find((c) => c.url === "/api/conversations/conv-9/schedules" && c.method === "POST");
    expect(sched?.body).toMatchObject({ approval_mode: "autonomous" });
  });

  it("gates Autonomous mode behind risk acceptance and launches with approval_mode autonomous", async () => {
    const calls = mockApi({ autonomousAccepted: false });
    const onClose = vi.fn();
    render(<PatrolLaunchpad onClose={onClose} />);
    expect(screen.getByTestId("launchpad-trust-path").textContent).toContain("Autonomous");

    next();
    await screen.findByTestId("launchpad-readiness");
    next();
    await screen.findByTestId("launchpad-step-tools");
    next();
    await screen.findByTestId("launchpad-step-rules");
    next();
    await screen.findByTestId("launchpad-step-watch");

    fireEvent.click(screen.getByTestId("launchpad-goal-deals"));
    expect((screen.getByTestId("launchpad-mode-suggest") as HTMLInputElement).checked).toBe(true);

    // Selecting Autonomous without prior acceptance opens the risk confirmation modal.
    fireEvent.click(screen.getByTestId("launchpad-mode-autonomous"));
    expect(await screen.findByTestId("autonomous-risk-modal")).toBeTruthy();
    expect((screen.getByTestId("launchpad-mode-suggest") as HTMLInputElement).checked).toBe(true);

    // Pressing Escape dismisses only the stacked risk modal, leaving the Launchpad open.
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByTestId("autonomous-risk-modal")).toBeNull());
    expect(onClose).not.toHaveBeenCalled();
    expect((screen.getByTestId("launchpad-mode-suggest") as HTMLInputElement).checked).toBe(true);

    // Selecting Autonomous again and accepting records acceptance and selects Autonomous.
    fireEvent.click(screen.getByTestId("launchpad-mode-autonomous"));
    fireEvent.click(await screen.findByTestId("autonomous-risk-accept"));
    await waitFor(() =>
      expect((screen.getByTestId("launchpad-mode-autonomous") as HTMLInputElement).checked).toBe(true),
    );
    expect(calls.some((c) => c.url === "/api/chat/autonomous-accept" && c.method === "POST")).toBe(true);
    expect(screen.getByTestId("launchpad-mode-nudge").textContent).toContain("Full autonomy is on.");

    next();
    fireEvent.click(screen.getByTestId("launchpad-cadence-hourly"));
    next();
    await screen.findByTestId("launchpad-step-launch");

    expect(screen.getByTestId("launchpad-summary").textContent).toContain("Autonomous");
    const prompt = (screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value;
    expect(prompt).toContain("Autonomous mode is on:");

    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByTestId("launchpad-done");
    expect(screen.queryByText(/Next rung of the ladder/)).toBeNull();

    const sched = calls.find((c) => c.url === "/api/conversations/conv-9/schedules" && c.method === "POST");
    expect(sched?.body).toMatchObject({
      cron: "0 * * * *",
      auto_approve: true,
      approval_mode: "autonomous",
    });
  });
});


// Keyboard and focus (QA #2102 A5, A15c). A step change, the launch screen
// and a control that goes away all used to leave the focus on the page behind
// the dialog; the rhythm cards were six Tab stops with no arrow keys.
describe("PatrolLaunchpad keyboard and focus", () => {
  const panel = () => screen.getByTestId("patrol-launchpad");
  const focused = () => document.activeElement as HTMLElement;
  // Waits for the focus to land on the element with this test id. A screen
  // that a reply from the server (or a reload's recovery) brings up takes the
  // focus in an effect of the render that shows it, and React runs that
  // effect in a later task than the render. findBy* resolves on the render
  // itself, and on a busy runner the 0 ms timer Testing Library waits on
  // before handing back can run before that task: read at once, the focus is
  // still where it was (on the dialog itself, after a reload).
  const focusLandsOn = (testId: string) => waitFor(() => expect(focused()).toBe(screen.getByTestId(testId)));
  // The focus is inside the dialog, on the heading of the step on screen.
  const expectOnHeading = (title: string) => {
    expect(panel().contains(focused())).toBe(true);
    expect(focused().tagName).toBe("H3");
    expect(focused().textContent).toBe(title);
  };
  // Presses a button the way a keyboard does: it has the focus first.
  const press = (el: HTMLElement) => {
    el.focus();
    fireEvent.click(el);
  };

  it("puts the focus on the new step's heading on every step change, forward and back", async () => {
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    press(screen.getByTestId("launchpad-next"));
    expectOnHeading("5 more steps");
    press(screen.getByTestId("launchpad-next"));
    expectOnHeading("Hook up your tools");
    press(screen.getByTestId("launchpad-next"));
    expectOnHeading("Set your ground rules");
    // Watch needs an answer first, so its Next is disabled: the focus must
    // not have stayed on it.
    press(screen.getByTestId("launchpad-next"));
    expectOnHeading("What should it keep an eye on?");
    expect((screen.getByTestId("launchpad-next") as HTMLButtonElement).disabled).toBe(true);
    press(screen.getByTestId("launchpad-back"));
    expectOnHeading("Set your ground rules");
    press(screen.getByTestId("launchpad-next"));
    fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
    press(screen.getByTestId("launchpad-next"));
    expectOnHeading("How often should it patrol?");
    press(screen.getByTestId("launchpad-next"));
    await screen.findByTestId("launchpad-step-launch");
    expectOnHeading("Ready for launch");
  });

  it("Change the rhythm puts the focus on the Rhythm step's heading", async () => {
    window.sessionStorage.setItem(
      progressItem(),
      JSON.stringify({ step: "launch", goals: ["inbox"], cron: "61 * * * *", timezone: "UTC" }),
    );
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-launch");
    press(screen.getByRole("button", { name: "Change the rhythm" }));
    expectOnHeading("How often should it patrol?");
  });

  it("gives the launch screen the focus, then Watch it work once the patrol is live", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    press(screen.getByTestId("launchpad-launch"));
    expect(focused()).toBe(screen.getByTestId("launchpad-launching"));
    await screen.findByTestId("launchpad-done");
    await focusLandsOn("launchpad-open");
  });

  it("keeps the focus in the dialog through a failed launch and the way back to the plan", async () => {
    const calls = mockApi({ tools: "fail" });
    await walkToLaunch(calls);
    press(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    expect(focused()).toBe(screen.getByTestId("launchpad-launching"));
    press(screen.getByRole("button", { name: "Back to the plan" }));
    await screen.findByTestId("launchpad-step-launch");
    expectOnHeading("Ready for launch");
  });

  it("opens Rhythm on the server's refusal of the schedule, moving the focus once", async () => {
    const calls = mockApi({ scheduleRefusal: "invalid chat schedule: invalid timezone" });
    await walkToLaunch(calls);
    press(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    const back = screen.getByRole("button", { name: "Back to the plan" });
    back.focus();
    // Every place the focus lands from here on.
    const landed: string[] = [];
    const onFocus = (e: FocusEvent) => {
      const el = e.target as HTMLElement;
      landed.push(el.dataset.testid ?? `${el.tagName} ${el.textContent}`);
    };
    document.addEventListener("focusin", onFocus);
    try {
      fireEvent.click(back);
      await screen.findByTestId("launchpad-step-schedule");
      await waitFor(() => expect(focused()).toBe(screen.getByTestId("launchpad-schedule-refusal")));
    } finally {
      document.removeEventListener("focusin", onFocus);
    }
    // On the refusal, which is read in full; not via Launch's heading first.
    expect(landed).toEqual(["launchpad-schedule-refusal"]);
  });

  it("gives the recovery screen the focus after a reload", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    await focusLandsOn("launchpad-launching");
  });

  it("makes the rhythm cards one radio group: one Tab stop, arrows, Home and End", async () => {
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "schedule", goals: ["inbox"], cron: "0 8 * * 1-5" }));
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    const group = await screen.findByRole("radiogroup", { name: "Patrol rhythm" });
    const radios = () => within(group).getAllByRole("radio");
    const checked = () => radios().findIndex((r) => r.getAttribute("aria-checked") === "true");
    const savedCron = () => (JSON.parse(window.sessionStorage.getItem(progressItem()) ?? "{}") as { cron?: string }).cron;
    expect(radios()).toHaveLength(6);
    expect(radios().map((r) => r.tabIndex)).toEqual([0, -1, -1, -1, -1, -1]);
    radios()[0].focus();
    fireEvent.keyDown(focused(), { key: "ArrowRight" });
    expect(focused()).toBe(radios()[1]);
    expect(checked()).toBe(1);
    expect(savedCron()).toBe("0 9,16 * * 1-5");
    fireEvent.keyDown(focused(), { key: "ArrowDown" });
    expect(checked()).toBe(2);
    fireEvent.keyDown(focused(), { key: "End" });
    expect(focused()).toBe(radios()[5]);
    expect(savedCron()).toBe("0 9 * * 1");
    fireEvent.keyDown(focused(), { key: "ArrowRight" });
    expect(focused()).toBe(radios()[0]);
    expect(checked()).toBe(0);
    fireEvent.keyDown(focused(), { key: "ArrowLeft" });
    expect(checked()).toBe(5);
    fireEvent.keyDown(focused(), { key: "Home" });
    expect(checked()).toBe(0);
    expect(radios().map((r) => r.tabIndex)).toEqual([0, -1, -1, -1, -1, -1]);
    // A custom schedule checks none; the first card is the Tab stop then.
    fireEvent.click(screen.getByTestId("launchpad-cadence-custom"));
    expect(checked()).toBe(-1);
    expect(radios().map((r) => r.tabIndex)).toEqual([0, -1, -1, -1, -1, -1]);
  });

  it("Change time zone puts the focus on the time zone field it opens", async () => {
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "schedule", goals: ["inbox"], cron: "0 8 * * 1-5" }));
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    press(await screen.findByRole("button", { name: "Change time zone" }));
    expect(focused()).toBe(screen.getByTestId("launchpad-schedule-timezone"));
  });

  it("keeps the focus on Save while a rule saves and after, and on Draft it with AI while it drafts", async () => {
    let release!: () => void;
    const calls = mockApi({ memoryPostGate: new Promise<void>((r) => (release = r)), hangDraft: true });
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "rules" }));
    render(<PatrolLaunchpad onClose={() => {}} />);
    fireEvent.change(await screen.findByTestId("launchpad-memory-input"), { target: { value: "Ask before pausing" } });
    const save = screen.getByTestId("launchpad-memory-add");
    press(save);
    // Busy: marked disabled, never natively, so it keeps the focus.
    await waitFor(() => expect(save.getAttribute("aria-disabled")).toBe("true"));
    expect(save.matches(":disabled")).toBe(false);
    expect(focused()).toBe(save);
    release();
    await waitFor(() => expect(calls.some((c) => c.url === "/api/memories/m1" && c.method === "PATCH")).toBe(true));
    // Saved, the box is empty: Save is still marked disabled, and still focused.
    await waitFor(() => expect(save.textContent).toBe("Save"));
    expect(save.getAttribute("aria-disabled")).toBe("true");
    expect(save.matches(":disabled")).toBe(false);
    expect(focused()).toBe(save);
    // A press with nothing to save sends nothing.
    fireEvent.click(save);
    expect(calls.filter((c) => c.url === "/api/memories" && c.method === "POST")).toHaveLength(1);

    next();
    fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
    next();
    next();
    await screen.findByTestId("launchpad-step-launch");
    const draft = await screen.findByTestId("launchpad-draft-ai");
    await waitFor(() => expect(draft.getAttribute("aria-disabled")).toBeNull());
    press(draft);
    expect(draft.textContent).toContain("Drafting…");
    expect(draft.getAttribute("aria-disabled")).toBe("true");
    expect(draft.matches(":disabled")).toBe(false);
    expect(focused()).toBe(draft);
    // A second press while it drafts asks for nothing more.
    fireEvent.click(draft);
    expect(calls.filter((c) => c.url === "/api/patrol-draft")).toHaveLength(1);
  });

  it("Rewrite from the plan puts the focus on the rewritten instructions", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    fireEvent.change(screen.getByTestId("launchpad-prompt"), { target: { value: "Just check deals." } });
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-goal-optimize"));
    next();
    next();
    press(screen.getByRole("button", { name: "Rewrite from the plan" }));
    expect(screen.queryByTestId("launchpad-prompt-stale")).toBeNull();
    expect(focused()).toBe(screen.getByTestId("launchpad-prompt"));
  });

  it("Try again on a failed memories load moves on to Draft it with AI once they load", async () => {
    const opts = { memoriesFail: true };
    mockApi(opts);
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "launch", goals: ["inbox"] }));
    render(<PatrolLaunchpad onClose={() => {}} />);
    const retry = within(await screen.findByTestId("launchpad-memories-failed")).getByRole("button", { name: "Try again" });
    opts.memoriesFail = false;
    press(retry);
    await waitFor(() => expect(screen.queryByTestId("launchpad-memories-failed")).toBeNull());
    expect(focused()).toBe(screen.getByTestId("launchpad-draft-ai"));
  });

  it("Rewrite from the plan by touch leaves the instructions unfocused, so no keyboard opens", async () => {
    const calls = mockApi();
    await walkToLaunch(calls);
    fireEvent.change(screen.getByTestId("launchpad-prompt"), { target: { value: "Just check deals." } });
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-goal-optimize"));
    next();
    next();
    input.touch = true;
    press(screen.getByRole("button", { name: "Rewrite from the plan" }));
    expect(screen.queryByTestId("launchpad-prompt-stale")).toBeNull();
    expect(focused()).not.toBe(screen.getByTestId("launchpad-prompt"));
    await waitFor(() => expectOnHeading("Ready for launch"));
  });

  it("puts the focus back without scrolling, and only when something was removed", async () => {
    mockApi();
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "tools" }));
    render(<PatrolLaunchpad onClose={() => {}} />);
    // The step as it stays, its tools listed: a list that lands later takes
    // the "Loading your tools…" line away, a removal of its own.
    await screen.findByTestId("launchpad-tool-gmail");
    // Changes the dialog and waits on a MutationObserver of its own: the await
    // resumes only after every observer of the change has run (DialogShell's,
    // the Launchpad's). All of it is microtasks, so no timer or frame comes
    // between. Never a timer: at the next frame DialogShell's own rescue
    // (focusRescue.ts) puts a focus left on the page back on the panel, and
    // on a busy runner that frame can come before a setTimeout(0).
    const change = (mutate: () => void) =>
      new Promise<void>((resolve) => {
        const seen = new MutationObserver(() => {
          seen.disconnect();
          resolve();
        });
        seen.observe(panel(), { childList: true, subtree: true });
        mutate();
      });
    // The focus on the page for another reason (a click on nothing in
    // particular): something added to the dialog does not move it.
    (document.activeElement as HTMLElement | null)?.blur();
    const extra = document.createElement("span");
    await change(() => panel().appendChild(extra));
    expect(document.activeElement).toBe(document.body);
    // Something removed does, without a scroll.
    const focus = vi.spyOn(HTMLElement.prototype, "focus");
    try {
      await change(() => extra.remove());
      expectOnHeading("Hook up your tools");
      expect(focus).toHaveBeenLastCalledWith({ preventScroll: true });
    } finally {
      focus.mockRestore();
    }
  });

  it("puts the focus back on the step when the control that had it goes away", async () => {
    // The connector that needed setting up is set up in another tab: its
    // "Set up" link, which had the focus, leaves the list on the refresh.
    mockApi({ alwaysOnLater: true });
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "tools" }));
    render(<PatrolLaunchpad onClose={() => {}} />);
    const setUp = await screen.findByRole("link", { name: /Set up/ });
    setUp.focus();
    fireEvent.focus(window);
    await waitFor(() => expect(screen.queryByRole("link", { name: /Set up/ })).toBeNull());
    await waitFor(() => expectOnHeading("Hook up your tools"));
  });
});

// ── QA #2102 (A8–A14): every Launchpad sentence is true and whole ──

describe("PatrolLaunchpad copy", () => {
  const gmailOnly = [{ name: "gmail", display_name: "Gmail", description: "Read and search mail", enabled: true }];
  const where = () => screen.getByTestId("launchpad-where").textContent ?? "";
  const doneText = async () => (await screen.findByTestId("launchpad-done")).parentElement?.textContent ?? "";
  // Each launch step's mark on the progress list: its check (done), its
  // warning sign (failed), or neither.
  const marks = () =>
    Object.fromEntries(
      [...screen.getByTestId("launchpad-launching").querySelectorAll("li")].map((li) => {
        const href = li.querySelector("use")?.getAttribute("href") ?? "";
        return [li.textContent ?? "", href.endsWith("#alert-triangle") ? "failed" : href.endsWith("#check") ? "done" : "-"];
      }),
    );
  const fromSaved = (saved: Record<string, unknown>) =>
    window.sessionStorage.setItem(progressItem(), JSON.stringify({ step: "launch", goals: ["inbox"], ...saved }));

  // A8: the Patrol bar sits above the composer, with Approval mode, Run now,
  // Pause/Resume and Hide. Removing a patrol is in Patrols & timers.
  it("names only what the Patrol bar has, where it is", async () => {
    const calls = mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    await screen.findByTestId("launchpad-step-welcome");
    const plan = where();
    expect(plan).toContain("in your chat list, with the Patrol bar above the composer to run or pause it.");
    cleanup();
    window.sessionStorage.clear();
    await walkToLaunch(calls);
    expect(where()).toContain("in your chat list as Deals & inbox patrol, with the Patrol bar above the composer to run or pause it.");
    for (const text of [plan, where()]) expect(text).not.toMatch(/stop|on top/i);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    const done = await doneText();
    expect(done).toContain(
      "pause it from the Patrol bar above the composer, remove it in Patrols & timers (More options → Patrol & schedule), or ask in the chat to change it.",
    );
    expect(done).not.toMatch(/stop it|at the top/i);
  });

  it("says to remove a patrol it could not stop in Patrols & timers, which has that control", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "s-1" }));
    mockApi({ chatReadFailures: 1 });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Back to the plan" }));
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe(
        "Couldn’t stop the half-launched patrol. Try again, or open the chat and remove it in Patrols & timers (More options → Patrol & schedule).",
      ),
    );
  });

  // The composer's clock is hidden on a phone while the Patrol bar shows; More
  // options → Patrol & schedule is there at every width. The success screen
  // names it with the labels the composer shows, in each language.
  it("points to Patrols & timers through More options, by the composer's own labels", async () => {
    const composer = readFileSync(join(import.meta.dirname ?? __dirname, "..", "chat/ui/Composer.tsx"), "utf8");
    expect(composer).toContain('aria-label={tr("More options")}');
    expect(composer).toContain('{tr("Patrol & schedule")}');
    for (const lang of ["es", "pt"] as const) {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { PatrolLaunchpad: Localized } = await import("./PatrolLaunchpad");
        mockApi();
        fromSaved({});
        render(<Localized onClose={() => {}} />);
        await screen.findByTestId("launchpad-step-launch");
        fireEvent.click(screen.getByTestId("launchpad-launch"));
        expect(await doneText()).toContain(
          `${translate(lang, "Patrols & timers")} (${translate(lang, "More options")} → ${translate(lang, "Patrol & schedule")})`,
        );
      } finally {
        cleanup();
        window.sessionStorage.clear();
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    }
  });

  // A9: whole sentences, so a translation can order and agree its words.
  it("counts tools in a whole phrase: 1 tool ready, 2 tools ready", async () => {
    mockApi({ servers: gmailOnly });
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    expect(await screen.findByText("1 tool ready")).toBeTruthy();
    expect(screen.getByTestId("launchpad-step-welcome").textContent).toContain(
      "A patrol is a check the assistant runs on a schedule, using your connected tools.",
    );
    cleanup();
    window.sessionStorage.clear();
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    expect(await screen.findByText("2 tools ready")).toBeTruthy();
  });

  for (const [lang, sentence, count, close, title] of [
    ["es", "Una patrulla es una comprobación que el asistente ejecuta", "1 herramienta disponible", "Cerrar el panel de inicio de patrullas", "Panel de inicio de patrullas"],
    ["pt", "Uma patrulha é uma verificação que o assistente executa", "1 ferramenta disponível", "Fechar o painel de lançamento de patrulhas", "Painel de lançamento de patrulhas"],
  ] as const) {
    it(`${lang}: the Plan is one sentence, the count agrees, and the close button names the dialog by its title`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { PatrolLaunchpad: Localized } = await import("./PatrolLaunchpad");
        mockApi({ servers: gmailOnly });
        render(<Localized onClose={() => {}} />);
        expect(screen.getByRole("heading", { level: 2 }).textContent).toBe(title);
        // The header's X and the scrim both carry it.
        expect(screen.getAllByRole("button", { name: close }).length).toBeGreaterThan(0);
        fireEvent.click(screen.getByTestId("launchpad-next"));
        expect(await screen.findByText(count)).toBeTruthy();
        expect(screen.getByTestId("launchpad-step-welcome").textContent).toContain(sentence);
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }

  it("says the final check, the paused draft and the first run in whole sentences", async () => {
    const calls = mockApi({ runNow: "fail" });
    await walkToLaunch(calls);
    expect(screen.getByTestId("launchpad-step-launch").textContent).toContain(
      "The patrol and its chat are only created when you press Launch patrol — the non-negotiable you saved on Ground rules is already in your memories.",
    );
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect((await screen.findByTestId("launchpad-first-run-refused")).textContent).toBe(
      "Deals & inbox patrol is armed, but its first check could not start right now — press Run now in the Patrol bar, or it runs at its next scheduled time.",
    );
    cleanup();
    window.sessionStorage.clear();
    mockApi({ memoriesFail: true });
    fromSaved({});
    render(<PatrolLaunchpad onClose={() => {}} />);
    expect((await screen.findByTestId("launchpad-memories-failed")).textContent).toContain(
      "Couldn’t load your memories, so Draft it with AI is paused (it must not contradict them).",
    );
  });

  // A11: once, in the person's language, and never the browser's own words.
  for (const [draft, reason] of [
    ["fail", "The assistant could not draft this patrol."],
    ["busy", "A draft is already being written; wait for it to finish."],
    ["drop", "Couldn’t ask the assistant for a draft. Check your connection and try again."],
    // A 200 whose body is not a draft: never the browser's JSON parse error.
    ["garbled", "The assistant could not draft this patrol."],
  ] as const) {
    it(`says why a draft failed once (${draft})`, async () => {
      mockApi({ draft });
      fromSaved({});
      render(<PatrolLaunchpad onClose={() => {}} />);
      await screen.findByTestId("launchpad-step-launch");
      await waitFor(() => expect(screen.getByTestId("launchpad-draft-ai").getAttribute("aria-disabled")).toBeNull());
      fireEvent.click(screen.getByTestId("launchpad-draft-ai"));
      expect((await screen.findByRole("alert")).textContent).toBe(`${reason} Your template draft is still here — it works as-is.`);
    });
  }

  // A12: the schedule reads as words in its sentence, and names its zone only
  // when it runs at a time of day (shared/lib/cadenceZone.ts).
  it("words a time-of-day schedule for its sentence, with the patrol's zone", async () => {
    mockApi();
    fromSaved({ cron: "0 8 * * 1-5", timezone: "Europe/Prague" });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-launch");
    expect(screen.getByTestId("launchpad-summary").textContent).toContain("At 8:00, Monday to Friday · Europe/Prague");
    expect((screen.getByTestId("launchpad-prompt") as HTMLTextAreaElement).value).toContain(
      "Schedule: At 8:00, Monday to Friday · Europe/Prague.",
    );
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    expect(await doneText()).toContain("After that it reports back at 8:00, Monday to Friday (Europe/Prague time). You’ll find it");
  });

  it("words an interval for its sentence, with no zone", async () => {
    mockApi();
    fromSaved({ cron: "0 * * * *", timezone: "Europe/Prague" });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-launch");
    const summary = screen.getByTestId("launchpad-summary").textContent ?? "";
    expect(summary).toContain("Every hour, around the clock");
    expect(summary).not.toContain("Europe/Prague");
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    const done = await doneText();
    expect(done).toContain("After that it reports back every hour, around the clock. You’ll find it");
    expect(done).not.toContain("Europe/Prague");
  });

  // QA #2102: a fresh install's catalog holds only the built-in image tool.
  it("says no tools are connected when only the built-in image tool is there, and still offers it", async () => {
    mockApi({
      servers: [{ name: "image_generation", display_name: "Image generation", description: "Make an image", enabled: false, status: "available" }],
    });
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    expect(await screen.findByText("0 tools ready")).toBeTruthy();
    next();
    await screen.findByTestId("launchpad-step-tools");
    expect(screen.getByText(/No tools are connected yet/)).toBeTruthy();
    expect(screen.getByTestId("launchpad-tool-image_generation")).toBeTruthy();
    expect((screen.getByTestId("launchpad-next") as HTMLButtonElement).disabled).toBe(false);
  });

  // A13: a catalog that could not be read is unknown, never "no tools".
  it("never reads a failed tools load as no tools", async () => {
    const calls = mockApi({ catalogFailures: 1 });
    render(<PatrolLaunchpad onClose={() => {}} />);
    next();
    expect(await screen.findByText("Couldn’t check tools")).toBeTruthy();
    expect(screen.getByTestId("launchpad-readiness").textContent).not.toMatch(/0 tools/);
    next();
    await screen.findByTestId("launchpad-step-tools");
    expect(screen.getByText(/Could not load your connectors/)).toBeTruthy();
    expect(screen.queryByText(/No tools are connected yet/)).toBeNull();
    for (let i = 0; i < 2; i++) next();
    fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
    next();
    next();
    await screen.findByTestId("launchpad-step-launch");
    const summary = screen.getByTestId("launchpad-summary").textContent ?? "";
    expect(summary).toContain("Couldn’t check your tools");
    expect(summary).not.toContain("Built-in tools only");
    // Back on Tools, Try again reads the list.
    for (let i = 0; i < 4; i++) fireEvent.click(screen.getByTestId("launchpad-back"));
    fireEvent.click(screen.getByTestId("launchpad-tools-retry"));
    expect(await screen.findByTestId("launchpad-tool-gmail")).toBeTruthy();
    expect(calls.filter((c) => c.url === "/api/mcp-servers")).toHaveLength(2);
  });

  // The draft is told which tools the patrol has; with the list unknown it
  // would be told "none", so it waits, as it does for the memories.
  it("pauses Draft it with AI while the tools are unknown, and its Try again reads them", async () => {
    const calls = mockApi({ catalogFailures: 1 });
    fromSaved({});
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-launch");
    const notice = await screen.findByTestId("launchpad-draft-tools-failed");
    expect(notice.textContent).toContain(
      "Couldn’t check your tools, so Draft it with AI is paused (it must know which tools this patrol can use).",
    );
    const draft = screen.getByTestId("launchpad-draft-ai");
    expect(draft.getAttribute("aria-disabled")).toBe("true");
    expect(draft.getAttribute("title")).toBe("Waiting for your tools, so the draft uses the ones this patrol has");
    fireEvent.click(draft);
    expect(calls.filter((c) => c.url === "/api/patrol-draft")).toHaveLength(0);
    const retry = within(notice).getByRole("button", { name: "Try again" });
    retry.focus();
    fireEvent.click(retry);
    await waitFor(() => expect(screen.queryByTestId("launchpad-draft-tools-failed")).toBeNull());
    await waitFor(() => expect(draft.getAttribute("aria-disabled")).toBeNull());
    expect(document.activeElement).toBe(draft);
    fireEvent.click(draft);
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/patrol-draft")).toHaveLength(1));
    expect(calls.find((c) => c.url === "/api/patrol-draft")?.body).toMatchObject({
      connectors: expect.arrayContaining([expect.objectContaining({ name: "Gmail" })]),
    });
  });

  it("names no tool a check uses or needs while the tools are unknown", async () => {
    const calls = mockApi({ catalogFailures: 1 });
    fromSaved({ step: "watch" });
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-watch");
    await waitFor(() => expect(calls.filter((c) => c.url === "/api/mcp-servers")).toHaveLength(1));
    const cards = [...document.querySelectorAll<HTMLElement>('[data-testid^="launchpad-goal-"]')];
    expect(cards.length).toBeGreaterThan(3);
    await waitFor(() => {
      for (const card of cards) expect(card.textContent, card.dataset.testid).not.toMatch(/Needs |Uses /);
    });
    cleanup();
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByTestId("launchpad-step-watch");
    await waitFor(() => expect(screen.getByTestId("launchpad-goal-inbox").textContent).toContain("Uses Gmail"));
  });

  // A14: the recovery screen after a reload marks the step that failed.
  it("after a reload, marks the step the launch stopped at", async () => {
    const calls = mockApi({ scheduleRefusal: "over the cap" });
    await walkToLaunch(calls);
    fireEvent.click(screen.getByTestId("launchpad-launch"));
    await screen.findByRole("alert");
    expect(marks()).toEqual({
      "Opening the patrol chat": "done",
      "Switching on your tools": "done",
      "Arming the schedule": "failed",
      "Starting the first check": "-",
    });
    expect(JSON.parse(window.sessionStorage.getItem(recoveryItem()) ?? "{}")).toMatchObject({ conversationId: "conv-9", phase: "schedule" });
    cleanup(); // the reload
    render(<PatrolLaunchpad onClose={() => {}} />);
    expect((await screen.findByRole("alert")).textContent).toContain("Your last launch didn’t finish");
    expect(marks()["Arming the schedule"]).toBe("failed");
    expect(marks()["Switching on your tools"]).toBe("done");
  });

  it("after a reload, still marks a launch saved without its step by an older build", async () => {
    window.sessionStorage.setItem(recoveryItem(), JSON.stringify({ conversationId: "conv-9", scheduleId: "" }));
    mockApi();
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    expect(marks()["Switching on your tools"]).toBe("failed");
    cleanup();
    window.sessionStorage.setItem(
      recoveryItem(),
      JSON.stringify({ conversationId: "", scheduleId: "", pendingCreate: { body: { title: "P", client_request_id: "launchpad-k" } }, phase: "bogus" }),
    );
    render(<PatrolLaunchpad onClose={() => {}} />);
    await screen.findByRole("alert");
    expect(marks()["Opening the patrol chat"]).toBe("failed");
  });

  // The mechanical half: every Launchpad string, in every language, against
  // the classes of mistake QA #2102 found.
  describe("catalog", () => {
    const sources = ["launchpad/PatrolLaunchpad.tsx", "launchpad/launchpadModel.ts", "patrols/PatrolsView.tsx"].map((f) =>
      readFileSync(join(import.meta.dirname ?? __dirname, "..", f), "utf8"),
    );
    const launchpadKeys = sources.slice(0, 2).flatMap((src) =>
      [...src.matchAll(/\b(?:tr|rich)\(\s*"((?:[^"\\]|\\.)*)"/g)].map((m) => JSON.parse(`"${m[1]}"`) as string),
    );
    const catalogs = { es: es as Record<string, string>, pt: pt as Record<string, string> };

    // Every other source of the app, for the catalog entries it uses.
    const appDir = join(import.meta.dirname ?? __dirname, "..");
    const appSources = (readdirSync(appDir, { recursive: true }) as string[])
      .filter((f) => /\.tsx?$/.test(f) && !/\.test\.tsx?$/.test(f))
      .map((f) => readFileSync(join(appDir, f), "utf8"))
      .join("\n");

    it("never says the Patrol bar is on top, or that it stops a patrol", () => {
      const bar = sources.flatMap((src) =>
        [...src.matchAll(/\b(?:tr|rich)\(\s*"((?:[^"\\]|\\.)*Patrol bar(?:[^"\\]|\\.)*)"/g)].map((m) => m[1]),
      );
      expect(bar.length).toBeGreaterThan(3);
      // The catalogs too: an entry no source uses any more is still a claim
      // a translator reads and a later string may reuse.
      for (const text of [...bar, ...Object.keys(es).filter((k) => k.includes("Patrol bar"))]) {
        expect(text, text).not.toMatch(/Patrol bar (on top|at the top)|stop it from the Patrol bar|pause or stop/i);
      }
    });

    it("keeps no catalog entry about the Patrol bar that no source uses", () => {
      for (const [lang, catalog] of Object.entries(catalogs)) {
        const unused = Object.keys(catalog).filter((k) => k.includes("Patrol bar") && !appSources.includes(k));
        expect(unused, lang).toEqual([]);
      }
    });

    it("sends no one to the composer's clock, which a phone hides while the Patrol bar shows", () => {
      for (const src of sources) expect(src).not.toMatch(/clock on the composer toolbar/);
      expect(Object.keys(es).filter((k) => /clock on the composer toolbar/.test(k))).toEqual([]);
    });

    it("calls the Launchpad by its name everywhere, in every language", () => {
      expect(Object.keys(es).filter((k) => /patrol wizard/i.test(k))).toEqual([]);
      for (const [lang, catalog] of Object.entries(catalogs)) {
        const wrong = Object.entries(catalog).filter(([, v]) => /asistente de patrullas|assistente de patrulhas/i.test(v));
        expect(wrong, lang).toEqual([]);
      }
    });

    it("es/pt name the Launchpad, its launch button and the Patrol bar as the screen does", () => {
      expect(launchpadKeys.length).toBeGreaterThan(100);
      for (const key of launchpadKeys) {
        for (const [lang, catalog] of Object.entries(catalogs)) {
          const value = catalog[key] ?? "";
          // The dialog is the "Panel de inicio" / "Painel de lançamento", not
          // the "asistente" (in this app, the AI assistant).
          expect(value, `${lang}: ${key}`).not.toMatch(/asistente de patrullas|assistente de patrulhas|Este (asistente|assistente) (solo|apenas)/);
          // The bar is "barra de Patrulla" / "barra de Patrulha", as in the guide.
          expect(value, `${lang}: ${key}`).not.toMatch(/barra d[ae] patrul/);
          // es launches with "Iniciar patrulla", so never "lanzar".
          if (lang === "es") expect(value, key).not.toMatch(/lanz/i);
        }
      }
      expect(translate("es", "Launch patrol")).toBe("Iniciar patrulla");
    });
  });
});

// FU-15 (QA #2102): the plan said "Five steps, about two minutes" and
// numbered its list 1 to 5 while the counter beside Next said "Step 2 of 7",
// and then "Step 3 of 7" on the step the plan had called 1. The plan's
// heading and numbers now come from the counter's own list (STEPS), so they
// are read off the counter here rather than written down twice.
describe("PatrolLaunchpad plan and step counter", () => {
  // "Step 2 of 7", "Paso 2 de 7", "Passo 2 de 7": the step and the total.
  const counter = () => {
    const text = screen.getByTestId("launchpad-step-counter").textContent ?? "";
    const [here, total] = (text.match(/\d+/g) ?? []).map(Number);
    return { here, total };
  };
  // The plan's list as shown: each step's id and the number in front of it.
  const listed = () =>
    screen.getAllByTestId("launchpad-plan-step").map((li) => ({
      id: li.getAttribute("data-step") ?? "",
      number: Number(/^(\d+)\./.exec(li.querySelector("p")?.textContent ?? "")?.[1]),
    }));
  const range = (from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => from + i);
  const planHeading = () => within(screen.getByTestId("launchpad-step-welcome")).getByRole("heading", { level: 3 }).textContent;

  for (const launchedBefore of [false, true]) {
    it(`${launchedBefore ? "another patrol" : "a first patrol"}: the plan counts and numbers the steps the counter counts, and each is the step it names`, async () => {
      if (launchedBefore) window.localStorage.setItem(LAUNCHPAD_LAUNCHED_ITEM, "1");
      mockApi();
      render(<PatrolLaunchpad onClose={() => {}} />);
      next();
      await screen.findByTestId("launchpad-step-welcome");
      const { here, total } = counter();
      expect([here, total]).toEqual([2, 7]);
      expect(within(screen.getByTestId("launchpad-step-welcome")).getByText(launchedBefore ? "Another patrol" : "Here’s the plan")).toBeTruthy();
      // The heading counts what is left after this step, and promises no time.
      expect(planHeading()).toBe(`${total - here} more steps`);
      expect(planHeading()).toBe("5 more steps");
      expect(screen.getByTestId("patrol-launchpad").textContent).not.toMatch(/minute/i);
      // The list runs from the next step to the last, as the counter numbers them.
      const plan = listed();
      expect(plan.map((s) => s.number)).toEqual(range(here + 1, total));
      expect(plan.map((s) => s.id)).toEqual(["tools", "rules", "watch", "schedule", "launch"]);
      // Walking on, each step the plan named comes up under the number it gave it.
      for (const step of plan) {
        if (step.id === "schedule") fireEvent.click(screen.getByTestId("launchpad-goal-inbox"));
        next();
        await screen.findByTestId(`launchpad-step-${step.id}`);
        expect(counter()).toEqual({ here: step.number, total });
      }
    });
  }

  for (const [lang, heading, step] of [
    ["es", "5 pasos más", "Paso 2 de 7"],
    ["pt", "Mais 5 passos", "Passo 2 de 7"],
  ] as const) {
    it(`${lang}: the plan's heading and numbers agree with the counter, in the language's own word order`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { PatrolLaunchpad: Localized } = await import("./PatrolLaunchpad");
        mockApi();
        render(<Localized onClose={() => {}} />);
        fireEvent.click(screen.getByTestId("launchpad-next"));
        await screen.findByTestId("launchpad-step-welcome");
        expect(screen.getByTestId("launchpad-step-counter").textContent).toBe(step);
        const { here, total } = counter();
        expect(planHeading()).toBe(translate(lang, "{0} more steps", [total - here]));
        expect(planHeading()).toBe(heading);
        expect(listed().map((s) => s.number)).toEqual(range(here + 1, total));
        expect(screen.getByTestId("patrol-launchpad").textContent).not.toMatch(/minut/i);
        // One step left reads in the singular.
        expect(translate(lang, "{0} more step", [1])).toBe(lang === "es" ? "1 paso más" : "Mais 1 passo");
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});
