import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import AdminChatsPage, { formatRunTime, lineDiff, type AdminChat, type AdminPatrol } from "./page";
import { toRows } from "./AdminTranscript";
import { mergeLatest } from "./ChatDetail";
import { DIFF_PREVIEW_LINES } from "./PatrolPanel";
import { attentionLabel, initials, type AdminNote, type ChatOverview } from "./api";
import { jsonResponse } from "@/test/fetch";
import { translate } from "@/app/lib/i18n";
import { expectKeptAcrossTabSwitch, openTab } from "@/test/tabSwitch";
import { useBrowserLocale } from "@/test/browserLocale";

// Settings → Admin → Chats (ADR-0115, ADR-0117): the overview that says who
// needs help (counts, people, filters), one chat opened from it (the
// conversation as its owner sees it, the pinned note, a message followed to
// the turn's end), and the patrol, settings and delete panels with the
// compare-and-swap values the page read.

// A stand-in for the in-house router: the query string is the page's only
// navigation state (?chat=<id>).
const nav = vi.hoisted(() => {
  let search = "";
  const listeners = new Set<() => void>();
  return {
    get: () => search,
    set: (next: string) => {
      search = next;
      for (const l of listeners) l();
    },
    subscribe: (l: () => void) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
  };
});

vi.mock("@/app/lib/navigation", async () => {
  const { useSyncExternalStore } = await import("react");
  const router = {
    push: (href: string) => nav.set(href.includes("?") ? href.slice(href.indexOf("?")) : ""),
    replace: vi.fn(),
  };
  return {
    useRouter: () => router,
    useSearch: () => useSyncExternalStore(nav.subscribe, nav.get, nav.get),
  };
});

vi.mock("../../useIsAdmin", () => ({
  useIsAdmin: () => "admin",
  retryAdminProbe: () => Promise.resolve("admin"),
}));

const NOW = Math.floor(Date.now() / 1000);

// QA #2102 follow-up: the server's check of an administrator's schedule edit
// read in English inside a Spanish or Portuguese sentence (the cron parser's
// own "end of range (61) above maximum (59): 61"). The store now words it
// itself, and the editor shows it in the page's language.
const OUT_OF_RANGE_CRON = "61 * * * *";
const OUT_OF_RANGE_REFUSAL =
  'invalid chat schedule: invalid cron expression "61 * * * *": the minute field allows 0 to 59; 61 is out of range';

const CHAT: AdminChat = {
  id: "dfe4adc7-6fd8-43cf-829c-0c723b2d42e6",
  title: "Pre-Loaded Opti Workbench",
  owner_email: "owner@client.example",
  model: "provider/model",
  approval_mode: "auto",
  persona: "victoria",
  lockdown: false,
  archived: false,
  multiplayer: false,
  team_shared: false,
  created_at: NOW - 86400,
  updated_at: NOW - 60,
  active_patrols: 1,
  pending_approvals: 0,
  queued_inputs: 0,
  turn_running: false,
};

const OVERVIEW: ChatOverview = {
  chats: 1,
  attention: 0,
  running: 0,
  patrols: 1,
  noted: 0,
  cards_waiting: 0,
  archived: 2,
  deleted: 1,
  people: [{ email: CHAT.owner_email, chats: 1, attention: 0, running: 0, patrols: 1, noted: 0, cards_waiting: 0, last_active: NOW - 60 }],
};

const PATROL: AdminPatrol = {
  id: "5ee926c2-1f76-4221-b7a7-45a23b547742",
  title: "Morning sweep",
  prompt: "13. LOGGING\n- Offer a memory card.",
  prompt_sha256: "abc123",
  cron: "30 6 * * 1-5",
  timezone: "America/New_York",
  status: "active",
  next_run_at: NOW + 3600,
  user_email: "owner@client.example",
  fire_in_flight: false,
  def_version: 4,
};

type Call = { url: string; method: string; body?: unknown };
let calls: Call[];
let requestPolls: unknown[];
let note: AdminNote | null;
let detailChat: AdminChat;
let purged: boolean;
// When set, the chat's detail keeps answering with this note: a re-read that
// has not caught up with a write yet.
let laggingNote: AdminNote | null | undefined;
let overviewNow: ChatOverview;
let patrolNow: AdminPatrol;
// What the chat's PATCH answers: by default the chat, at once.
let patchAnswer: { status: number; body: unknown } | undefined;
// When set, a note write waits for it before it is answered.
let holdNoteWrite: Promise<void> | undefined;
// When set, a new request (a message, a transfer…) waits for it before it is answered.
let holdRequest: Promise<void> | undefined;
// When set, a read of the chat waits for it before it is answered.
let holdDetail: Promise<void> | undefined;
// When set, a patrol change (not a dry run) waits for it before it is answered.
let holdPatrolPatch: Promise<void> | undefined;
// While set, a check of a recorded request waits for it.
let holdPoll: Promise<void> | undefined;
// While set, a check of a recorded request is refused.
let pollFails = false;
// When set, a change of the chat's settings, or a notice, waits for it before it is answered.
let holdChatPatch: Promise<void> | undefined;
// Entries the chat's history lists after its two messages.
let moreHistory: unknown[];

beforeEach(() => {
  moreHistory = [];
  calls = [];
  requestPolls = [];
  note = null;
  detailChat = CHAT;
  purged = false;
  laggingNote = undefined;
  overviewNow = OVERVIEW;
  patrolNow = PATROL;
  patchAnswer = undefined;
  holdNoteWrite = undefined;
  holdRequest = undefined;
  holdDetail = undefined;
  holdPatrolPatch = undefined;
  holdPoll = undefined;
  pollFails = false;
  holdChatPatch = undefined;
  nav.set("");
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      if (url.startsWith("/api/admin/chat-overview")) return jsonResponse({ overview: overviewNow });
      if (url.startsWith("/api/admin/chats?")) return jsonResponse({ chats: [CHAT] });
      if (url.endsWith("/note") && method === "PUT") {
        if (holdNoteWrite) await holdNoteWrite;
        // As the server does: a write made from another version is refused.
        const sent = JSON.parse(String(init?.body)) as { expect_version?: number };
        if (sent.expect_version !== undefined && sent.expect_version !== (note?.version ?? 0)) {
          return new Response("the pinned note changed since you opened it; reload and edit again", { status: 409 });
        }
        note = { text: (JSON.parse(String(init?.body)) as { text: string }).text, author: "admin@x", via: "web", created_at: NOW, updated_at: NOW, version: (note?.version ?? 40) + 1 };
        return jsonResponse({ note });
      }
      if (url.includes("/note?expect_version=") && method === "DELETE") {
        note = null;
        return jsonResponse(null, 204);
      }
      if (purged && url.startsWith(`/api/admin/chats/${CHAT.id}`) && method === "GET") return new Response("not found", { status: 404 });
      if (url.includes("/history")) {
        return jsonResponse({
          entries: [
            { id: 1, created_at: NOW - 100, role: "user", type: "text", text: "what did we do on Acme?" },
            { id: 2, created_at: NOW - 90, role: "user", type: "text", kind: "admin_message", sender: "robbie@ops", text: "Publish the log." },
            ...moreHistory,
          ],
        });
      }
      if ((url === `/api/admin/chats/${CHAT.id}` || url === "/api/admin/chats/c-other") && method === "GET") {
        if (holdDetail) await holdDetail;
        return jsonResponse({
          chat: url.endsWith("/c-other") ? { ...detailChat, id: "c-other", title: "Another chat" } : detailChat,
          patrols: [patrolNow],
          queue: [],
          actions: [{ id: 7, created_at: NOW - 30, actor: "robbie@ops", via: "cli", action: "request_message", reason: "seed the shared log" }],
          pending_cards:
            detailChat.pending_approvals > 0
              ? [{ id: "ap-1", tool: "send_email", for_email: CHAT.owner_email, created_at: NOW - 3 * 3600, expires_at: NOW + 3600 }]
              : [],
          note: laggingNote === undefined ? note : laggingNote,
        });
      }
      if (url.endsWith("/requests") && method === "POST") {
        if (holdRequest) await holdRequest;
        if ((JSON.parse(String(init?.body)) as { kind: string }).kind === "purge") purged = true;
        return jsonResponse({ request: { id: "req-1", kind: "message", state: "done", input_state: "queued" } }, 202);
      }
      if (url.startsWith("/api/admin/chat-requests/")) {
        if (holdPoll) await holdPoll;
        if (pollFails) return new Response("", { status: 500 });
        return jsonResponse({ request: requestPolls.shift() ?? { id: "req-1", kind: "message", state: "done", input_state: "completed" } });
      }
      if (url.endsWith("/notice") && method === "POST") {
        if (holdChatPatch) await holdChatPatch;
        return jsonResponse({ ok: true });
      }
      if (url === `/api/admin/chats/${CHAT.id}` && method === "PATCH") {
        if (holdChatPatch) await holdChatPatch;
        if (patchAnswer) return jsonResponse(patchAnswer.body, patchAnswer.status);
        return jsonResponse({ chat: CHAT });
      }
      if (url.startsWith("/api/admin/patrols/") && method === "PATCH") {
        const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {};
        if (body.cron === OUT_OF_RANGE_CRON) {
          // As http.Error writes it: the store's refusal, then a newline.
          return new Response(`${OUT_OF_RANGE_REFUSAL}\n`, { status: 400, headers: { "Content-Type": "text/plain; charset=utf-8" } });
        }
        if (typeof body.cron === "string" && body.cron.split(" ").length !== 5) {
          return new Response("invalid chat schedule: invalid cron expression", { status: 400 });
        }
        if (holdPatrolPatch && !body.dry_run) await holdPatrolPatch;
        if (body.dry_run) {
          const cron = body.cron as string;
          return jsonResponse({
            patrol: PATROL,
            preview: { ...PATROL, cron, timezone: body.timezone },
            changed: cron !== PATROL.cron || body.timezone !== PATROL.timezone,
            // Sat 2026-11-21 and Sun 2026-11-22, 06:30 in New York (EST).
            next_runs: [1795779000, 1795865400],
          });
        }
        // The change lands as the server makes it: a new prompt gets a new
        // sha256, and every change of the definition bumps def_version. (No
        // compare-and-swap here: the tests check what was sent.)
        if (typeof body.prompt === "string") {
          const version = patrolNow.def_version + 1;
          patrolNow = { ...patrolNow, prompt: body.prompt.trim(), prompt_sha256: `sha-${version}`, def_version: version };
        } else if (typeof body.cron === "string") {
          patrolNow = { ...patrolNow, cron: body.cron, timezone: String(body.timezone), def_version: patrolNow.def_version + 1 };
        } else if (typeof body.status === "string") {
          patrolNow = { ...patrolNow, status: body.status };
        }
        return jsonResponse({ patrol: { ...patrolNow } });
      }
      return new Response("not found", { status: 404 });
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function openChat(tab?: "patrols" | "settings" | "activity") {
  render(<AdminChatsPage />);
  // One person in view: their chats are listed without a click.
  const row = await screen.findByRole("button", { name: /Pre-Loaded Opti Workbench/ });
  fireEvent.click(row);
  await screen.findByTestId("admin-chat-panel");
  if (tab) fireEvent.click(screen.getByTestId(`admin-tab-${tab}`));
}

describe("overview", () => {
  it("counts the workspace's chats and groups them by person", async () => {
    render(<AdminChatsPage />);
    const person = await screen.findByTestId("admin-person");
    expect(person.textContent).toContain("owner@client.example");
    expect(person.textContent).toContain("1 with patrols");
    expect(screen.getByTestId("tile-patrols").textContent).toContain("1");
    expect(calls.some((c) => c.url.startsWith("/api/admin/chat-overview") && c.url.includes("active_days=30"))).toBe(true);
    // Their chats are read with the owner as the filter.
    await screen.findByTestId("admin-chat-row");
    expect(calls.some((c) => c.url.startsWith("/api/admin/chats?") && c.url.includes("owner=owner%40client.example"))).toBe(true);
  });

  it("narrows to a state from a tile, and to the recycle bin from its chip", async () => {
    render(<AdminChatsPage />);
    await screen.findByTestId("admin-person");
    const tile = screen.getByTestId("tile-patrols");
    fireEvent.click(tile);
    expect(tile.getAttribute("aria-pressed")).toBe("true");
    await waitFor(() => expect(calls.some((c) => c.url.startsWith("/api/admin/chats?") && c.url.includes("state=patrols"))).toBe(true));
    // A state nobody is in says so instead of listing nothing.
    fireEvent.click(screen.getByTestId("tile-attention"));
    expect(await screen.findByText(/Nobody is stuck/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Recycle bin/ }));
    await waitFor(() => expect(calls.some((c) => c.url.startsWith("/api/admin/chats?") && c.url.includes("deleted=1"))).toBe(true));
    // The bin is a flat list: grouping by person is not offered there.
    expect(screen.queryByRole("group", { name: "Group by" })).toBeNull();
  });

  it("says when the people list is cut short", async () => {
    overviewNow = { ...OVERVIEW, people_truncated: true };
    render(<AdminChatsPage />);
    expect((await screen.findByTestId("admin-people-truncated")).textContent).toContain("Only the first 1 people are listed");
  });

  it("re-reads the chat rows when the overview is re-read", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    render(<AdminChatsPage />);
    await screen.findByTestId("admin-chat-row");
    const reads = () => calls.filter((c) => c.url.startsWith("/api/admin/chats?")).length;
    const before = reads();
    await vi.advanceTimersByTimeAsync(31_000);
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
  });

  it("keeps the person it unfolded while All chats, Archived or the Recycle bin is shown instead", async () => {
    const other = { ...OVERVIEW.people[0], email: "second@client.example" };
    overviewNow = { ...OVERVIEW, chats: 2, people: [OVERVIEW.people[0], other] };
    render(<AdminChatsPage />);
    await waitFor(() => expect(screen.getAllByTestId("admin-person")).toHaveLength(2));
    const second = () => screen.getAllByTestId("admin-person")[1];
    fireEvent.click(second());
    expect(second().getAttribute("aria-expanded")).toBe("true");
    // All chats and the Archived chip replace the list of people.
    fireEvent.click(screen.getByRole("button", { name: "All chats" }));
    await waitFor(() => expect(screen.queryByTestId("admin-person")).toBeNull());
    fireEvent.click(screen.getByRole("button", { name: "By person" }));
    expect(second().getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: /Archived/ }));
    await waitFor(() => expect(screen.queryByTestId("admin-person")).toBeNull());
    fireEvent.click(screen.getByRole("button", { name: /Open chats/ }));
    expect(second().getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: /Recycle bin/ }));
    await waitFor(() => expect(screen.queryByTestId("admin-person")).toBeNull());
    fireEvent.click(screen.getByRole("button", { name: /Open chats/ }));
    expect(second().getAttribute("aria-expanded")).toBe("true");
    expect(screen.getAllByTestId("admin-person")[0].getAttribute("aria-expanded")).toBe("false");
  });

  it("keeps its filters behind an open chat", async () => {
    await openChat();
    fireEvent.click(screen.getByTestId("admin-chat-back"));
    await waitFor(() => expect(screen.queryByTestId("admin-chat-panel")).toBeNull());
    expect(screen.getByTestId("admin-person")).toBeTruthy();
  });
});

