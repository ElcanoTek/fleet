import { readFileSync } from "node:fs";
import path from "node:path";
import type { BrowserContext, Page, Route } from "@playwright/test";

// Shared route-mock helpers for the mocked suite. Each spec composes these to
// stub the exact /api/* surface its view touches, then layers spec-specific
// routes (the chat SSE stream, the orchestrator task list, …) on top. Playwright
// matches routes most-recently-registered-first, so a spec can override any of
// these by registering a narrower route AFTER calling the installer.
//
// The installers take a page or a whole browser context: routes on the
// context also reach a tab the page opens (a target="_blank" link).
type Routes = Page | BrowserContext;

// ── Server-sent-events framing ─────────────────────────────────────────────
// Serializes SSE frames exactly as chat-server emits them: an `event:` line, an
// optional `id:` line, then a `data:` line carrying the JSON payload. Frames are
// separated by a blank line. Matches the wire format the chat shell's parser in
// src/app/lib/sse.ts consumes.
export function sse(frames: Array<{ event: string; data: unknown; id?: number }>): string {
  return (
    frames
      .map((f) => {
        const lines = [`event: ${f.event}`];
        if (f.id !== undefined) lines.push(`id: ${f.id}`);
        lines.push(`data: ${JSON.stringify(f.data)}`);
        return lines.join("\n");
      })
      .join("\n\n") + "\n\n"
  );
}

export function fulfillSse(route: Route, frames: Array<{ event: string; data: unknown; id?: number }>) {
  return route.fulfill({
    status: 200,
    headers: { "Content-Type": "text/event-stream; charset=utf-8", "Cache-Control": "no-cache" },
    body: sse(frames),
  });
}

// ── Recorded producer streams ──────────────────────────────────────────────
// Serves one of testdata/contracts/chat-stream/*.sse — a turn RECORDED from the
// real Go producer (internal/agent TestChatStreamContract) — verbatim as the
// /api/chat response. Prefer it to hand-written frames wherever a spec only
// needs "a realistic turn": a hand-written stream drifts from what the server
// sends, a recording is regenerated with it. The new conversation's id rides
// the X-Fleet-Conversation-Id header, exactly as the chat server sends it
// (#1591), so no frame is invented.
const CONTRACT_DIR = path.resolve(__dirname, "../../../testdata/contracts/chat-stream");

// The stream the chat server really sends: its recorded preamble (the
// fleet.capabilities frame), then the turn.
export function recordedTurn(name: string): string {
  return (
    readFileSync(path.join(CONTRACT_DIR, "..", "chat-stream-preamble.sse"), "utf8") +
    readFileSync(path.join(CONTRACT_DIR, `${name}.sse`), "utf8")
  );
}

export function fulfillRecordedTurn(route: Route, name: string, conversationId: string) {
  return route.fulfill({
    status: 200,
    headers: {
      "Content-Type": "text/event-stream; charset=utf-8",
      "Cache-Control": "no-cache",
      "X-Fleet-Conversation-Id": conversationId,
    },
    body: recordedTurn(name),
  });
}

// mockShellBasics stubs what every page's shell fetches before its own data:
// the session, the build version (the update-notice probe), the client
// config (neutral: `{}`), the Web Push key (501, not configured) and the
// admin probe (/api/admin/settings — 200 makes the session an admin, 403 a
// member; member by default). A spec that needs a different answer for one
// of these registers its own route afterwards, which takes precedence.
export async function mockShellBasics(
  page: Routes,
  opts: { admin?: boolean; email?: string } = {},
) {
  await page.route("**/api/session", (r: Route) =>
    r.fulfill({ json: { email: opts.email ?? "e2e@example.com" } }),
  );
  await page.route("**/api/version", (r: Route) => r.fulfill({ json: { build_id: "test" } }));
  await page.route("**/api/client-config", (r: Route) => r.fulfill({ json: {} }));
  await page.route("**/api/push/vapid-public-key", (r: Route) =>
    r.fulfill({ status: 501, json: { error: "not configured" } }),
  );
  await page.route("**/api/admin/settings", (r: Route) =>
    opts.admin
      ? r.fulfill({ json: { settings: [] } })
      : r.fulfill({ status: 403, body: "forbidden — not an admin" }),
  );
  // No chat has a reply waiting to be looked at (docs/READY-REPLIES.md).
  await page.route("**/api/ready-replies", (r: Route) => r.fulfill({ json: { ready: {} } }));
  // The sidebar's agent-capacity indicator: a quiet box (2 of 8 busy).
  await page.route("**/api/agent-capacity", (r: Route) =>
    r.fulfill({ json: { total: 8, in_use: 2, available: 6, scheduled: 1, interactive: 1, scheduled_max: 6 } }),
  );
}