describe("a chat", () => {
  it("shows the conversation as its owner sees it, read-only", async () => {
    await openChat();
    const transcript = await screen.findByTestId("admin-chat-transcript");
    expect(transcript.textContent).toContain("what did we do on Acme?");
    // An administrator's message is labelled as theirs, as in the chat.
    expect(screen.getByTestId("admin-message-notice").textContent).toContain("robbie@ops");
    expect(screen.getByText(/As owner@client.example sees it · read-only/)).toBeTruthy();
    // Entries are asked for whole enough to read, and can include tool calls.
    expect(calls.some((c) => c.url.includes("/history?") && c.url.includes("max_chars=20000") && !c.url.includes("tools=1"))).toBe(true);
    fireEvent.click(screen.getByTestId("admin-chat-tools"));
    await waitFor(() => expect(calls.some((c) => c.url.includes("/history?") && c.url.includes("tools=1"))).toBe(true));
  });

  it("keeps the waiting time current while the chat stays open", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    detailChat = { ...CHAT, pending_approvals: 1, waiting_since: NOW - 3 * 3600, attention: ["cards_waiting"] };
    await openChat();
    const callout = await screen.findByTestId("admin-chat-attention");
    expect(callout.textContent).toContain("waiting 3h");
    await vi.advanceTimersByTimeAsync(2 * 3600 * 1000 + 60_000);
    await waitFor(() => expect(callout.textContent).toContain("waiting 5h"));
  });

  it("says what the owner is stuck behind", async () => {
    detailChat = { ...CHAT, pending_approvals: 1, waiting_since: NOW - 3 * 3600, attention: ["cards_waiting"] };
    await openChat();
    const callout = await screen.findByTestId("admin-chat-attention");
    expect(callout.textContent).toContain("Waiting on owner@client.example");
    expect(callout.textContent).toContain("send_email");
    expect(callout.textContent).toContain("waiting 3h");
  });

  it("pins a note, shows it unacknowledged, and unpins it on a second click", async () => {
    await openChat();
    const pin = screen.getByTestId("admin-note-pin") as HTMLButtonElement;
    expect(pin.disabled).toBe(true);
    fireEvent.change(screen.getByTestId("admin-note-text"), { target: { value: "  Approve the card under the last reply.  " } });
    expect(pin.disabled).toBe(false);
    fireEvent.click(pin);
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    const put = calls.find((c) => c.method === "PUT");
    expect(put?.url).toBe(`/api/admin/chats/${CHAT.id}/note`);
    // Sent with the version it was written against (none pinned), so a note
    // another administrator pinned meanwhile is not silently replaced.
    expect(put?.body).toEqual({ text: "Approve the card under the last reply.", expect_version: 0 });
    const card = await screen.findByTestId("admin-pinned-note");
    expect(card.textContent).toContain("Approve the card under the last reply.");
    expect(screen.getByTestId("admin-note-unseen")).toBeTruthy();

    const unpin = await screen.findByTestId("admin-note-unpin");
    fireEvent.click(unpin);
    expect(calls.some((c) => c.method === "DELETE")).toBe(false); // armed, not fired
    fireEvent.click(unpin);
    // The unpin names the note it is removing, so a replacement is not what goes.
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url.endsWith("/note?expect_version=41"))).toBe(true));
    await waitFor(() => expect(screen.queryByTestId("admin-pinned-note")).toBeNull());
  });

  it("keeps its own saved note while the chat it was read from is still the older one", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    note = { text: "First.", author: "admin@x", via: "web", created_at: NOW - 600, updated_at: NOW - 600, version: 3 };
    await openChat();
    const box = (await screen.findByTestId("admin-note-text")) as HTMLTextAreaElement;
    fireEvent.change(box, { target: { value: "Second." } });
    // The save is answered, but the re-reads of the chat have not caught up:
    // the view still holds the note as it was before the save.
    laggingNote = note;
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    expect(await screen.findByText("Note updated. It shows as new in the chat.")).toBeTruthy();
    expect(box.value).toBe("Second.");
    expect(screen.queryByTestId("admin-note-stale")).toBeNull();
    // Unpinning then names the note that was just saved, not the older one.
    const unpin = screen.getByTestId("admin-note-unpin");
    fireEvent.click(unpin);
    fireEvent.click(unpin);
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url.endsWith("/note?expect_version=4"))).toBe(true));
  });

  it("Edit on the pinned note opens the note form, from a message being written too, with the cursor in it", async () => {
    note = { text: "First.", author: "admin@x", via: "web", created_at: NOW - 600, updated_at: NOW - 600, version: 3 };
    await openChat();
    await screen.findByTestId("admin-note-text");
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    fireEvent.click(within(screen.getByTestId("admin-pinned-note")).getByRole("button", { name: "Edit" }));
    expect(screen.getByTestId("step-in-note").closest("[hidden]")).toBeNull();
    expect(document.activeElement).toBe(screen.getByTestId("admin-note-text"));
  });

  it("says how many more cards are waiting than it lists", async () => {
    detailChat = { ...CHAT, pending_approvals: 60, attention: ["cards_waiting"], waiting_since: NOW - 3 * 3600 };
    await openChat();
    expect((await screen.findByTestId("attention-more-cards")).textContent).toBe("These are the 1 that have waited longest; 59 more are waiting.");
  });

  it("keeps a draft when another administrator changes the note, warns, and saves against the version it started from", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    note = { text: "First.", author: "admin@x", via: "web", created_at: NOW - 600, updated_at: NOW - 600, version: 3 };
    await openChat();
    const box = (await screen.findByTestId("admin-note-text")) as HTMLTextAreaElement;
    expect(box.value).toBe("First.");
    fireEvent.change(box, { target: { value: "First, with my addition." } });

    // Someone else replaces the note; the view's own refresh brings it in.
    note = { text: "Theirs.", author: "other@x", via: "cli", created_at: NOW - 600, updated_at: NOW - 5, version: 4 };
    await vi.advanceTimersByTimeAsync(9000);
    expect(await screen.findByTestId("admin-note-stale")).toBeTruthy();
    expect(box.value).toBe("First, with my addition."); // the draft is kept

    // Saving sends the version the draft was made from; the server refuses it.
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ text: "First, with my addition.", expect_version: 3 });
    expect(await screen.findByText(/the pinned note changed since you opened it/)).toBeTruthy();
    expect(box.value).toBe("First, with my addition.");

    // Starting over takes the current note.
    fireEvent.click(screen.getByRole("button", { name: "Start from the current note" }));
    expect(box.value).toBe("Theirs.");
    expect(screen.queryByTestId("admin-note-stale")).toBeNull();
  });

  it("follows the note when nothing has been typed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat();
    const box = (await screen.findByTestId("admin-note-text")) as HTMLTextAreaElement;
    expect(box.value).toBe("");
    note = { text: "Pinned from the CLI.", author: "ops@x", via: "cli", created_at: NOW, updated_at: NOW, version: 9 };
    await vi.advanceTimersByTimeAsync(9000);
    await waitFor(() => expect(box.value).toBe("Pinned from the CLI."));
    expect(screen.queryByTestId("admin-note-stale")).toBeNull();
  });

  it("shows who acknowledged the note", async () => {
    note = { text: "Welcome.", author: "admin@x", via: "web", created_at: NOW - 600, updated_at: NOW - 600, version: 2, seen_at: NOW - 60, seen_by: "owner@client.example" };
    await openChat();
    expect((await screen.findByTestId("admin-note-seen")).textContent).toContain("Seen by owner@client.example");
  });

  it("sends a message with a reason and follows it to the end of the turn", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat();
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    const send = screen.getByRole("button", { name: "Send message" }) as HTMLButtonElement;
    fireEvent.change(screen.getByTestId("admin-chat-message"), { target: { value: "Publish the team log." } });
    expect(send.disabled).toBe(true); // no reason yet
    fireEvent.change(screen.getByTestId("admin-chat-reason"), { target: { value: "seed the shared log" } });
    expect(send.disabled).toBe(false);
    requestPolls = [{ id: "req-1", kind: "message", state: "done", input_state: "running" }];
    fireEvent.click(send);
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/requests"))).toBe(true));
    const post = calls.find((c) => c.url.endsWith("/requests"));
    expect(post?.body).toEqual({ kind: "message", message: "Publish the team log.", reason: "seed the shared log" });
    expect(await screen.findByText(/Queued in the chat/)).toBeTruthy();
    await vi.advanceTimersByTimeAsync(2100);
    expect(await screen.findByText(/The turn is running/)).toBeTruthy();
    await vi.advanceTimersByTimeAsync(2100);
    expect(await screen.findByText("The turn ended.")).toBeTruthy();
  });

  it("goes on following a message, and reading the chat with each step, while a note is written", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    requestPolls = [
      { id: "req-1", kind: "message", state: "done", input_state: "running" },
      { id: "req-1", kind: "message", state: "done", input_state: "running" },
    ];
    await openChat();
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    fireEvent.change(screen.getByTestId("admin-chat-message"), { target: { value: "Publish the team log." } });
    fireEvent.change(screen.getByTestId("admin-chat-reason"), { target: { value: "seed the shared log" } });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    expect(await screen.findByText(/Queued in the chat/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Pin a note" }));
    const polls = () => calls.filter((c) => c.url.startsWith("/api/admin/chat-requests/")).length;
    await vi.advanceTimersByTimeAsync(2500);
    await waitFor(() => expect(polls()).toBe(1));
    await vi.advanceTimersByTimeAsync(2500);
    await waitFor(() => expect(polls()).toBe(2));

    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    await vi.advanceTimersByTimeAsync(2100);
    expect(await screen.findByText("The turn ended.")).toBeTruthy();
  });

  it("takes no administrator message in a Lockdown chat, and says what to do instead", async () => {
    detailChat = { ...CHAT, lockdown: true };
    await openChat();
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    expect(screen.getByTestId("step-in-message-off").textContent).toContain("Pin a note");
  });

  it("offers Stop only while there is work to stop, and asks for a reason", async () => {
    await openChat();
    expect(screen.queryByTestId("admin-chat-stop")).toBeNull();
    cleanup();
    nav.set("");
    detailChat = { ...CHAT, turn_running: true };
    await openChat();
    fireEvent.click(await screen.findByTestId("admin-chat-stop"));
    const stop = screen.getByRole("button", { name: "Stop now" }) as HTMLButtonElement;
    expect(stop.disabled).toBe(true);
    fireEvent.change(screen.getByTestId("admin-stop-reason"), { target: { value: "runaway loop" } });
    fireEvent.click(stop);
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/requests"))).toBe(true));
    expect(calls.find((c) => c.url.endsWith("/requests"))?.body).toEqual({ kind: "stop", reason: "runaway loop" });
  });

  it("a stop on its way, or being followed, is there again when its form opens again", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    detailChat = { ...CHAT, turn_running: true };
    let release = () => {};
    holdRequest = new Promise((resolve) => (release = resolve));
    requestPolls = [
      { id: "req-1", kind: "stop", state: "running" },
      { id: "req-1", kind: "stop", state: "done", result: "stopped" },
    ];
    await openChat();
    const toggle = () => screen.getByTestId("admin-chat-stop");
    fireEvent.click(await screen.findByTestId("admin-chat-stop"));
    fireEvent.change(screen.getByTestId("admin-stop-reason"), { target: { value: "runaway loop" } });
    fireEvent.click(screen.getByRole("button", { name: "Stop now" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    // Cancel closes the form while the stop is on its way; the form opened
    // again shows it busy instead of offering a second Stop.
    fireEvent.click(toggle());
    expect(screen.queryByTestId("admin-stop-reason")).toBeNull();
    fireEvent.click(toggle());
    fireEvent.change(screen.getByTestId("admin-stop-reason"), { target: { value: "still looping" } });
    expect(screen.getByRole("button", { name: "Stop now" })).toBeDisabled();
    // When it is recorded, the open form follows it.
    release();
    expect(await screen.findByText(/carrying it out/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Stop now" })).toBeEnabled();
    // Closed and opened again while it is followed, it reads the stop again.
    fireEvent.click(toggle());
    fireEvent.click(toggle());
    expect(await screen.findByText("Done: stopped")).toBeTruthy();
    expect(calls.filter((c) => c.method === "POST" && c.url.endsWith("/requests"))).toHaveLength(1);
  });

  it("lists what administrators have done to it", async () => {
    await openChat("activity");
    const list = await screen.findByTestId("admin-chat-activity");
    expect(list.textContent).toContain("Sent a message");
    expect(list.textContent).toContain("robbie@ops · from the command line");
    expect(list.textContent).toContain("Reason: seed the shared log");
  });
});

describe("patrol instructions", () => {
  it("saves patrol instructions with the sha256 it read, and shows the diff first", async () => {
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    const box = screen.getByTestId("admin-patrol-prompt");
    fireEvent.change(box, { target: { value: "13. LOGGING\n- Append to the shared team log." } });
    const diff = screen.getByTestId("admin-patrol-diff");
    expect(diff.textContent).toContain("- - Offer a memory card.");
    expect(diff.textContent).toContain("+ - Append to the shared team log.");
    const save = screen.getByRole("button", { name: "Save instructions" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    fireEvent.click(save);
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    const patch = calls.find((c) => c.method === "PATCH");
    expect(patch?.url).toBe(`/api/admin/patrols/${PATROL.id}`);
    expect(patch?.body).toEqual({ prompt: "13. LOGGING\n- Append to the shared team log.", expect_sha256: "abc123", reason: "log moved" });
  });
});

describe("a patrol that changes while it is being edited", () => {
  it("saves with the sha256 the draft was made from, and warns, so the server refuses the stale edit", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });

    // Someone else edits the instructions; the next read of the chat brings
    // the new text and sha256 in under the open editor.
    patrolNow = { ...PATROL, prompt: "13. LOGGING\n- Theirs.", prompt_sha256: "def456", def_version: 5 };
    await vi.advanceTimersByTimeAsync(9000); // the view's own refresh
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();

    // The draft is kept, the diff is still against what it was made from...
    expect((screen.getByTestId("admin-patrol-prompt") as HTMLTextAreaElement).value).toBe("13. LOGGING\n- Mine.");
    expect(screen.getByTestId("admin-patrol-diff").textContent).toContain("- - Offer a memory card.");
    // ...and Save sends the OLD sha256, which the server's compare-and-swap refuses.
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ prompt: "13. LOGGING\n- Mine.", expect_sha256: "abc123", reason: "log moved" });
  });

  it("previews and saves a schedule with the def_version the editor opened on", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    await screen.findByText("No changes yet. Next runs:");
    patrolNow = { ...PATROL, cron: "0 9 * * *", def_version: 5 };
    await vi.advanceTimersByTimeAsync(9000); // the view's own refresh
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", expect_def_version: 4 });
    });
  });
});

describe("a very large patrol prompt", () => {
  it("can be saved, with a diff preview that stays bounded", async () => {
    const big = Array.from({ length: 2100 }, (_, i) => `line ${i}`).join("\n");
    patrolNow = { ...PATROL, prompt: big, prompt_sha256: "big1" };
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: big.replace("line 7\n", "line seven\n") } });
    // Too large to align: thousands of lines changed, a few hundred drawn.
    const diff = screen.getByTestId("admin-patrol-diff");
    expect(diff.children.length).toBeLessThanOrEqual(DIFF_PREVIEW_LINES + 1);
    expect(screen.getByTestId("admin-patrol-diff-more").textContent).toContain("more lines not shown");
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "wording" } });
    const save = screen.getByRole("button", { name: "Save instructions" }) as HTMLButtonElement;
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(calls.find((c) => c.method === "PATCH")?.body).toMatchObject({ expect_sha256: "big1" });
  });
});

describe("patrol schedule", () => {
  it("previews the next runs in the patrol's timezone and saves with the def_version it read", async () => {
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    const cron = screen.getByTestId("admin-patrol-cron") as HTMLInputElement;
    expect(cron.value).toBe("30 6 * * 1-5");
    expect((screen.getByTestId("admin-patrol-timezone") as HTMLSelectElement).value).toBe("America/New_York");
    // The current schedule previews as no change.
    expect(await screen.findByText("No changes yet. Next runs:")).toBeTruthy();
    const save = screen.getByRole("button", { name: "Save schedule" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);

    // An invalid cron is refused by the server's check, and cannot be saved.
    fireEvent.change(cron, { target: { value: "30 6 * *" } });
    expect(await screen.findByText(/invalid cron expression/)).toBeTruthy();
    expect(save.disabled).toBe(true);

    fireEvent.change(cron, { target: { value: "30 6 * * *" } });
    const preview = await screen.findByTestId("admin-patrol-schedule-preview");
    await waitFor(() => expect(preview.textContent).toContain("Daily 06:30"));
    expect(preview.textContent).toContain(formatRunTime(1795779000, "America/New_York"));
    expect(formatRunTime(1795779000, "America/New_York")).toMatch(/06:30/);
    const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
    expect(dry.at(-1)?.body).toEqual({ cron: "30 6 * * *", timezone: "America/New_York", expect_def_version: 4, dry_run: true });

    expect(save.disabled).toBe(true); // no reason yet
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "the team works weekends" } });
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && !(c.body as { dry_run?: boolean }).dry_run)).toBe(true));
    const patch = calls.find((c) => c.method === "PATCH" && !(c.body as { dry_run?: boolean }).dry_run);
    expect(patch?.url).toBe(`/api/admin/patrols/${PATROL.id}`);
    expect(patch?.body).toEqual({ cron: "30 6 * * *", timezone: "America/New_York", expect_def_version: 4, reason: "the team works weekends" });
    expect(await screen.findByText("Schedule changed and noted in the chat.")).toBeTruthy();
  });
});

// The editor's dry run is refused with the store's own words (above).
describe("patrol schedule refusal", () => {
  for (const [lang, shown] of [
    ["es", 'programación de chat no válida: expresión cron «61 * * * *» no válida: el campo de minutos admite valores de 0 a 59; 61 está fuera de rango'],
    ["pt", 'agendamento de chat inválido: expressão cron «61 * * * *» inválida: o campo dos minutos aceita valores de 0 a 59; 61 está fora do intervalo'],
  ] as const) {
    it(`${lang}: says why the server refused the schedule, in the page's language`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { default: Localized } = await import("./page");
        render(<Localized />);
        fireEvent.click(await screen.findByRole("button", { name: /Pre-Loaded Opti Workbench/ }));
        await screen.findByTestId("admin-chat-panel");
        fireEvent.click(screen.getByTestId("admin-tab-patrols"));
        fireEvent.click(await screen.findByRole("button", { name: translate(lang, "Change schedule") }));
        fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: OUT_OF_RANGE_CRON } });
        const status = await screen.findByText(shown);
        expect(status.textContent).not.toMatch(/field|range|invalid/);
        expect((screen.getByRole("button", { name: translate(lang, "Save schedule") }) as HTMLButtonElement).disabled).toBe(true);
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});