// ── Chat shell boot ─────────────────────────────────────────────────────────
// The set of /api/* calls the chat experience makes on mount (session, version,
// personas, server-config, the MCP catalog, conversation history, model lists).
// `personaDefault` controls which persona the shell selects after load — the
// empty-state protocol-pill cards only render under the "victoria" persona, so
// the client-config spec passes "victoria" while plain chat specs leave the
// neutral "default".
export type ChatBootOptions = {
  personaDefault?: string;
  personas?: Array<{ id: string; name: string }>;
  // Seed the conversation list (defaults to empty). Only the fields the sidebar
  // reads are required; the rest are filled with sensible defaults so specs can
  // pass a minimal `{ id, title }`.
  conversations?: Array<Record<string, unknown>>;
};

export async function mockChatBoot(page: Routes, opts: ChatBootOptions = {}) {
  const personaDefault = opts.personaDefault ?? "default";
  const personas =
    opts.personas ??
    (personaDefault === "victoria"
      ? [{ id: "victoria", name: "Victoria" }]
      : [{ id: "default", name: "Default" }]);

  await mockShellBasics(page);
  await page.route("**/api/personas", (r: Route) =>
    r.fulfill({ json: { personas, default: personaDefault } }),
  );
  await page.route("**/api/server-config", (r: Route) =>
    r.fulfill({
      json: {
        lockdown_available: false,
        lockdown_only: false,
        lockdown_allowed_models: [],
      },
    }),
  );
  await page.route("**/api/mcp-servers", (r: Route) => r.fulfill({ json: { servers: [] } }));
  // No email templates by default (the generic bundle ships none), so the
  // composer menu has no Email templates entry unless a spec provides some.
  await page.route("**/api/orchestrator/email-templates", (r: Route) => r.fulfill({ json: [] }));
  const seededConversations = (opts.conversations ?? []).map((c, i) => ({
    persona: personaDefault,
    model: "test-model",
    pinned: false,
    archived_at: null,
    updated_at: 1_700_000_000 - i,
    created_at: 1_700_000_000 - i,
    labels: [],
    folder: null,
    ...c,
  }));
  await page.route("**/api/conversations", (r: Route) => {
    if (r.request().method() === "GET") return r.fulfill({ json: { conversations: seededConversations } });
    return r.fulfill({ json: {} });
  });
  // The same list read, with a query string. The glob above matches the bare
  // path only, so `?archived=true` and `?scope=team` fell through to the gateway
  // proxy and 502'd against the absent Go backend — twice per page load for
  // the rail's team-shared counts alone. Registered AFTER the bare route
  // because Playwright checks the most recent registration first.
  //
  // `?scope=team` is the team-visible read (ADR-0057): every chat a teammate
  // shared, which the rail reduces into a per-project count for its
  // "{N} shared by your team" empty state. Serving the seeded team-visible
  // rows means the specs exercise that path instead of its failure branch.
  await page.route("**/api/conversations?*", (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    const url = new URL(r.request().url());
    if (url.searchParams.get("scope") === "team") {
      return r.fulfill({
        json: {
          conversations: seededConversations.filter(
            (c) => (c as { team_visible?: boolean }).team_visible,
          ),
        },
      });
    }
    if (url.searchParams.get("scope") === "shared") {
      return r.fulfill({
        json: {
          conversations: seededConversations.filter(
            (c) =>
              ((c as { team_visible?: boolean }).team_visible ||
                (c as { multiplayer?: boolean }).multiplayer) &&
              (c as { user_email?: string }).user_email &&
              (c as { user_email?: string }).user_email !== "e2e@example.com",
          ),
        },
      });
    }
    const archived = url.searchParams.get("archived") === "true";
    return r.fulfill({
      json: {
        conversations: seededConversations.filter((c) =>
          archived
            ? (c as { archived_at?: unknown }).archived_at !== null
            : (c as { archived_at?: unknown }).archived_at === null,
        ),
      },
    });
  });
  // Per-conversation GET (loadConversation): return the seeded summary with an
  // empty history so opening a conversation — on boot or via the keyboard —
  // resolves cleanly instead of 502-ing against the absent Go backend.
  // Per-conversation side fetches the shell fires on load. Without mocks
  // these fall through to the gateway (no backend) and burn ~1s each before 502ing —
  // harmless locally, but under CI load the backlog makes menu/reveal
  // interactions flaky. Registered BEFORE the generic /conversations/* route
  // (later registrations win) — wait, Playwright checks the LAST registered
  // first, so register these AFTER it… they match more specifically anyway
  // because the generic pattern's single `*` cannot cross the extra segment.
  await page.route("**/api/conversations/*/inflight", (r: Route) =>
    r.fulfill({ json: { inflight: false } }),
  );
  await page.route("**/api/conversations/*/mcp-servers", (r: Route) =>
    r.fulfill({ json: { servers: [] } }),
  );
  await page.route("**/api/conversations/*", (r: Route) => {
    if (r.request().method() !== "GET") return r.fulfill({ json: {} });
    const url = new URL(r.request().url());
    const id = url.pathname.split("/").pop() ?? "";
    const found =
      seededConversations.find((c) => (c as { id?: string }).id === id) ??
      ({ id, title: "Conversation", persona: personaDefault, model: "test-model", pinned: false } as Record<
        string,
        unknown
      >);
    return r.fulfill({ json: { conversation: found, history: [] } });
  });
  // Which of the caller's chats are replying, read by the delete, archive and
  // stop-sharing confirmations: none by default. Registered after the generic
  // /conversations/* route above, which would otherwise answer it as a chat.
  await page.route("**/api/conversations/inflight", (r: Route) => r.fulfill({ json: { conversations: [] } }));
  await page.route("**/api/model-rankings", (r: Route) => r.fulfill({ json: { rankings: [] } }));
  await page.route("**/api/model-catalog", (r: Route) => r.fulfill({ json: { models: [] } }));
  await page.route("**/api/model-check**", (r: Route) => r.fulfill({ json: { ok: true } }));
  // The composer's /skill autocomplete roster. Left unmocked this 502s, and
  // the Next dev-tools error badge that raises sits bottom-left — exactly
  // over the collapsed rail's account button — swallowing test clicks.
  await page.route("**/api/skills", (r: Route) => r.fulfill({ json: { skills: [] } }));
  // Workspace-provider models + the catwalk catalog behind them: default to
  // "none configured" so pickers exercise their catalog/seed paths.
  await page.route("**/api/llm-provider-models", (r: Route) =>
    r.fulfill({ json: { models: [], providers: [] } }),
  );
  await page.route("**/api/catwalk-models", (r: Route) => r.fulfill({ json: { providers: [] } }));
  // client-config is fail-open in the UI; default to neutral branding/cards so
  // the shell never 500s on the upstream-unreachable real route. Specs that
  // assert config-driven cards override this route afterward.
  await page.route("**/api/client-config", (r: Route) =>
    r.fulfill({ json: { branding: {}, empty_state: { cards: [] } } }),
  );
}