// QA #2102 follow-up: the day a chat in the recycle bin is deleted for good
// was written in the browser's language, not the page's (a Spanish page in a
// German browser read "24.12.2026"), and a Multiplayer chat's people were
// listed with commas alone, without the language's "and".
describe("a chat's dates and people, in each interface language", () => {
  for (const [lang, people, badge, panel] of [
    ["en", "Multiplayer with ana@example.com, bo@example.com, and cy@example.com", "deleted · gone 12/24/2026", "deleted for good on 12/24/2026"],
    ["es", "Chat colaborativo con ana@example.com, bo@example.com y cy@example.com", "eliminado · se borra el 24/12/2026", "se elimina definitivamente el 24/12/2026"],
    ["pt", "Chat colaborativo com ana@example.com, bo@example.com e cy@example.com", "excluído · apagado em 24/12/2026", "excluído definitivamente em 24/12/2026"],
  ] as const) {
    it(`${lang}, in a German browser`, async () => {
      useBrowserLocale("de-DE");
      detailChat = {
        ...CHAT,
        multiplayer: true,
        participants: ["ana@example.com", "bo@example.com", "cy@example.com"],
        deleted_at: NOW - 60,
        purges_at: Date.UTC(2026, 11, 24, 12) / 1000,
      };
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { default: Localized } = await import("./page");
        render(<Localized />);
        fireEvent.click(await screen.findByRole("button", { name: /Pre-Loaded Opti Workbench/ }));
        const chat = await screen.findByTestId("admin-chat-panel");
        expect(within(chat).getByText(badge)).toBeTruthy();
        expect(within(chat).getByText(people)).toBeTruthy();
        fireEvent.click(screen.getByTestId("admin-tab-settings"));
        expect(await within(chat).findByText(panel)).toBeTruthy();
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});

describe("lineDiff", () => {
  it("never reports a change in very large text as no change", () => {
    const big = Array.from({ length: 2100 }, (_, i) => `line ${i}`).join("\n");
    const edited = big.replace("line 7\n", "line seven\n");
    const diff = lineDiff(big, edited);
    expect(diff.some((d) => d.kind !== " ")).toBe(true);
    expect(lineDiff(big, big).every((d) => d.kind === " ")).toBe(true);
  });

  it("prints removals before additions", () => {
    expect(lineDiff("a\nb\nc", "a\nB\nc")).toEqual([
      { kind: " ", text: "a" },
      { kind: "-", text: "b" },
      { kind: "+", text: "B" },
      { kind: " ", text: "c" },
    ]);
  });
});

describe("chat settings", () => {
  it("sends a changed model with the reason", async () => {
    await openChat("settings");
    const save = (await screen.findByRole("button", { name: "Save settings" })) as HTMLButtonElement;
    expect(save.disabled).toBe(true); // nothing changed
    fireEvent.change(screen.getByTestId("admin-chat-model"), { target: { value: "provider/other-model" } });
    expect(save.disabled).toBe(true); // no reason yet
    fireEvent.change(screen.getByTestId("admin-settings-reason"), { target: { value: "client asked" } });
    fireEvent.click(save);
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && c.url === `/api/admin/chats/${CHAT.id}`)).toBe(true));
    const patch = calls.find((c) => c.method === "PATCH");
    expect(patch?.body).toEqual({ reason: "client asked", model: "provider/other-model" });
  });

  it("archives with a reason", async () => {
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-delete-reason"), { target: { value: "project ended" } });
    fireEvent.click(screen.getByTestId("admin-archive"));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ archived: true, reason: "project ended" });
    expect(await screen.findByText("Archived and noted in the chat.")).toBeTruthy();
  });

  it("follows an archive that waits behind an earlier request instead of reporting it done", async () => {
    patchAnswer = { status: 202, body: { chat: CHAT, request: { id: "req-9", kind: "archive", state: "pending" } } };
    requestPolls = [{ id: "req-9", kind: "archive", state: "done", result: "archived the chat" }];
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-delete-reason"), { target: { value: "project ended" } });
    fireEvent.click(screen.getByTestId("admin-archive"));
    expect(await screen.findByText("Waiting for the server…")).toBeTruthy();
    expect(screen.queryByText("Archived and noted in the chat.")).toBeNull();
    expect(await screen.findByText("Done: archived the chat", {}, { timeout: 4000 })).toBeTruthy();
    expect(calls.some((c) => c.url === "/api/admin/chat-requests/req-9")).toBe(true);
  }, 8000);

  it("offers no transfer on a Lockdown chat, and says why", async () => {
    detailChat = { ...CHAT, lockdown: true };
    await openChat("settings");
    expect((await screen.findByTestId("admin-transfer-off")).textContent).toContain("can’t be transferred");
    expect(screen.queryByTestId("admin-transfer-email")).toBeNull();
    expect(screen.queryByRole("button", { name: "Transfer" })).toBeNull();
  });

  it("transfers to a new owner with a reason", async () => {
    await openChat("settings");
    const transfer = (await screen.findByRole("button", { name: "Transfer" })) as HTMLButtonElement;
    fireEvent.change(screen.getByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    expect(transfer.disabled).toBe(true);
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    fireEvent.click(transfer);
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/requests"))).toBe(true));
    expect(calls.find((c) => c.url.endsWith("/requests"))?.body).toEqual({ kind: "transfer", to_email: "new@client.example", reason: "left the team" });
  });
});

describe("delete", () => {
  it("moves a chat to the recycle bin, and only purges after the title is typed", async () => {
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-delete-reason"), { target: { value: "forked by mistake" } });
    fireEvent.click(screen.getByRole("button", { name: "Move to recycle bin" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/requests"))).toBe(true));
    expect(calls.find((c) => c.url.endsWith("/requests"))?.body).toEqual({ kind: "delete", reason: "forked by mistake" });

    const purge = screen.getByRole("button", { name: "Delete permanently" }) as HTMLButtonElement;
    expect(purge.disabled).toBe(true);
    fireEvent.change(screen.getByTestId("admin-delete-confirm"), { target: { value: "wrong" } });
    expect(purge.disabled).toBe(true);
    fireEvent.change(screen.getByTestId("admin-delete-confirm"), { target: { value: CHAT.title } });
    expect(purge.disabled).toBe(false);
    fireEvent.click(purge);
    await waitFor(() => expect(calls.filter((c) => c.url.endsWith("/requests")).length).toBe(2));
    expect(calls.filter((c) => c.url.endsWith("/requests"))[1].body).toEqual({ kind: "purge", reason: "forked by mistake", confirm: CHAT.title });
    // The chat is gone: the view says so instead of showing a chat that no
    // longer exists, and offers the way back.
    expect((await screen.findByTestId("admin-chat-gone")).textContent).toContain("no longer exists");
    expect(screen.queryByTestId("admin-chat-panel")).toBeNull();
    fireEvent.click(screen.getByTestId("admin-chat-back"));
    await waitFor(() => expect(screen.queryByTestId("admin-chat-gone")).toBeNull());
  });
});

// #2105 QA: an open chat shows one tab at a time, and switching tabs unmounts
// the others, so what an administrator had typed into a form on one tab was
// gone after a look at another. It is kept in the open chat's memory now
// (usePageMemory), until the chat is left.
describe("an open chat keeps what was typed while its tabs change", () => {
  const PATROLS = /^Patrols/;
  const ACTIVITY = /^Activity/;

  it("Settings keeps the chat settings, the transfer and the reason to archive or delete", async () => {
    await openChat("settings");
    await expectKeptAcrossTabSwitch({
      tab: "Settings",
      away: ["Conversation", PATROLS, ACTIVITY],
      controls: [
        { testId: "admin-chat-title", value: "Renamed by an administrator" },
        { testId: "admin-chat-model", value: "provider/other-model" },
        { testId: "admin-chat-approvals", value: "manual" },
        { testId: "admin-settings-reason", value: "client asked" },
        { testId: "admin-transfer-email", value: "new@client.example" },
        { testId: "admin-transfer-reason", value: "left the team" },
        { testId: "admin-delete-reason", value: "project ended" },
      ],
    });
    // What is kept is what is sent.
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({
      reason: "client asked",
      title: "Renamed by an administrator",
      model: "provider/other-model",
      approval_mode: "manual",
    });
  });

  it("Conversation opens again where it was read, with the tool rows that were open, or at the end", async () => {
    moreHistory = [{ id: 3, created_at: NOW - 80, role: "assistant", type: "tool_call", tool: "run_python", text: "{}" }];
    // jsdom lays nothing out: the transcript is 1000px tall in a 200px box.
    const tall = (value: number) =>
      function (this: Element) {
        return this.getAttribute("data-testid") === "admin-chat-scroll" ? value : 0;
      };
    const height = vi.spyOn(Element.prototype, "scrollHeight", "get").mockImplementation(tall(1000));
    const client = vi.spyOn(Element.prototype, "clientHeight", "get").mockImplementation(tall(200));
    try {
      await openChat();
      const box = () => screen.getByTestId("admin-chat-scroll");
      await screen.findByText("what did we do on Acme?");
      expect(box().scrollTop).toBe(1000);
      const tool = () => screen.getByTestId("admin-transcript-tool") as HTMLDetailsElement;
      tool().open = true;
      fireEvent(tool(), new Event("toggle"));
      box().scrollTop = 300;
      openTab(PATROLS);
      openTab("Conversation");
      expect(box().scrollTop).toBe(300);
      expect(tool().open).toBe(true);
      // Read to the end: it opens at the end again.
      box().scrollTop = 800;
      openTab(ACTIVITY);
      openTab("Conversation");
      expect(box().scrollTop).toBe(1000);
    } finally {
      height.mockRestore();
      client.mockRestore();
    }
  });

  it("does not keep the title typed to delete a chat permanently", async () => {
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-delete-confirm"), { target: { value: CHAT.title } });
    openTab("Conversation");
    openTab("Settings");
    expect((screen.getByTestId("admin-delete-confirm") as HTMLInputElement).value).toBe("");
  });

  it("Conversation keeps the note, the message to the assistant and the notice, each in its own form", async () => {
    await openChat();
    fireEvent.change(await screen.findByTestId("admin-note-text"), { target: { value: "Back at nine." } });
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    await expectKeptAcrossTabSwitch({
      tab: "Conversation",
      away: ["Settings", PATROLS, ACTIVITY],
      controls: [
        { testId: "admin-chat-message", value: "Publish the team log." },
        { testId: "admin-chat-reason", value: "seed the shared log" },
      ],
    });
    fireEvent.click(screen.getByRole("button", { name: "Add a notice" }));
    fireEvent.change(screen.getByTestId("admin-notice-text"), { target: { value: "Maintenance at noon." } });
    openTab("Settings");
    openTab("Conversation");
    expect((screen.getByTestId("admin-notice-text") as HTMLInputElement).value).toBe("Maintenance at noon.");
    // Each way of stepping in kept its own form.
    fireEvent.click(screen.getByRole("button", { name: "Pin a note" }));
    expect((screen.getByTestId("admin-note-text") as HTMLTextAreaElement).value).toBe("Back at nine.");
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    expect((screen.getByTestId("admin-chat-message") as HTMLTextAreaElement).value).toBe("Publish the team log.");
  });

  it("keeps a note draft made from an older note, warns, and still saves against that note", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    note = { text: "First.", author: "admin@x", via: "web", created_at: NOW - 600, updated_at: NOW - 600, version: 3 };
    await openChat();
    fireEvent.change(await screen.findByTestId("admin-note-text"), { target: { value: "First, with my addition." } });
    openTab("Settings");
    // Another administrator replaces the note while this one is elsewhere.
    note = { text: "Theirs.", author: "other@x", via: "cli", created_at: NOW - 600, updated_at: NOW - 5, version: 4 };
    await vi.advanceTimersByTimeAsync(9000);
    openTab("Conversation");
    expect((await screen.findByTestId("admin-note-text") as HTMLTextAreaElement).value).toBe("First, with my addition.");
    expect(await screen.findByTestId("admin-note-stale")).toBeTruthy();
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ text: "First, with my addition.", expect_version: 3 });
  });

  it("a note saved while another tab is open lands in the form, without a warning", async () => {
    let release = () => {};
    holdNoteWrite = new Promise((resolve) => (release = resolve));
    await openChat();
    fireEvent.change(await screen.findByTestId("admin-note-text"), { target: { value: "Back at nine." } });
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    openTab("Settings");
    release();
    await waitFor(() => expect(note?.version).toBe(41));
    openTab("Conversation");
    await screen.findByTestId("admin-pinned-note");
    expect((screen.getByTestId("admin-note-text") as HTMLTextAreaElement).value).toBe("Back at nine.");
    expect(screen.queryByTestId("admin-note-stale")).toBeNull();
    // Unpinning names the note that was saved.
    const unpin = screen.getByTestId("admin-note-unpin");
    fireEvent.click(unpin);
    fireEvent.click(unpin);
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.url.endsWith("/note?expect_version=41"))).toBe(true));
  });

  it("Patrols keeps the reason and the open editors, and saves against what they were opened on", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    fireEvent.click(screen.getByRole("button", { name: "Change schedule" }));
    await expectKeptAcrossTabSwitch({
      tab: PATROLS,
      away: ["Conversation", "Settings", ACTIVITY],
      controls: [
        { testId: "admin-patrol-reason", value: "log moved" },
        { testId: "admin-patrol-prompt", value: "13. LOGGING\n- Mine." },
        { testId: "admin-patrol-cron", value: "30 6 * * *" },
        { testId: "admin-patrol-timezone", value: "Europe/Lisbon" },
      ],
    });

    // The patrol changes while the administrator is on another tab: the
    // editors are still on the versions they were opened on.
    openTab("Conversation");
    patrolNow = { ...PATROL, prompt: "13. LOGGING\n- Theirs.", prompt_sha256: "def456", def_version: 5 };
    await vi.advanceTimersByTimeAsync(9000);
    openTab(PATROLS);
    expect((await screen.findAllByTestId("admin-patrol-stale")).length).toBe(2);
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", timezone: "Europe/Lisbon", expect_def_version: 4 });
    });
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && (c.body as { prompt?: string }).prompt)).toBe(true));
    expect(calls.find((c) => c.method === "PATCH" && (c.body as { prompt?: string }).prompt)?.body).toEqual({
      prompt: "13. LOGGING\n- Mine.",
      expect_sha256: "abc123",
      reason: "log moved",
    });
    // The save that lands closes its own editor; the schedule change stays,
    // with what was typed in it (still on the version it was opened on).
    await waitFor(() => expect(screen.queryByTestId("admin-patrol-prompt")).toBeNull());
    expect((screen.getByTestId("admin-patrol-cron") as HTMLInputElement).value).toBe("30 6 * * *");
  });

  it("drops a settings draft once the chat's settings change, and never brings it back", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("settings");
    const approvals = () => screen.getByTestId("admin-chat-approvals") as HTMLSelectElement;
    const title = () => screen.getByTestId("admin-chat-title") as HTMLInputElement;
    // Saved: the chat is read again with the change.
    fireEvent.change(await screen.findByTestId("admin-chat-approvals"), { target: { value: "manual" } });
    fireEvent.change(screen.getByTestId("admin-settings-reason"), { target: { value: "client asked" } });
    detailChat = { ...CHAT, approval_mode: "manual" };
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    await waitFor(() => expect(approvals().value).toBe("manual"));
    // The owner turns automatic approvals back on: the form shows that, not
    // the draft that was saved.
    detailChat = CHAT;
    await vi.advanceTimersByTimeAsync(9000);
    await waitFor(() => expect(approvals().value).toBe("auto"));

    // Someone else renames the chat under a draft: the draft goes, with the
    // reason given for it, and does not come back when the old title does.
    fireEvent.change(title(), { target: { value: "My new title" } });
    fireEvent.change(screen.getByTestId("admin-settings-reason"), { target: { value: "fix typo" } });
    openTab("Conversation");
    detailChat = { ...CHAT, title: "Their title" };
    await vi.advanceTimersByTimeAsync(9000);
    openTab("Settings");
    await waitFor(() => expect(title().value).toBe("Their title"));
    expect((screen.getByTestId("admin-settings-reason") as HTMLInputElement).value).toBe("");
    detailChat = CHAT;
    await vi.advanceTimersByTimeAsync(9000);
    await waitFor(() => expect(title().value).toBe(CHAT.title));
    expect((screen.getByTestId("admin-settings-reason") as HTMLInputElement).value).toBe("");
  });

  it("shows the settings it saved until the chat is read again, not the old ones for a moment", async () => {
    await openChat("settings");
    const title = () => screen.getByTestId("admin-chat-title") as HTMLInputElement;
    fireEvent.change(await screen.findByTestId("admin-chat-title"), { target: { value: "Renamed" } });
    fireEvent.change(screen.getByTestId("admin-settings-reason"), { target: { value: "client asked" } });
    let release = () => {};
    holdDetail = new Promise((resolve) => (release = resolve));
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(await screen.findByText("Saved and noted in the chat.")).toBeTruthy();
    expect(title().value).toBe("Renamed");
    detailChat = { ...CHAT, title: "Renamed" };
    release();
    await waitFor(() => expect(calls.filter((c) => c.method === "GET" && c.url === `/api/admin/chats/${CHAT.id}`).length).toBeGreaterThan(1));
    expect(title().value).toBe("Renamed");
    // The form is the same one after the read: its status line stays.
    await act(async () => {});
    expect(screen.getByText("Saved and noted in the chat.")).toBeTruthy();
  });

  it("keeps a settings change typed while the save was on its way, on top of what that save left", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let release = () => {};
    holdChatPatch = new Promise((resolve) => (release = resolve));
    await openChat("settings");
    const title = () => screen.getByTestId("admin-chat-title") as HTMLInputElement;
    const model = () => screen.getByTestId("admin-chat-model") as HTMLInputElement;
    fireEvent.change(await screen.findByTestId("admin-chat-title"), { target: { value: "Renamed" } });
    fireEvent.change(screen.getByTestId("admin-settings-reason"), { target: { value: "client asked" } });
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    fireEvent.change(model(), { target: { value: "other/model" } });
    let reread = () => {};
    holdDetail = new Promise((resolve) => (reread = resolve));
    detailChat = { ...CHAT, title: "Renamed" };
    release();

    // Saved, and the chat not read again yet: nothing typed is lost meanwhile.
    expect(await screen.findByText("Saved and noted in the chat.")).toBeTruthy();
    expect(model().value).toBe("other/model");
    reread();
    const reads = () => calls.filter((c) => c.method === "GET" && c.url === `/api/admin/chats/${CHAT.id}`).length;
    await waitFor(() => expect(reads()).toBeGreaterThan(1));
    expect(title().value).toBe("Renamed");
    expect(model().value).toBe("other/model");

    // From here it is a draft like any other: someone else's change drops
    // it, even one back to the title from before the save.
    detailChat = CHAT;
    await vi.advanceTimersByTimeAsync(9000);
    await waitFor(() => expect(title().value).toBe(CHAT.title));
    expect(model().value).toBe(CHAT.model);
  });

  it("keeps a settings change typed during the save when the chat is read again before the save answers", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let release = () => {};
    holdChatPatch = new Promise((resolve) => (release = resolve));
    await openChat("settings");
    const model = () => screen.getByTestId("admin-chat-model") as HTMLInputElement;
    fireEvent.change(await screen.findByTestId("admin-chat-title"), { target: { value: "Renamed" } });
    fireEvent.change(screen.getByTestId("admin-settings-reason"), { target: { value: "client asked" } });
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    fireEvent.change(model(), { target: { value: "other/model" } });

    // The save is made, and the view's own refresh reads it before the
    // save's answer is in.
    detailChat = { ...CHAT, title: "Renamed" };
    const reads = () => calls.filter((c) => c.method === "GET" && c.url === `/api/admin/chats/${CHAT.id}`).length;
    const before = reads();
    await vi.advanceTimersByTimeAsync(9000);
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
    await act(async () => {});
    expect(model().value).toBe("other/model");

    // The answer lands (it clears the reason it sent), and the draft moves
    // onto the saved settings.
    release();
    await waitFor(() => expect((screen.getByTestId("admin-settings-reason") as HTMLInputElement).value).toBe(""));
    expect(model().value).toBe("other/model");
    expect((screen.getByTestId("admin-chat-title") as HTMLInputElement).value).toBe("Renamed");
  });

  it("unpinning a note someone else replaced leaves the form empty, not with the note this form had pinned", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat();
    const box = () => screen.getByTestId("admin-note-text") as HTMLTextAreaElement;
    fireEvent.change(await screen.findByTestId("admin-note-text"), { target: { value: "Mine." } });
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    await waitFor(() => expect(note?.version).toBe(41));
    await screen.findByTestId("admin-pinned-note");
    // Another administrator replaces it.
    note = { text: "Theirs.", author: "other@x", via: "cli", created_at: NOW, updated_at: NOW, version: 42 };
    await vi.advanceTimersByTimeAsync(9000);
    await waitFor(() => expect(box().value).toBe("Theirs."));
    expect(screen.queryByTestId("admin-note-stale")).toBeNull();
    const unpin = screen.getByTestId("admin-note-unpin");
    fireEvent.click(unpin);
    fireEvent.click(unpin);
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE")).toBe(true));
    expect(calls.find((c) => c.method === "DELETE")?.url).toContain("expect_version=42");
    await waitFor(() => expect(screen.queryByTestId("admin-pinned-note")).toBeNull());
    expect(box().value).toBe("");
    expect(screen.queryByTestId("admin-note-stale")).toBeNull();
  });

  it("a patrol change still on its way is not offered again from the tab opened meanwhile", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.change(await screen.findByTestId("admin-patrol-reason"), { target: { value: "client on holiday" } });
    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    await waitFor(() => expect(calls.some((c) => c.url.startsWith("/api/admin/patrols/"))).toBe(true));
    openTab("Settings");
    openTab(PATROLS);
    expect((await screen.findByRole("button", { name: "Pause" }) as HTMLButtonElement).disabled).toBe(true);
    release();
    // Landed: the patrol is read again, paused, and the panel is ready for
    // the next change.
    await waitFor(() => expect((screen.getByRole("button", { name: "Resume" }) as HTMLButtonElement).disabled).toBe(false));
    expect(calls.filter((c) => c.url.startsWith("/api/admin/patrols/") && c.method === "PATCH")).toHaveLength(1);
  });

  it("an instructions edit typed in while its save was on its way stays, on what the save left", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    const box = () => screen.getByTestId("admin-patrol-prompt") as HTMLTextAreaElement;
    fireEvent.change(box(), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    const save = () => screen.getByRole("button", { name: "Save instructions" }) as HTMLButtonElement;
    fireEvent.click(save());
    await waitFor(() => expect(calls.some((c) => c.url.startsWith("/api/admin/patrols/"))).toBe(true));
    expect(save().disabled).toBe(true);
    fireEvent.change(box(), { target: { value: "13. LOGGING\n- Mine.\n- And more." } });
    let reread = () => {};
    holdDetail = new Promise((resolve) => (reread = resolve));
    release();

    // Saved: the editor stays with what was typed since, its diff is against
    // the saved text, and it does not take its own save for someone else's,
    // before the chat is read again or after.
    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();
    expect(box().value).toBe("13. LOGGING\n- Mine.\n- And more.");
    expect(screen.queryByTestId("admin-patrol-stale")).toBeNull();
    holdDetail = undefined;
    reread();
    await waitFor(() => expect(screen.getByTestId("admin-patrol-diff").textContent).not.toContain("Offer a memory card"));
    expect(screen.getByTestId("admin-patrol-diff").textContent).toContain("+ - And more.");
    expect(screen.queryByTestId("admin-patrol-stale")).toBeNull();

    // Its next save builds on the saved text, so the server would take it.
    // (This one is left on its way, so the editor stays open below.)
    holdPatrolPatch = new Promise(() => {});
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "one more line" } });
    fireEvent.click(save());
    await waitFor(() => expect(calls.filter((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toHaveLength(2));
    expect(calls.filter((c) => (c.body as { prompt?: string } | undefined)?.prompt).at(-1)?.body).toEqual({
      prompt: "13. LOGGING\n- Mine.\n- And more.",
      expect_sha256: "sha-5",
      reason: "one more line",
    });

    // Once the chat is read again, a change someone else makes warns as
    // before, even one back to the text from before the save.
    patrolNow = { ...patrolNow, prompt: PATROL.prompt, prompt_sha256: PATROL.prompt_sha256, def_version: 9 };
    await vi.advanceTimersByTimeAsync(9000);
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();
  });

  it("a second instructions save sent before the chat was read again closes the editor when it lands", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    const box = () => screen.queryByTestId("admin-patrol-prompt") as HTMLTextAreaElement | null;
    fireEvent.change(box()!, { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    const save = () => screen.getByRole("button", { name: "Save instructions" }) as HTMLButtonElement;
    fireEvent.click(save());
    await waitFor(() => expect(calls.some((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toBe(true));
    fireEvent.change(box()!, { target: { value: "13. LOGGING\n- Mine.\n- And more." } });
    let reread = () => {};
    holdDetail = new Promise((resolve) => (reread = resolve));
    release();
    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();

    // Sent again before the chat is read again; the read lands before it.
    let releaseSecond = () => {};
    holdPatrolPatch = new Promise((resolve) => (releaseSecond = resolve));
    await waitFor(() => expect(save().disabled).toBe(false));
    fireEvent.click(save());
    await waitFor(() => expect(calls.filter((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toHaveLength(2));
    holdDetail = undefined;
    reread();
    await waitFor(() => expect(screen.getByTestId("admin-patrol-diff").textContent).toContain("+ - And more."));
    releaseSecond();
    await waitFor(() => expect(box()).toBeNull());
  });

  it("a schedule edit typed in while a save was on its way stays, on the version that save left", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    fireEvent.click(screen.getByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    await waitFor(() => expect(calls.some((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toBe(true));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    let reread = () => {};
    holdDetail = new Promise((resolve) => (reread = resolve));
    release();

    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();
    expect((screen.getByTestId("admin-patrol-cron") as HTMLInputElement).value).toBe("30 6 * * *");
    expect(screen.queryByTestId("admin-patrol-prompt")).toBeNull();
    expect(screen.queryByTestId("admin-patrol-stale")).toBeNull();
    holdDetail = undefined;
    reread();
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", expect_def_version: 5 });
    });
    expect(screen.queryByTestId("admin-patrol-stale")).toBeNull();
  });

  it("a schedule editor opened while an instructions save was on its way moves onto the version that save left", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    await waitFor(() => expect(calls.some((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toBe(true));
    fireEvent.click(screen.getByRole("button", { name: "Change schedule" }));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    release();

    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", expect_def_version: 5 });
    });
    expect(screen.queryByTestId("admin-patrol-stale")).toBeNull();
  });

  it("a schedule editor opened again while its own save was on its way is not moved onto that save", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "earlier" } });
    const save = () => screen.getByRole("button", { name: "Save schedule" }) as HTMLButtonElement;
    await waitFor(() => expect(save().disabled).toBe(false));
    fireEvent.click(save());
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && !(c.body as { dry_run?: boolean }).dry_run)).toBe(true));
    // Closed and opened again: it shows the schedule from before the save.
    fireEvent.click(screen.getByRole("button", { name: "Cancel schedule change" }));
    fireEvent.click(screen.getByRole("button", { name: "Change schedule" }));
    release();

    expect(await screen.findByText("Schedule changed and noted in the chat.")).toBeTruthy();
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();
  });

  it("a pause that lands leaves a schedule editor on its version when someone else changed the schedule meanwhile", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "client on holiday" } });
    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    await waitFor(() => expect(calls.some((c) => (c.body as { status?: string } | undefined)?.status === "paused")).toBe(true));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    // Another administrator changes the schedule while the pause is on its
    // way; a pause does not move def_version, so the newer one is theirs.
    patrolNow = { ...PATROL, cron: "0 7 * * 1-5", def_version: 5 };
    release();

    expect(await screen.findByText("Patrol paused.")).toBeTruthy();
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", expect_def_version: 4 });
    });
  });

  it("a pause, or the other editor's save, leaves an open editor and what was typed in it", async () => {
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.click(screen.getByRole("button", { name: "Change schedule" }));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "client on holiday" } });
    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    expect(await screen.findByText("Patrol paused.")).toBeTruthy();
    await screen.findByRole("button", { name: "Resume" });
    expect((screen.getByTestId("admin-patrol-prompt") as HTMLTextAreaElement).value).toBe("13. LOGGING\n- Mine.");
    expect((screen.getByTestId("admin-patrol-cron") as HTMLInputElement).value).toBe("30 6 * * *");

    // The instructions save closes its own editor only. The schedule change
    // stays, moved onto the version that save left.
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();
    await waitFor(() => expect(screen.queryByTestId("admin-patrol-prompt")).toBeNull());
    expect((screen.getByTestId("admin-patrol-cron") as HTMLInputElement).value).toBe("30 6 * * *");
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", expect_def_version: 5 });
    });
    expect(screen.queryByTestId("admin-patrol-stale")).toBeNull();
  });

  it("shows no editor for a patrol that ended while one was open", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    fireEvent.click(screen.getByRole("button", { name: "Change schedule" }));
    expect(screen.getByTestId("admin-patrol-prompt")).toBeTruthy();
    patrolNow = { ...PATROL, status: "completed" };
    await vi.advanceTimersByTimeAsync(9000); // the view's own refresh
    await waitFor(() => expect(screen.queryByRole("button", { name: "Cancel editing" })).toBeNull());
    expect(screen.queryByTestId("admin-patrol-prompt")).toBeNull();
    expect(screen.queryByTestId("admin-patrol-cron")).toBeNull();
  });

  it("an instructions save does not move a schedule editor someone else's change had already left behind", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    patrolNow = { ...PATROL, cron: "0 7 * * 1-5", def_version: 5 };
    await vi.advanceTimersByTimeAsync(9000); // the view's own refresh
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();

    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    fireEvent.click(screen.getByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    await waitFor(() => expect(calls.some((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toBe(true));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    release();

    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();
    expect(screen.queryByTestId("admin-patrol-prompt")).toBeNull();
    expect(screen.getByTestId("admin-patrol-stale")).toBeTruthy();
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", expect_def_version: 4 });
    });
  });

  it("an instructions save does not move a schedule editor past a schedule change made while it was on its way", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    fireEvent.click(screen.getByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    await waitFor(() => expect(calls.some((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toBe(true));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    // Someone else's schedule change lands first (v5); the save then makes v6.
    patrolNow = { ...PATROL, cron: "0 7 * * 1-5", def_version: 5 };
    release();

    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();
    await waitFor(() => {
      const dry = calls.filter((c) => c.method === "PATCH" && (c.body as { dry_run?: boolean }).dry_run);
      expect(dry.at(-1)?.body).toMatchObject({ cron: "30 6 * * *", expect_def_version: 4 });
    });
  });

  it("an instructions editor opened again while a save was on its way is not moved onto that save", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), { target: { value: "13. LOGGING\n- Mine." } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "log moved" } });
    fireEvent.click(screen.getByRole("button", { name: "Save instructions" }));
    await waitFor(() => expect(calls.some((c) => (c.body as { prompt?: string } | undefined)?.prompt)).toBe(true));
    // Closed and opened again: a new edit of the text from before the save.
    fireEvent.click(screen.getByRole("button", { name: "Cancel editing" }));
    fireEvent.click(screen.getByRole("button", { name: "Edit instructions" }));
    fireEvent.change(screen.getByTestId("admin-patrol-prompt"), {
      target: { value: "13. LOGGING\n- Offer a memory card.\n- Also mine." },
    });
    release();

    // Saving it would undo the save before it, so it warns instead.
    expect(await screen.findByText("Instructions updated and noted in the chat.")).toBeTruthy();
    expect(await screen.findByTestId("admin-patrol-stale")).toBeTruthy();
    expect(screen.getByTestId("admin-patrol-diff").textContent).not.toContain("- - Mine.");
  });

  it("a request still being followed is read again and followed after a look at another tab, by one poll at a time", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    requestPolls = [
      { id: "req-1", kind: "transfer", state: "running" },
      { id: "req-1", kind: "transfer", state: "done", result: "handed over" },
    ];
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    expect(await screen.findByText("Queued in the chat (waits for any running turn)…")).toBeTruthy();
    openTab("Conversation");
    openTab("Settings");

    expect(await screen.findByText("The server is carrying it out…")).toBeTruthy();
    await vi.advanceTimersByTimeAsync(2100);
    expect(await screen.findByText("Done: handed over")).toBeTruthy();
    const polls = () => calls.filter((c) => c.url.startsWith("/api/admin/chat-requests/")).length;
    expect(polls()).toBe(2);
    await vi.advanceTimersByTimeAsync(6000);
    expect(polls()).toBe(2);
    expect(calls.filter((c) => c.method === "POST" && c.url.endsWith("/requests"))).toHaveLength(1);
    // Done is done: a later look elsewhere does not read it again.
    openTab("Conversation");
    openTab("Settings");
    await vi.advanceTimersByTimeAsync(3000);
    expect(polls()).toBe(2);
    expect(screen.queryByText("Done: handed over")).toBeNull();
  });

  it("a check of a request that answers after its form closed goes no further", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    requestPolls = [
      // The closed panel's check, answered last: done.
      { id: "req-1", kind: "transfer", state: "done", result: "handed over" },
      // The open panel's: still running, then done.
      { id: "req-1", kind: "transfer", state: "running" },
      { id: "req-1", kind: "transfer", state: "done", result: "handed over" },
    ];
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    expect(await screen.findByText("Queued in the chat (waits for any running turn)…")).toBeTruthy();
    const polls = () => calls.filter((c) => c.url.startsWith("/api/admin/chat-requests/")).length;
    let release = () => {};
    holdPoll = new Promise((resolve) => (release = resolve));
    await vi.advanceTimersByTimeAsync(2500);
    expect(polls()).toBe(1);
    // The panel closes with that check out, and the next one checks again.
    openTab("Conversation");
    openTab("Settings");
    await waitFor(() => expect(polls()).toBe(2));
    holdPoll = undefined;
    release();

    // The closed panel's answer is dropped: the open panel shows its own,
    // and the request is still kept for the next panel, which follows it
    // to the end after another look elsewhere.
    expect(await screen.findByText("The server is carrying it out…")).toBeTruthy();
    openTab("Conversation");
    openTab("Settings");
    expect(await screen.findByText("Done: handed over")).toBeTruthy();
    await vi.advanceTimersByTimeAsync(5000);
    expect(polls()).toBe(3);
  });

  it("an archive that lands keeps a reason typed while it was on its way", async () => {
    let release = () => {};
    holdChatPatch = new Promise((resolve) => (release = resolve));
    await openChat("settings");
    const reason = () => screen.getByTestId("admin-delete-reason") as HTMLInputElement;
    fireEvent.change(await screen.findByTestId("admin-delete-reason"), { target: { value: "finished" } });
    fireEvent.click(screen.getByTestId("admin-archive"));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH" && (c.body as { archived?: boolean }).archived)).toBe(true));
    fireEvent.change(reason(), { target: { value: "finished, and the client asked" } });
    release();
    expect(await screen.findByText("Archived and noted in the chat.")).toBeTruthy();
    expect(reason().value).toBe("finished, and the client asked");
  });

  it("a schedule save still on its way is not offered again from the tab opened meanwhile", async () => {
    let release = () => {};
    holdPatrolPatch = new Promise((resolve) => (release = resolve));
    await openChat("patrols");
    fireEvent.click(await screen.findByRole("button", { name: "Change schedule" }));
    fireEvent.change(screen.getByTestId("admin-patrol-cron"), { target: { value: "30 6 * * *" } });
    fireEvent.change(screen.getByTestId("admin-patrol-reason"), { target: { value: "the team works weekends" } });
    const save = () => screen.getByRole("button", { name: "Save schedule" }) as HTMLButtonElement;
    await waitFor(() => expect(save().disabled).toBe(false));
    fireEvent.click(save());
    const saves = () => calls.filter((c) => c.method === "PATCH" && !(c.body as { dry_run?: boolean }).dry_run);
    await waitFor(() => expect(saves()).toHaveLength(1));
    openTab("Settings");
    openTab(PATROLS);
    await screen.findByRole("button", { name: "Save schedule" });
    await waitFor(() => expect(screen.queryByText("Checking the schedule…")).toBeNull());
    expect(save().disabled).toBe(true);
    release();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Save schedule" })).toBeNull());
    expect(saves()).toHaveLength(1);
  });

  it("a check of a request that fails is said once, and not tried again after a look at another tab", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    expect(await screen.findByText("Queued in the chat (waits for any running turn)…")).toBeTruthy();
    pollFails = true;
    const polls = () => calls.filter((c) => c.url.startsWith("/api/admin/chat-requests/")).length;
    await vi.advanceTimersByTimeAsync(2500);
    await waitFor(() => expect(screen.getByRole("alert").textContent).toMatch(/check the request/));
    expect(polls()).toBe(1);
    openTab("Conversation");
    openTab("Settings");
    await vi.advanceTimersByTimeAsync(5000);
    expect(polls()).toBe(1);
  });

  it("another chat opened straight from this one starts with its own, empty forms", async () => {
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    act(() => nav.set("?chat=c-other"));
    expect(await screen.findByText("Another chat")).toBeTruthy();
    fireEvent.click(screen.getByTestId("admin-tab-settings"));
    expect((await screen.findByTestId("admin-transfer-reason") as HTMLInputElement).value).toBe("");
  });

  it("a request recorded after its form closed is followed by the form that opens next, not in the background", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let release = () => {};
    holdRequest = new Promise((resolve) => (release = resolve));
    requestPolls = [{ id: "req-1", kind: "transfer", state: "done", result: "handed over" }];
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
    openTab("Conversation");
    release();
    const polls = () => calls.filter((c) => c.url.startsWith("/api/admin/chat-requests/")).length;
    await vi.advanceTimersByTimeAsync(5000);
    expect(polls()).toBe(0);

    openTab("Settings");
    expect(await screen.findByText("Done: handed over")).toBeTruthy();
    expect(polls()).toBe(1);
  });

  it("follows only the latest request a form sent", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    const transfer = screen.getByRole("button", { name: "Transfer" }) as HTMLButtonElement;
    fireEvent.click(transfer);
    await waitFor(() => expect(calls.filter((c) => c.method === "POST")).toHaveLength(1));
    await waitFor(() => expect(transfer.disabled).toBe(false));
    fireEvent.click(transfer);
    await waitFor(() => expect(calls.filter((c) => c.method === "POST")).toHaveLength(2));
    await vi.advanceTimersByTimeAsync(2100);
    expect(await screen.findByText("The turn ended.")).toBeTruthy();
    await vi.advanceTimersByTimeAsync(6000);
    expect(calls.filter((c) => c.url.startsWith("/api/admin/chat-requests/"))).toHaveLength(1);
  });

  it("a note pinned from nothing warns once someone else removes it under a draft", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let release = () => {};
    holdNoteWrite = new Promise((resolve) => (release = resolve));
    await openChat();
    const box = () => screen.getByTestId("admin-note-text") as HTMLTextAreaElement;
    fireEvent.change(await screen.findByTestId("admin-note-text"), { target: { value: "Back at nine." } });
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    fireEvent.change(box(), { target: { value: "Back at ten." } });
    release();
    await waitFor(() => expect(screen.getByTestId("admin-pinned-note").textContent).toContain("Back at nine."));
    expect(box().value).toBe("Back at ten.");
    expect(screen.queryByTestId("admin-note-stale")).toBeNull();
    // Another administrator removes it: the draft no longer has a note to
    // update, and saving it would be refused.
    note = null;
    await vi.advanceTimersByTimeAsync(9000);
    expect(await screen.findByTestId("admin-note-stale")).toBeTruthy();
    expect(box().value).toBe("Back at ten.");
  });

  // As before: a transfer or a delete that is recorded may still fail when it
  // runs (an owner who does not exist), and its form keeps what was sent so
  // it can be corrected and sent again.
  it("keeps what a transfer or a delete sent after it is recorded, as before", async () => {
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-transfer-email"), { target: { value: "nwe@client.example" } });
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    fireEvent.click(screen.getByRole("button", { name: "Transfer" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/requests"))).toBe(true));
    openTab("Conversation");
    openTab("Settings");
    expect((screen.getByTestId("admin-transfer-email") as HTMLInputElement).value).toBe("nwe@client.example");
    expect((screen.getByTestId("admin-transfer-reason") as HTMLInputElement).value).toBe("left the team");
  });

  it("a form whose request is still on its way opens again busy, not ready to send it twice", async () => {
    let release = () => {};
    holdRequest = new Promise((resolve) => (release = resolve));
    await openChat();
    fireEvent.click(await screen.findByRole("button", { name: "Message the assistant" }));
    fireEvent.change(screen.getByTestId("admin-chat-message"), { target: { value: "Publish the team log." } });
    fireEvent.change(screen.getByTestId("admin-chat-reason"), { target: { value: "seed the shared log" } });
    const send = () => screen.getByRole("button", { name: "Send message" }) as HTMLButtonElement;
    fireEvent.click(send());
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/requests"))).toBe(true));
    openTab("Settings");
    openTab("Conversation");
    expect((screen.getByTestId("admin-chat-message") as HTMLTextAreaElement).value).toBe("Publish the team log.");
    expect(send().disabled).toBe(true);
    release();
    // Sent: the message is cleared (the reason stays for the next one), and
    // the form is ready again.
    await waitFor(() => expect((screen.getByTestId("admin-chat-message") as HTMLTextAreaElement).value).toBe(""));
    fireEvent.change(screen.getByTestId("admin-chat-message"), { target: { value: "And the summary." } });
    expect(send().disabled).toBe(false);
    expect(calls.filter((c) => c.url.endsWith("/requests"))).toHaveLength(1);
  });

  it("every form with a request on its way stays unable to send it again, after a look at another tab", async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    holdRequest = held;
    holdChatPatch = held;
    holdNoteWrite = held;
    await openChat("settings");
    const button = (name: string) => screen.getByRole("button", { name }) as HTMLButtonElement;
    fireEvent.change(await screen.findByTestId("admin-chat-title"), { target: { value: "Renamed" } });
    fireEvent.change(screen.getByTestId("admin-settings-reason"), { target: { value: "client asked" } });
    fireEvent.click(button("Save settings"));
    fireEvent.change(screen.getByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    fireEvent.change(screen.getByTestId("admin-transfer-reason"), { target: { value: "left the team" } });
    fireEvent.click(button("Transfer"));
    fireEvent.change(screen.getByTestId("admin-delete-reason"), { target: { value: "forked by mistake" } });
    fireEvent.click(button("Move to recycle bin"));
    await waitFor(() => expect(calls.filter((c) => c.method !== "GET")).toHaveLength(3));
    openTab("Conversation");
    fireEvent.change(await screen.findByTestId("admin-note-text"), { target: { value: "Back at nine." } });
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    await waitFor(() => expect(calls.filter((c) => c.method !== "GET")).toHaveLength(4));
    fireEvent.click(screen.getByRole("button", { name: "Add a notice" }));
    fireEvent.change(screen.getByTestId("admin-notice-text"), { target: { value: "Maintenance at noon." } });
    fireEvent.click(button("Post notice"));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/notice"))).toBe(true));

    openTab(ACTIVITY);
    openTab("Settings");
    expect(button("Save settings").disabled).toBe(true);
    expect(button("Transfer").disabled).toBe(true);
    expect(button("Move to recycle bin").disabled).toBe(true);
    openTab("Conversation");
    expect(button("Post notice").disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Pin a note" }));
    expect((screen.getByTestId("admin-note-pin") as HTMLButtonElement).disabled).toBe(true);
    release();
    await waitFor(() => expect(screen.getByTestId("admin-pinned-note").textContent).toContain("Back at nine."));
    fireEvent.click(screen.getByRole("button", { name: "Add a notice" }));
    await waitFor(() => expect((screen.getByTestId("admin-notice-text") as HTMLInputElement).value).toBe(""));
    expect(calls.filter((c) => c.method !== "GET")).toHaveLength(5);
  });

  it("keeps what was typed while a request was on its way when its answer lands", async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    holdNoteWrite = held;
    holdRequest = held;
    holdChatPatch = held;
    await openChat();
    const value = (testId: string) => (screen.getByTestId(testId) as HTMLInputElement | HTMLTextAreaElement).value;
    const type = (testId: string, text: string) => fireEvent.change(screen.getByTestId(testId), { target: { value: text } });
    await screen.findByTestId("admin-note-text");
    type("admin-note-text", "Back at nine.");
    fireEvent.click(screen.getByTestId("admin-note-pin"));
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    type("admin-chat-message", "Publish the team log.");
    type("admin-chat-reason", "seed the shared log");
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await waitFor(() => expect(calls.filter((c) => c.method !== "GET")).toHaveLength(2));
    type("admin-chat-message", "And the summary.");
    fireEvent.click(screen.getByRole("button", { name: "Add a notice" }));
    type("admin-notice-text", "Maintenance at noon.");
    fireEvent.click(screen.getByRole("button", { name: "Post notice" }));
    await waitFor(() => expect(calls.filter((c) => c.method !== "GET")).toHaveLength(3));
    type("admin-notice-text", "Maintenance at one.");
    fireEvent.click(screen.getByRole("button", { name: "Pin a note" }));
    type("admin-note-text", "Back at ten.");
    openTab("Settings");
    type("admin-chat-title", "Renamed");
    type("admin-settings-reason", "client asked");
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(calls.filter((c) => c.method !== "GET")).toHaveLength(4));
    type("admin-settings-reason", "client asked twice");
    release();

    expect(await screen.findByText("Saved and noted in the chat.")).toBeTruthy();
    expect(value("admin-settings-reason")).toBe("client asked twice");
    openTab("Conversation");
    fireEvent.click(screen.getByRole("button", { name: "Pin a note" }));
    await waitFor(() => expect(screen.getByTestId("admin-pinned-note").textContent).toContain("Back at nine."));
    expect(value("admin-note-text")).toBe("Back at ten.");
    fireEvent.click(screen.getByRole("button", { name: "Message the assistant" }));
    await waitFor(() => expect(calls.some((c) => c.url.startsWith("/api/admin/chat-requests/"))).toBe(true));
    expect(value("admin-chat-message")).toBe("And the summary.");
    fireEvent.click(screen.getByRole("button", { name: "Add a notice" }));
    expect(value("admin-notice-text")).toBe("Maintenance at one.");
  });

  it("starts every form empty when the chat is opened again from the list", async () => {
    await openChat("settings");
    fireEvent.change(await screen.findByTestId("admin-settings-reason"), { target: { value: "client asked" } });
    fireEvent.change(screen.getByTestId("admin-transfer-email"), { target: { value: "new@client.example" } });
    openTab(PATROLS);
    fireEvent.click(await screen.findByRole("button", { name: "Edit instructions" }));
    openTab("Conversation");
    fireEvent.change(await screen.findByTestId("admin-note-text"), { target: { value: "Back at nine." } });

    fireEvent.click(screen.getByTestId("admin-chat-back"));
    fireEvent.click(await screen.findByRole("button", { name: /Pre-Loaded Opti Workbench/ }));
    await screen.findByTestId("admin-chat-panel");
    expect((screen.getByTestId("admin-note-text") as HTMLTextAreaElement).value).toBe("");
    openTab("Settings");
    expect((screen.getByTestId("admin-settings-reason") as HTMLInputElement).value).toBe("");
    expect((screen.getByTestId("admin-transfer-email") as HTMLInputElement).value).toBe("");
    expect((screen.getByTestId("admin-chat-title") as HTMLInputElement).value).toBe(CHAT.title);
    openTab(PATROLS);
    expect(screen.queryByTestId("admin-patrol-prompt")).toBeNull();
  });
});

describe("helpers", () => {
  it("shapes stored entries into what the chat draws", () => {
    const rows = toRows([
      { id: 1, created_at: 1, role: "user", type: "text", text: "hi" },
      { id: 2, created_at: 2, role: "assistant", type: "text", text: "Hello " },
      { id: 3, created_at: 3, role: "assistant", type: "text", text: "there." },
      { id: 4, created_at: 4, role: "assistant", type: "tool_call", tool: "run_python", text: "{}" },
      { id: 5, created_at: 5, role: "assistant", type: "text", text: "Done." },
      { id: 6, created_at: 6, role: "user", type: "text", kind: "chat_patrol", text: "[Scheduled Patrol]" },
      { id: 7, created_at: 7, role: "assistant", type: "notice", text: "Heads up." },
    ]);
    expect(rows.map((r) => r.kind)).toEqual(["user", "assistant", "tool", "assistant", "patrol", "notice"]);
    // A compaction boundary is its own row and keeps the replies either side apart.
    const split = toRows([
      { id: 1, created_at: 1, role: "assistant", type: "text", text: "```\nunclosed" },
      { id: 2, created_at: 2, role: "assistant", type: "summary_boundary", text: "" },
      { id: 3, created_at: 3, role: "assistant", type: "text", text: "After." },
    ]);
    expect(split.map((r) => r.kind)).toEqual(["assistant", "summary", "assistant"]);
    expect(split[2]).toMatchObject({ text: "After." });
    // A message that is only an image is still a row, with the image named.
    expect(toRows([{ id: 9, created_at: 9, role: "user", type: "text", text: "", images: ["chart.png"] }])).toMatchObject([
      { kind: "user", text: "", images: ["chart.png"] },
    ]);
    // An empty entry with nothing attached is not.
    expect(toRows([{ id: 10, created_at: 10, role: "user", type: "text", text: "" }])).toEqual([]);
    // One reply stored in two pieces reads as one.
    expect(rows[1]).toMatchObject({ kind: "assistant", text: "Hello there." });
    // A call the turn ended before starting is not a tool error: it was not run.
    const tools = toRows([
      { id: 1, created_at: 1, role: "tool", type: "tool_result", tool: "bash", text: "exit 1", is_error: true },
      { id: 2, created_at: 2, role: "tool", type: "tool_result", tool: "write_file", text: "Not run: the run ended before this call started, so it did nothing.", is_error: true, not_run: true },
    ]);
    expect(tools).toMatchObject([
      { kind: "tool", error: true, notRun: false },
      { kind: "tool", error: true, notRun: true },
    ]);
  });

  it("joins a refreshed latest page onto earlier pages, and drops them rather than show a hole", () => {
    const e = (id: number, text = String(id)) => ({ id, created_at: id, role: "user", type: "text", text });
    const ids = (r: { entries: { id: number }[] }) => r.entries.map((x) => x.id);
    // The fresh page overlaps what is shown: it replaces the tail.
    const joined = mergeLatest([e(1), e(2), e(3), e(4)], [e(3, "edited"), e(4), e(5)]);
    expect(ids(joined)).toEqual([1, 2, 3, 4, 5]);
    expect(joined.joined).toBe(true);
    expect(joined.entries[2].text).toBe("edited");
    // An entry removed since the last read does not linger.
    expect(ids(mergeLatest([e(1), e(2), e(3)], [e(2), e(4)]))).toEqual([1, 2, 4]);
    // More than a page arrived between reads: 5..9 were never read, so the
    // earlier pages are dropped, not shown with 4 followed by 10.
    const hole = mergeLatest([e(1), e(2), e(3), e(4)], [e(10), e(11)]);
    expect(ids(hole)).toEqual([10, 11]);
    expect(hole.joined).toBe(false);
    // The first read.
    expect(mergeLatest([], [e(1)])).toEqual({ entries: [e(1)], joined: true });
  });

  it("names why a chat needs attention, and an avatar's letters", () => {
    const now = 10_000;
    expect(attentionLabel({ ...CHAT, attention: ["cards_waiting", "turn_failed"], pending_approvals: 2, waiting_since: now - 7200 }, now)).toEqual([
      "2 cards waiting 2h",
      "last turn failed",
    ]);
    expect(initials("dana.whitfield@northwind.example")).toBe("DW");
    expect(initials("li@x")).toBe("LI");
  });
});

// FU-67 (QA #2102): a request's result is a line the server records in
// English, and the panel showed it as recorded ("Hecho: archived the chat"),
// with a message's queue state as its English name ("El turno terminó
// (cancelled)."). Each reads in the interface language, a count in the result
// agreeing with its number.
for (const [language, lines] of [
  [
    "es",
    [
      "Hecho: se detuvo el turno en curso; se cancelaron las entradas en cola",
      "Hecho: transferido de ana@example.com a bo@example.com (1 patrulla movida, 0 en pausa)",
      "Hecho: transferido de ana@example.com a bo@example.com (2 patrullas movidas, 1 en pausa)",
      "Falló: no se pudo eliminar: el chat ya no existe",
      "Se canceló el mensaje.",
      "El mensaje en cola ya no existe: se eliminó su chat o la cuenta de su propietario, o se purgó su registro terminado.",
    ],
  ],
  [
    "pt",
    [
      "Concluído: o turno em andamento foi parado; as entradas em fila foram canceladas",
      "Concluído: transferido de ana@example.com para bo@example.com (1 patrulha movida, 0 em pausa)",
      "Concluído: transferido de ana@example.com para bo@example.com (2 patrulhas movidas, 1 em pausa)",
      "Falhou: não foi possível excluir: o chat já não existe",
      "A mensagem foi cancelada.",
      "A mensagem em fila já não existe: o chat ou a conta do proprietário foi excluído, ou o registro concluído foi purgado.",
    ],
  ],
] as const) {
  it(`${language}: a request's result, and how a message ended, read in the interface language`, async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    window.history.replaceState(null, "", `/?lang=${language}`);
    vi.resetModules();
    const polls = [
      { id: "req-1", kind: "stop", state: "done", result: "stopped the running turn; queued inputs cancelled" },
      { id: "req-1", kind: "transfer", state: "done", result: "transferred from ana@example.com to bo@example.com (1 patrol moved, 0 paused)" },
      { id: "req-1", kind: "transfer", state: "done", result: "transferred from ana@example.com to bo@example.com (2 patrols moved, 1 paused)" },
      { id: "req-1", kind: "delete", state: "failed", result: "delete failed: the chat no longer exists" },
      { id: "req-1", kind: "message", state: "done", input_id: "in-1", input_state: "cancelled" },
      { id: "req-1", kind: "message", state: "done", input_id: "in-1", input_state: "" },
    ];
    try {
      const { translate } = await import("@/app/lib/i18n");
      const { default: Localized } = await import("./page");
      for (const [i, poll] of polls.entries()) {
        requestPolls = [poll];
        detailChat = { ...CHAT, turn_running: true };
        nav.set("");
        render(<Localized />);
        fireEvent.click(await screen.findByRole("button", { name: /Pre-Loaded Opti Workbench/ }));
        fireEvent.click(await screen.findByTestId("admin-chat-stop"));
        fireEvent.change(screen.getByTestId("admin-stop-reason"), { target: { value: "runaway loop" } });
        fireEvent.click(screen.getByRole("button", { name: translate(language, "Stop now") }));
        await waitFor(() => expect(calls.some((c) => c.method === "POST")).toBe(true));
        await vi.advanceTimersByTimeAsync(2100);
        expect(await screen.findByText(lines[i])).toBeTruthy();
        cleanup();
        calls = [];
      }
    } finally {
      cleanup();
      window.history.replaceState(null, "", "/");
      vi.resetModules();
    }
  });
}
