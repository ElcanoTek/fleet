import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { StrictMode } from "react";
import ConnectionsPage from "./page";
import { jsonResponse } from "@/test/fetch";

// Settings → Connections — the guided directory add plus the ?connector= deep
// link. Load-bearing assertions: a deep-linked entry lands filtered with its
// key form already open, the add POST carries the manifest's api_key_query
// (Browserbase's server takes the key as a query parameter, not a header — an
// add without it fails its validation probe), and a rejected key keeps the
// form and the typed value so it can be corrected in place.

vi.mock("../useIsAdmin", () => ({
  useIsAdmin: () => "member",
}));

// The page reports every action outcome as a toast, so capturing them is the
// only way to assert what the user was actually told.
const toasts: string[] = [];
// How long each toast stays, by the same index (undefined: the default).
const toastDurations: (number | undefined)[] = [];
// The real useToast returns a STABLE showToast (useCallback), and the page's
// toast effects list it as a dependency — so the mock must be stable too. A
// fresh function per render would re-fire those effects on every render and
// mask exactly the repeat-delivery behaviour these tests check.
const stableShowToast = (message: string, _type?: string, durationMs?: number) => {
  toasts.push(message);
  toastDurations.push(durationMs);
};
const stableToastValue = { showToast: stableShowToast };
vi.mock("@/app/shared/ui/Toast", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/app/shared/ui/Toast")>()),
  useToast: () => stableToastValue,
}));

const BROWSERBASE = {
  name: "browserbase",
  display_name: "Browserbase",
  description: "Cloud browser automation via Stagehand.",
  url: "https://mcp.browserbase.com/mcp?keepAlive=true",
  vendor: "Browserbase, Inc.",
  category: "web-search",
  provenance: "official",
  auth: "api_key",
  api_key_query: "browserbaseApiKey",
  setup_hint: "In the Browserbase dashboard, copy your API key.",
  setup_url: "https://www.browserbase.com/overview",
  featured: true,
  trust: "third_party",
};

// A community-provenance entry: adding it is gated on the consent dialog,
// which is where this page's modal chrome (backdrop, panel, Escape) lives.
const ACME = {
  name: "acme_notes",
  display_name: "Acme Notes",
  description: "Community-run notes server.",
  url: "https://mcp.acme.example/mcp",
  vendor: "Acme Collective",
  category: "productivity",
  provenance: "community",
  trust: "third_party",
};

// One optional bundled connector, on by operator default: its availability
// row is the switch + clickable state-text pair.
const BUNDLED_IMG = {
  name: "image_generation",
  display_name: "Image generation",
  description: "Bundled image tools.",
  tool_count: 2,
  optional: true,
  enabled_by_default: true,
};

const CATALOG = {
  bundled: [],
  third_party: [BROWSERBASE],
  remote_mcp_enabled: true,
};

// Multi-login seats (#988): two logins under one connection name, the
// unlabeled one default; plus an api_key connection matching the Browserbase
// directory entry.
const GAMMA_PRIMARY = {
  id: "g1",
  name: "gamma",
  url: "https://mcp.gamma.app/mcp",
  transport: "http",
  status: "connected",
  auth_kind: "oauth",
  account: "",
  is_default: true,
  created_at: 1,
  updated_at: 1,
};
const GAMMA_WORK = { ...GAMMA_PRIMARY, id: "g2", account: "work", is_default: false };
const BB_PRIMARY = {
  ...GAMMA_PRIMARY,
  id: "b1",
  name: "browserbase",
  url: BROWSERBASE.url,
  auth_kind: "api_key",
};

const EMPTY_LIST = { servers: [], shares: {}, shared_with_me: [] };

// Stubs every endpoint the page touches on mount; `onAdd` decides what the
// remote-server POST returns; `list` is what GET /api/remote-mcp-servers
// returns (own seats, shares, shared-with-me).
function mockFetch(
  onAdd?: (body: Record<string, unknown>) => { status: number; body: unknown },
  catalog: unknown = CATALOG,
  list: unknown = EMPTY_LIST,
) {
  return vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    // Per-seat actions (set default / rename / sign out / rotate key): 204.
    if (/^\/api\/remote-mcp-servers\/[^/]+\/(default|account|signout|key)$/.test(url)) {
      return jsonResponse(null, 204);
    }
    if (url.startsWith("/api/remote-mcp-servers") && method === "POST") {
      const parsed = JSON.parse(String(init?.body ?? "{}")) as Record<
        string,
        unknown
      >;
      const out = onAdd?.(parsed) ?? { status: 200, body: { id: "srv1" } };
      return jsonResponse(out.body, out.status);
    }
    if (url.startsWith("/api/remote-mcp-servers")) {
      return jsonResponse(list);
    }
    if (url.startsWith("/api/mcp-catalog")) {
      return jsonResponse(catalog);
    }
    if (url.startsWith("/api/connector-prefs")) {
      return jsonResponse({ prefs: [] });
    }
    // /api/orchestrator/mcp-servers (credential-accounts panel) and anything
    // else incidental: empty success.
    return jsonResponse({ servers: [] });
  });
}

function visit(search: string) {
  window.history.replaceState({}, "", `/settings/connections${search}`);
  return render(<ConnectionsPage />);
}

afterEach(() => {
  cleanup();
  window.history.replaceState({}, "", "/settings/connections");
});

// jsdom has no scrollIntoView; the deep-link effect calls it on the card.
beforeAll(() => {
  Element.prototype.scrollIntoView = vi.fn();
});

describe("ConnectionsPage ?connector= deep link", () => {
  it("filters the directory to the entry and opens its key form pre-focused", async () => {
    vi.stubGlobal("fetch", mockFetch());
    visit("?connector=browserbase");

    const form = await screen.findByTestId("dir-form-browserbase");
    expect(form).toBeTruthy();
    // The search box was seeded so the directory shows the linked entry.
    const search = screen.getByLabelText(
      "Search connections",
    ) as HTMLInputElement;
    expect(search.value).toBe("browserbase");
    // One paste away: the key field already holds focus.
    //
    // Asserted through waitFor, not inline. The focus is applied by a passive
    // effect (the card's apiKeyRef focus, page.tsx), and the state update that
    // opens the form comes from the catalog fetch resolving OUTSIDE act — so
    // React schedules that effect on a macrotask. findByTestId above resolves
    // the moment the form NODE appears, which is a commit earlier. There is a
    // genuine window in which the form is in the DOM and focus has not landed
    // yet; on an unloaded machine the flush wins that race every time, and on a
    // loaded CI runner it does not. Sampling document.activeElement at one
    // arbitrary instant is what made this test flaky (it failed once on a
    // docs-only PR, reporting activeElement as <body>). Retrying the assertion
    // tests the same guarantee — focus ends up in the key field — without
    // depending on which tick it lands in.
    const key = screen.getByPlaceholderText(
      "paste your key (stored encrypted, never shown again)",
    ) as HTMLInputElement;
    await waitFor(() => expect(document.activeElement).toBe(key));
    // The one-shot param is stripped, like the OAuth callback params.
    expect(window.location.search).toBe("");

    // A search that shows the card again, its form still open, leaves the
    // focus in the search box.
    search.focus();
    fireEvent.change(search, { target: { value: "pdlike" } });
    await waitFor(() => expect(screen.queryByTestId("dir-card-browserbase")).toBeNull());
    fireEvent.change(search, { target: { value: "browserbase" } });
    await screen.findByTestId("dir-form-browserbase");
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement).toBe(search);
  });

  it("keeps the form the link opened when the connections load after it and show the entry added", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const inner = mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [BB_PRIMARY] });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url.startsWith("/api/remote-mcp-servers") && (init?.method ?? "GET") === "GET") {
          await gate;
        }
        return inner(url, init);
      }),
    );
    visit("?connector=browserbase");
    await screen.findByTestId("dir-form-browserbase");
    release();
    // The saved seat arrives: the card turns to Add another account, its
    // form still open.
    await waitFor(() => within(screen.getByTestId("dir-form-browserbase")).getByText("Account label"));

    // Shown again by a search, it is still open.
    const search = screen.getByLabelText("Search connections") as HTMLInputElement;
    fireEvent.change(search, { target: { value: "pdlike" } });
    await waitFor(() => expect(screen.queryByTestId("dir-card-browserbase")).toBeNull());
    fireEvent.change(search, { target: { value: "browserbase" } });
    expect(await screen.findByTestId("dir-form-browserbase")).toBeTruthy();
  });

  it("does not open a form when the entry is unknown", async () => {
    vi.stubGlobal("fetch", mockFetch());
    visit("?connector=nonexistent");
    await screen.findByLabelText("Search connections");
    expect(screen.queryByTestId("dir-form-browserbase")).toBeNull();
  });
});

// FU-83 (QA #2102): a failed sign-in sends the page back with ?error=<code>,
// which it showed as it came ("Authorization failed: backend_unreachable").
// The notice says what happened in words (connectionCallbackError.ts), and the
// one-shot param is stripped like ?connector=.
//
// FU-85 (QA #2102): the notice is the page's status, not a toast. As a toast
// that stayed until it was dismissed it lay over the top bar on a phone and
// over or under a dialog opened after it; inline at the top of the section it
// is in the reading and tab order like the rest of the page.
describe("ConnectionsPage OAuth callback ?error=", () => {
  const BACKEND_UNREACHABLE =
    "The server couldn’t finish the sign-in. Try signing in again in a moment. If it fails again, tell your administrator.";

  it("words the code the callback sent at the top of the page, until it is dismissed", async () => {
    toasts.length = 0;
    vi.stubGlobal("fetch", mockFetch());
    visit("?error=backend_unreachable");
    const notice = await screen.findByTestId("connections-callback-error");
    expect(notice).toHaveAttribute("role", "alert");
    expect(notice).toHaveTextContent(BACKEND_UNREACHABLE);
    // It comes before the first group, so it is read and tabbed to first.
    const firstGroup = screen.getByRole("heading", { name: "Your connections" });
    expect(notice.compareDocumentPosition(firstGroup) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await waitFor(() => expect(window.location.search).toBe(""));
    // The address drops ?error=, so the notice is the only place the message
    // (which can name a code to pass on) is left: no toast takes it away.
    await screen.findByText(/Nothing added yet/);
    expect(toasts).toEqual([]);
    const dismiss = within(notice).getByRole("button", { name: "Dismiss notification" });
    dismiss.focus();
    fireEvent.click(dismiss);
    expect(screen.queryByTestId("connections-callback-error")).toBeNull();
    // Focus goes on from what followed the notice, not back to the page top.
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement?.closest("section")).not.toBeNull();
  });

  it("shows the callback's error once under StrictMode", async () => {
    // Development StrictMode runs the mount effects twice; a notice that
    // stays until dismissed must still need dismissing once.
    toasts.length = 0;
    vi.stubGlobal("fetch", mockFetch());
    window.history.replaceState({}, "", "/settings/connections?error=backend_unreachable");
    render(
      <StrictMode>
        <ConnectionsPage />
      </StrictMode>,
    );
    await waitFor(() => expect(window.location.search).toBe(""));
    await screen.findByText(/Nothing added yet/);
    expect(screen.getAllByRole("alert").filter((el) => el.textContent?.includes(BACKEND_UNREACHABLE))).toHaveLength(1);
    expect(toasts).toEqual([]);
  });

  it("does not show a sentence a link carries in its place", async () => {
    vi.stubGlobal("fetch", mockFetch());
    visit("?error=Your%20account%20is%20locked.%20Call%20the%20help%20desk");
    expect(await screen.findByTestId("connections-callback-error")).toHaveTextContent(
      "The sign-in couldn’t be completed. Try signing in again. If it fails again, tell your administrator.",
    );
    expect(screen.queryByText(/Call the help desk/)).toBeNull();
  });
});

// "Show all" shows a failure raised while it is open above its cards (#1925).
// FU-85 (QA #2102): a toast repeated it, so a screen reader read the sentence
// twice and on a phone the toast lay over the dialog's title; and the dialog
// repeated the callback's sign-in error, which had nothing to do with it.
describe("ConnectionsPage Show all errors", () => {
  const MANY = Array.from({ length: 6 }, (_, i) => ({
    ...BUNDLED_IMG,
    name: `source-${i}`,
    display_name: `Source ${i}`,
  }));
  function failingPrefs() {
    const base = mockFetch(undefined, { ...CATALOG, bundled: MANY });
    return vi.fn(async (url: string, init?: RequestInit) =>
      url.startsWith("/api/connector-prefs") && init?.method === "PUT"
        ? new Response("db locked", { status: 500 })
        : base(url, init),
    );
  }

  it("shows a failed save once, in the dialog, and no toast", async () => {
    toasts.length = 0;
    vi.stubGlobal("fetch", failingPrefs());
    visit("?error=access_denied");
    fireEvent.click(await screen.findByRole("button", { name: "Show all (6)" }));
    const dialog = await screen.findByRole("dialog", { name: "Included with your workspace" });
    // The sign-in error belongs to the page, not to this list.
    expect(within(dialog).queryByRole("alert")).toBeNull();
    fireEvent.click(within(dialog).getAllByRole("switch")[0]);
    await waitFor(() =>
      expect(within(dialog).getByRole("alert")).toHaveTextContent("db locked"),
    );
    expect(
      screen.getAllByRole("alert").filter((el) => el.textContent?.includes("db locked")),
    ).toHaveLength(1);
    expect(toasts).toEqual([]);
    // Closed, the dialog takes its error with it; it is not toasted late.
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByText("db locked")).toBeNull();
    expect(toasts).toEqual([]);
  });

  it("does not bring back an earlier failure when it opens", async () => {
    toasts.length = 0;
    vi.stubGlobal("fetch", failingPrefs());
    visit("");
    const card = await screen.findByTestId("bundled-card-source-0");
    fireEvent.click(within(card).getAllByRole("switch")[0]);
    // Raised on the page: a toast, as before.
    await waitFor(() => expect(toasts).toEqual(["db locked"]));
    fireEvent.click(screen.getByRole("button", { name: "Show all (6)" }));
    const dialog = await screen.findByRole("dialog", { name: "Included with your workspace" });
    expect(within(dialog).queryByRole("alert")).toBeNull();
  });
});

describe("ConnectionsPage guided api_key add", () => {
  const PAGERDUTY_LIKE = {
    name: "pdlike",
    display_name: "PD-like",
    description: "A vendor that wants a scheme in front of the key and has an EU host.",
    url: "https://mcp.pdlike.example.com/mcp",
    url_variants: [{ id: "eu", label: "EU service region", url: "https://mcp.eu.pdlike.example.com/mcp" }],
    provenance: "official",
    auth: "api_key",
    api_key_header: "Authorization",
    api_key_prefix: "Token token=",
    trust: "third_party",
  };

  it("offers the entry's endpoints as a select and posts the chosen one", async () => {
    let posted: Record<string, unknown> | null = null;
    vi.stubGlobal(
      "fetch",
      mockFetch(
        (body) => {
          posted = body;
          return { status: 200, body: { id: "srv1", tool_count: 2 } };
        },
        { ...CATALOG, third_party: [BROWSERBASE, PAGERDUTY_LIKE] },
      ),
    );
    visit("?connector=pdlike");
    await screen.findByTestId("dir-form-pdlike");
    const select = screen.getByTestId("dir-form-endpoint-pdlike") as HTMLSelectElement;
    expect(select.value).toBe("https://mcp.pdlike.example.com/mcp");
    expect(screen.getByRole("option", { name: /EU service region — mcp\.eu\.pdlike\.example\.com/ })).toBeInTheDocument();
    fireEvent.change(select, { target: { value: "https://mcp.eu.pdlike.example.com/mcp" } });
    fireEvent.change(
      screen.getByPlaceholderText("paste your key (stored encrypted, never shown again)"),
      { target: { value: "u+eu123" } },
    );
    fireEvent.click(screen.getByTestId("dir-form-add-pdlike"));
    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "pdlike",
      url: "https://mcp.eu.pdlike.example.com/mcp",
      auth: "api_key",
      api_key: "u+eu123",
      api_key_prefix: "Token token=",
    });
  });


  it("keeps a half-filled form, but not its key, while a search shows other cards", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, { ...CATALOG, third_party: [BROWSERBASE, PAGERDUTY_LIKE] }));
    visit("");
    const search = (await screen.findByLabelText("Search connections")) as HTMLInputElement;
    fireEvent.change(search, { target: { value: "pdlike" } });
    fireEvent.click(await screen.findByTestId("dir-add-pdlike"));
    fireEvent.change(await screen.findByTestId("dir-form-endpoint-pdlike"), {
      target: { value: "https://mcp.eu.pdlike.example.com/mcp" },
    });
    const key = () => screen.getByPlaceholderText("paste your key (stored encrypted, never shown again)") as HTMLInputElement;
    fireEvent.change(key(), { target: { value: "u+eu123" } });

    fireEvent.change(search, { target: { value: "browserbase" } });
    await waitFor(() => expect(screen.queryByTestId("dir-card-pdlike")).toBeNull());
    fireEvent.change(search, { target: { value: "pdlike" } });

    await screen.findByTestId("dir-form-pdlike");
    expect((screen.getByTestId("dir-form-endpoint-pdlike") as HTMLSelectElement).value).toBe("https://mcp.eu.pdlike.example.com/mcp");
    expect(key().value).toBe("");
  });

  it("does not keep a token typed into the endpoint's own address", async () => {
    const TOKENLY = {
      name: "tokenly",
      display_name: "Tokenly",
      description: "A vendor that takes its token in the URL.",
      url: "https://mcp.tokenly.example.com/mcp?zone={zone}&token={api_token}",
      provenance: "official",
      auth: "none",
      trust: "third_party",
    };
    vi.stubGlobal("fetch", mockFetch(undefined, { ...CATALOG, third_party: [BROWSERBASE, TOKENLY] }));
    visit("");
    const search = (await screen.findByLabelText("Search connections")) as HTMLInputElement;
    fireEvent.change(search, { target: { value: "tokenly" } });
    fireEvent.click(await screen.findByTestId("dir-add-tokenly"));
    const field = (label: string) => screen.getByLabelText(label) as HTMLInputElement;
    fireEvent.change(await screen.findByLabelText("zone"), { target: { value: "eu-1" } });
    fireEvent.change(field("api token"), { target: { value: "tk_secret" } });

    fireEvent.change(search, { target: { value: "browserbase" } });
    await waitFor(() => expect(screen.queryByTestId("dir-card-tokenly")).toBeNull());
    fireEvent.change(search, { target: { value: "tokenly" } });

    await screen.findByTestId("dir-form-tokenly");
    expect(field("zone").value).toBe("eu-1");
    expect(field("api token").value).toBe("");
  });

  it("keeps an account label typed while an add was on its way, and clears the one it sent", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const inner = mockFetch(
      undefined,
      { ...CATALOG, third_party: [BROWSERBASE, PAGERDUTY_LIKE] },
      { ...EMPTY_LIST, servers: [{ ...BB_PRIMARY, id: "pd1", name: "pdlike", url: PAGERDUTY_LIKE.url }] },
    );
    let posted = false;
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url.startsWith("/api/remote-mcp-servers") && init?.method === "POST") {
          posted = true;
          await gate;
        }
        return inner(url, init);
      }),
    );
    visit("");
    const search = (await screen.findByLabelText("Search connections")) as HTMLInputElement;
    fireEvent.change(search, { target: { value: "pdlike" } });
    fireEvent.click(await screen.findByTestId("dir-add-account-pdlike"));
    const label = () => screen.getByTestId("dir-form-account-pdlike") as HTMLInputElement;
    fireEvent.change(await screen.findByTestId("dir-form-account-pdlike"), { target: { value: "work" } });
    fireEvent.change(screen.getByPlaceholderText("paste your key (stored encrypted, never shown again)"), {
      target: { value: "k1" },
    });
    fireEvent.click(screen.getByTestId("dir-form-add-pdlike"));
    await waitFor(() => expect(posted).toBe(true));
    // The card is shown again while the add is on its way, and the next
    // seat's label typed into it.
    fireEvent.change(search, { target: { value: "browserbase" } });
    await waitFor(() => expect(screen.queryByTestId("dir-card-pdlike")).toBeNull());
    fireEvent.change(search, { target: { value: "pdlike" } });
    await screen.findByTestId("dir-form-pdlike");
    fireEvent.change(label(), { target: { value: "personal" } });
    release();

    await waitFor(() => expect(screen.queryByTestId("dir-form-pdlike")).toBeNull());
    fireEvent.click(screen.getByTestId("dir-add-account-pdlike"));
    expect((await screen.findByTestId("dir-form-account-pdlike") as HTMLInputElement).value).toBe("personal");
  });

  it("starts a second seat on the endpoint the first one was added on", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(
        undefined,
        { ...CATALOG, third_party: [BROWSERBASE, PAGERDUTY_LIKE] },
        {
          ...EMPTY_LIST,
          servers: [
            { ...BB_PRIMARY, id: "pd1", name: "pdlike", url: "https://mcp.eu.pdlike.example.com/mcp" },
          ],
        },
      ),
    );
    visit("");
    const card = (await screen.findAllByTestId("dir-card-pdlike"))[0];
    fireEvent.click(within(card).getByTestId("dir-add-account-pdlike"));
    const select = (await within(card).findByTestId("dir-form-endpoint-pdlike")) as HTMLSelectElement;
    expect(select.value).toBe("https://mcp.eu.pdlike.example.com/mcp");
  });

  it("starts a second seat on the first one's endpoint even when the connections load after the card", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const inner = mockFetch(
      undefined,
      { ...CATALOG, third_party: [BROWSERBASE, PAGERDUTY_LIKE] },
      {
        ...EMPTY_LIST,
        servers: [
          { ...BB_PRIMARY, id: "pd1", name: "pdlike", url: "https://mcp.eu.pdlike.example.com/mcp" },
        ],
      },
    );
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url.startsWith("/api/remote-mcp-servers") && (init?.method ?? "GET") === "GET") {
          await gate;
        }
        return inner(url, init);
      }),
    );
    visit("");
    // The card mounts from the catalog alone, before the saved EU seat is known.
    await screen.findAllByTestId("dir-card-pdlike");
    release();
    const card = (await screen.findAllByTestId("dir-card-pdlike"))[0];
    fireEvent.click(await within(card).findByTestId("dir-add-account-pdlike"));
    const select = (await within(card).findByTestId("dir-form-endpoint-pdlike")) as HTMLSelectElement;
    expect(select.value).toBe("https://mcp.eu.pdlike.example.com/mcp");
  });

  it("a connection row's Add another account form shows the scheme, offers the entry's endpoints, and posts both", async () => {
    let posted: Record<string, unknown> | null = null;
    vi.stubGlobal(
      "fetch",
      mockFetch(
        (body) => {
          posted = body;
          return { status: 200, body: { id: "pd2", tool_count: 2 } };
        },
        { ...CATALOG, third_party: [BROWSERBASE, PAGERDUTY_LIKE] },
        {
          ...EMPTY_LIST,
          servers: [
            {
              ...BB_PRIMARY,
              id: "pd1",
              name: "pdlike",
              url: "https://mcp.eu.pdlike.example.com/mcp",
              api_key_prefix: "Token token=",
            },
          ],
        },
      ),
    );
    visit("");
    const group = await screen.findByTestId("remote-group-pdlike");
    fireEvent.click(within(group).getByTestId("add-seat-pdlike"));
    expect(within(group).getByTestId("add-seat-key-note-pdlike")).toHaveTextContent(
      "Sent as Authorization: Token token=<key> — paste only the key.",
    );
    fireEvent.change(within(group).getByLabelText("Account label for the new pdlike login"), {
      target: { value: "work" },
    });
    fireEvent.change(within(group).getByLabelText("API key for the new pdlike login"), {
      target: { value: "u+second" },
    });
    // The new account may live in another region: the form starts on the
    // first seat's EU endpoint and offers the entry's default beside it.
    const endpoint = within(group).getByTestId("add-seat-endpoint-pdlike") as HTMLSelectElement;
    expect(endpoint.value).toBe("https://mcp.eu.pdlike.example.com/mcp");
    fireEvent.change(endpoint, { target: { value: "https://mcp.pdlike.example.com/mcp" } });
    fireEvent.click(within(group).getByTestId("add-seat-submit-pdlike"));
    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "pdlike",
      url: "https://mcp.pdlike.example.com/mcp",
      account: "work",
      api_key: "u+second",
      api_key_prefix: "Token token=",
    });
  });
  it("shows the entry's scheme prefix beside the key field and posts it, so the user pastes only the key", async () => {
    let posted: Record<string, unknown> | null = null;
    vi.stubGlobal(
      "fetch",
      mockFetch(
        (body) => {
          posted = body;
          return { status: 200, body: { id: "srv1", tool_count: 2 } };
        },
        { ...CATALOG, third_party: [BROWSERBASE, PAGERDUTY_LIKE] },
      ),
    );
    visit("?connector=pdlike");
    await screen.findByTestId("dir-form-pdlike");
    expect(screen.getByTestId("dir-form-key-note-pdlike")).toHaveTextContent(
      "Sent as Authorization: Token token=<key> — paste only the key.",
    );
    fireEvent.change(
      screen.getByPlaceholderText("paste your key (stored encrypted, never shown again)"),
      { target: { value: "u+abc123" } },
    );
    fireEvent.click(screen.getByTestId("dir-form-add-pdlike"));
    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "pdlike",
      auth: "api_key",
      api_key: "u+abc123",
      api_key_header: "Authorization",
      api_key_prefix: "Token token=",
    });
  });


  it("sends the manifest's api_key_query with the key", async () => {
    let posted: Record<string, unknown> | null = null;
    vi.stubGlobal(
      "fetch",
      mockFetch((body) => {
        posted = body;
        return { status: 200, body: { id: "srv1", tool_count: 6 } };
      }),
    );
    visit("?connector=browserbase");

    await screen.findByTestId("dir-form-browserbase");
    // The guided form's fields are explicitly label-associated (htmlFor + id).
    expect(screen.getByLabelText("API key")).toHaveAttribute(
      "id",
      "dirFormApiKey-browserbase",
    );
    fireEvent.change(
      screen.getByPlaceholderText(
        "paste your key (stored encrypted, never shown again)",
      ),
      { target: { value: "bb_test_key" } },
    );
    fireEvent.click(screen.getByTestId("dir-form-add-browserbase"));

    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "browserbase",
      url: "https://mcp.browserbase.com/mcp?keepAlive=true",
      auth: "api_key",
      api_key: "bb_test_key",
      api_key_query: "browserbaseApiKey",
    });
  });

  it("keeps the form and the typed key when validation rejects it", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(() => ({
        status: 400,
        body: "the server did not accept this API key",
      })),
    );
    visit("?connector=browserbase");

    await screen.findByTestId("dir-form-browserbase");
    const key = screen.getByPlaceholderText(
      "paste your key (stored encrypted, never shown again)",
    ) as HTMLInputElement;
    fireEvent.change(key, { target: { value: "bb_bad_key" } });
    fireEvent.click(screen.getByTestId("dir-form-add-browserbase"));

    // The rejected add must leave the form open with the value intact so the
    // user can fix the key in place.
    await waitFor(() => {
      expect(screen.getByTestId("dir-form-browserbase")).toBeTruthy();
      expect(key.value).toBe("bb_bad_key");
    });
  });
});

// Accessibility contracts for the page's overlay chrome and its switch rows.
// The dialogs used to hang `role="dialog"` on the full-screen backdrop and
// close it from an onClick on that <div>: a mouse-only dismissal, with focus
// left behind on the page. These lock in the keyboard paths that replaced it.
describe("ConnectionsPage consent dialog", () => {
  const catalogWithConsent = { ...CATALOG, third_party: [BROWSERBASE, ACME] };

  it("takes focus as a labelled dialog and closes on Escape without adding", async () => {
    let posted = false;
    vi.stubGlobal(
      "fetch",
      mockFetch(() => {
        posted = true;
        return { status: 200, body: { id: "srv1" } };
      }, catalogWithConsent),
    );
    visit("");

    // Activate the way a keyboard user does — focus on the trigger, then
    // fire it — so the focus hand-back below is exercised. (fireEvent.click
    // alone does not move focus in jsdom the way a real pointer click does.)
    const addButton = await screen.findByTestId("dir-add-acme_notes");
    addButton.focus();
    fireEvent.click(addButton);
    const dialog = await screen.findByRole("dialog", {
      name: "Connect Acme Notes?",
    });
    // The panel — not the backdrop — is the dialog, and focus moves into it.
    // waitFor for the same reason as the deep-link test above: findByRole
    // resolves when the dialog node appears, and the panel's focus() is a
    // passive effect that may not have run in that tick.
    await waitFor(() => expect(document.activeElement).toBe(dialog));

    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(posted).toBe(false);
    // Dismissing hands focus back to the control that opened the dialog. The
    // hand-back runs on unmount, one tick after the dialog leaves the DOM that
    // the waitFor above is watching for — so this one waits too.
    await waitFor(() => expect(document.activeElement).toBe(addButton));
  });

  it("exposes the click-outside dismissal as a named control", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, catalogWithConsent));
    visit("");

    fireEvent.click(await screen.findByTestId("dir-add-acme_notes"));
    await screen.findByRole("dialog", { name: "Connect Acme Notes?" });
    fireEvent.click(
      screen.getByRole("button", {
        name: "Dismiss the Acme Notes connect dialog",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});

describe("ConnectionsPage availability toggle", () => {
  it("announces one control (the switch) but keeps the state text clickable", async () => {
    const calls: { url: string; init?: RequestInit }[] = [];
    const base = mockFetch(undefined, { ...CATALOG, bundled: [BUNDLED_IMG] });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        calls.push({ url, init });
        return base(url, init);
      }),
    );
    visit("");

    const card = await screen.findByTestId("bundled-card-image_generation");
    expect(
      within(card).getByRole("switch", { name: "Enable Image generation for me" }),
    ).toBeInTheDocument();
    // The state text duplicates that switch, so it is deliberately absent
    // from the accessibility tree instead of being a second, unexplained
    // control next to it…
    expect(
      within(card).queryByRole("button", { name: "On for me" }),
    ).toBeNull();
    // …while remaining the pointer hit target it always was.
    fireEvent.click(within(card).getByText("On for me"));
    await waitFor(() =>
      expect(
        calls.some(
          (c) => c.url === "/api/connector-prefs" && c.init?.method === "PUT",
        ),
      ).toBe(true),
    );
    const put = calls.find(
      (c) => c.url === "/api/connector-prefs" && c.init?.method === "PUT",
    );
    expect(JSON.parse(String(put?.init?.body))).toMatchObject({
      kind: "bundled",
      connector_id: "image_generation",
      enabled: false,
    });
  });
});

// A connector the workspace declares but this deployment has no credentials
// for: the chat Tools library's "Set up in Settings" link lands on its card
// (#connector-<name>), which has no toggles and says who can fix it.
describe("ConnectionsPage needs-setup connectors", () => {
  const BQ = {
    name: "bigquery",
    display_name: "BigQuery Reporting",
    description: "Query the reporting warehouse.",
    tool_count: 2,
    optional: true,
    needs_setup: true,
    category: "data-storage",
  };

  it("renders an anchored card with no toggles and the member copy", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, { ...CATALOG, bundled: [BUNDLED_IMG, BQ] }));
    visit("");
    const card = await screen.findByTestId("bundled-card-bigquery");
    expect(card).toHaveAttribute("id", "connector-bigquery");
    expect(card).toHaveTextContent("Needs setup");
    expect(card).toHaveTextContent("An admin needs to set this up.");
    expect(within(card).queryByRole("switch")).toBeNull();
    // A configured connector's card carries the same anchor scheme.
    expect(await screen.findByTestId("bundled-card-image_generation")).toHaveAttribute(
      "id",
      "connector-image_generation",
    );
  });

  it("ignores a malformed #connector- fragment instead of throwing", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, { ...CATALOG, bundled: [BQ] }));
    window.history.replaceState({}, "", "/settings/connections#connector-%E0%A4%A");
    render(<ConnectionsPage />);
    expect(await screen.findByTestId("bundled-card-bigquery")).toBeInTheDocument();
  });

  it("anchors hosted connections for the Tools library's Manage link", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY] }));
    visit("");
    expect(await screen.findByTestId("remote-group-gamma")).toHaveAttribute("id", "connector-gamma");
  });

  // The chat's "sign in again" card links ?reconnect=<connection id>.
  it("brings the user to the sign-in button of the connection a chat card named", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY, { ...GAMMA_WORK, status: "needs_reauth" }] }));
    visit("?reconnect=g2");
    const button = await screen.findByRole("button", { name: "Sign in" });
    await waitFor(() => expect(button).toHaveFocus());
    expect(button).toHaveAttribute("id", "signIn-g2");
    expect(window.location.search).toBe("");
  });

  it("does nothing for a connection that is not the user's", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY] }));
    visit("?reconnect=someone-elses");
    expect(await screen.findByTestId("remote-group-gamma")).toBeInTheDocument();
    expect(document.body).toHaveFocus();
  });

  it("opens a hidden #connector- deep link and follows another fragment on the same page", async () => {
    const preview = Array.from({ length: 4 }, (_, i) => ({ ...BUNDLED_IMG, name: `image-${i}` }));
    vi.stubGlobal("fetch", mockFetch(undefined, { ...CATALOG, bundled: [...preview, BQ] }));
    const scroll = vi.fn();
    Element.prototype.scrollIntoView = scroll;
    window.history.replaceState({}, "", "/settings/connections#connector-bigquery");
    render(<ConnectionsPage />);
    const dialog = await screen.findByRole("dialog", { name: "Included with your workspace" });
    expect(within(dialog).getByTestId("bundled-card-bigquery")).toBeInTheDocument();
    await waitFor(() => expect(scroll).toHaveBeenCalled());
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByTestId("bundled-card-bigquery")).toBeNull();
    window.location.hash = "#connector-image-0";
    await waitFor(() => expect(scroll).toHaveBeenCalledTimes(2));
    window.location.hash = "#connector-bigquery";
    expect(await screen.findByRole("dialog", { name: "Included with your workspace" })).toBeInTheDocument();
  });
});

// Multiple logins per connection (#988). One visual group per name, one row
// per seat with its account badge; the default seat is marked; "Set default"
// only appears on non-default seats of a multi-seat group; adding a second
// login REQUIRES a label (the backend rejects an unlabeled second seat) and
// the add carries the label plus, for api_key servers, the manifest's key
// transport.
describe("ConnectionsPage multi-login seats", () => {
  // Records every fetch call while delegating to mockFetch.
  function recording(
    onAdd?: (body: Record<string, unknown>) => { status: number; body: unknown },
    list?: unknown,
  ) {
    const calls: { url: string; init?: RequestInit }[] = [];
    const base = mockFetch(onAdd, CATALOG, list);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        calls.push({ url, init });
        return base(url, init);
      }),
    );
    return calls;
  }

  it("groups seats under one name, badges each login, and marks the default", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY, GAMMA_WORK] }),
    );
    visit("");

    const group = await screen.findByTestId("remote-group-gamma");
    expect(within(group).getByText("primary")).toBeInTheDocument();
    expect(within(group).getByText("work")).toBeInTheDocument();
    // Exactly one seat is the default, and only the OTHER one offers to
    // become it.
    expect(within(group).getAllByText("Default")).toHaveLength(1);
    expect(within(group).getAllByRole("button", { name: "Set default" })).toHaveLength(1);
    // Every seat can be renamed.
    expect(within(group).getAllByRole("button", { name: "Rename" })).toHaveLength(2);
    // The seat semantics are explained once, under the multi-seat group.
    expect(within(group).getByText(/Chats use the default login/)).toBeInTheDocument();
  });

  it("badges a row whose directory entry changed and says what to do", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, {
        ...EMPTY_LIST,
        servers: [
          {
            ...GAMMA_PRIMARY,
            catalog_drift: { url: "https://mcp.gamma.example.com/mcp", auth: "api_key" },
          },
        ],
      }),
    );
    visit("");
    const group = await screen.findByTestId("remote-group-gamma");
    expect(within(group).getByText("Directory changed")).toBeInTheDocument();
    expect(
      within(group).getByText(
        /The directory entry of this name now lists the address https:\/\/mcp\.gamma\.example\.com\/mcp and API key sign-in\. Remove this connection and add it again from the directory to take the change, or keep it as it is if you set it up by hand\./,
      ),
    ).toBeInTheDocument();
  });

  it("labels a directory-added row with its card's name and description, keeping the URL", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, {
        ...EMPTY_LIST,
        servers: [{ ...GAMMA_PRIMARY, display_name: "Gamma Decks", description: "Make and edit Gamma decks." }],
      }),
    );
    visit("");
    const group = await screen.findByTestId("remote-group-gamma");
    expect(within(group).getByText("Gamma Decks")).toBeInTheDocument();
    expect(within(group).getByText(/Make and edit Gamma decks\./)).toBeInTheDocument();
    expect(within(group).getByText(/https:\/\/mcp\.gamma\.app\/mcp/)).toBeInTheDocument();
  });

  it("words a key-placement-only change on its own", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, {
        ...EMPTY_LIST,
        servers: [{ ...GAMMA_PRIMARY, catalog_drift: { key_sent_as: "the X-Api-Key header" } }],
      }),
    );
    visit("");
    const group = await screen.findByTestId("remote-group-gamma");
    expect(within(group).getByText("Directory changed")).toBeInTheDocument();
    expect(
      within(group).getByText(
        /The directory entry of this name now lists the key sent in the X-Api-Key header\. Remove/,
      ),
    ).toBeInTheDocument();
  });

  it("shows no directory badge on a row that matches its entry", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY] }),
    );
    visit("");
    const group = await screen.findByTestId("remote-group-gamma");
    expect(within(group).queryByText("Directory changed")).toBeNull();
  });

  it("does not offer Set default on a single-seat group", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY] }),
    );
    visit("");
    const group = await screen.findByTestId("remote-group-gamma");
    expect(within(group).getByText("primary")).toBeInTheDocument();
    expect(within(group).queryByRole("button", { name: "Set default" })).toBeNull();
    expect(within(group).getByRole("button", { name: "Add another account" })).toBeInTheDocument();
  });

  it("Set default POSTs to /{id}/default and reloads the list", async () => {
    const calls = recording(undefined, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY, GAMMA_WORK] });
    visit("");

    const group = await screen.findByTestId("remote-group-gamma");
    const listGets = () =>
      calls.filter((c) => c.url === "/api/remote-mcp-servers" && (c.init?.method ?? "GET") === "GET")
        .length;
    const before = listGets();
    fireEvent.click(within(group).getByRole("button", { name: "Set default" }));
    await waitFor(() =>
      expect(
        calls.some(
          (c) => c.url === "/api/remote-mcp-servers/g2/default" && c.init?.method === "POST",
        ),
      ).toBe(true),
    );
    await waitFor(() => expect(listGets()).toBeGreaterThan(before));
  });

  it("toasts every Set default, even when the message repeats", async () => {
    // setDefaultSeat clears the ERROR banner but not the NOTICE one, and both
    // successes say "Default account updated." Keyed on the message value, the
    // second success changed no state and produced no toast — so switching the
    // default a second time looked like it had done nothing.
    toasts.length = 0;
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, {
        ...EMPTY_LIST,
        servers: [GAMMA_PRIMARY, GAMMA_WORK],
      }),
    );
    visit("");

    const group = await screen.findByTestId("remote-group-gamma");
    fireEvent.click(within(group).getByRole("button", { name: "Set default" }));
    await waitFor(() => expect(toasts.length).toBe(1));

    fireEvent.click(within(group).getByRole("button", { name: "Set default" }));
    await waitFor(() => expect(toasts.length).toBe(2));
    expect(toasts[0]).toBe(toasts[1]);
  });

  it("Rename PUTs the new label to /{id}/account", async () => {
    const calls = recording(undefined, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY, GAMMA_WORK] });
    visit("");

    const group = await screen.findByTestId("remote-group-gamma");
    fireEvent.click(within(group).getAllByRole("button", { name: "Rename" })[1]);
    const input = within(group).getByLabelText("New account label for gamma (work)");
    fireEvent.change(input, { target: { value: "Client B" } });
    fireEvent.click(within(group).getByRole("button", { name: "Save label" }));
    await waitFor(() => {
      const put = calls.find(
        (c) => c.url === "/api/remote-mcp-servers/g2/account" && c.init?.method === "PUT",
      );
      expect(put).toBeTruthy();
      expect(JSON.parse(String(put?.init?.body))).toEqual({ account: "Client B" });
    });
  });

  it("Add another account requires a label and POSTs it (OAuth: no auth key, sign-in prompt)", async () => {
    let posted: Record<string, unknown> | null = null;
    recording(
      (body) => {
        posted = body;
        return { status: 200, body: { id: "g3", name: "gamma", account: "personal" } };
      },
      { ...EMPTY_LIST, servers: [GAMMA_PRIMARY] },
    );
    visit("");

    const group = await screen.findByTestId("remote-group-gamma");
    fireEvent.click(within(group).getByTestId("add-seat-gamma"));
    const submit = within(group).getByTestId("add-seat-submit-gamma") as HTMLButtonElement;
    // No label, no add.
    expect(submit.disabled).toBe(true);
    fireEvent.change(within(group).getByLabelText("Account label for the new gamma login"), {
      target: { value: "personal" },
    });
    expect(submit.disabled).toBe(false);
    fireEvent.click(submit);

    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "gamma",
      url: "https://mcp.gamma.app/mcp",
      account: "personal",
    });
    // OAuth seats omit `auth` (the backend's discovery default) and get the
    // post-add sign-in prompt so the login can start right away.
    expect(posted).not.toHaveProperty("auth");
    expect(posted).not.toHaveProperty("api_key");
    expect(
      await screen.findByRole("dialog", { name: "Sign in to gamma (personal)?" }),
    ).toBeInTheDocument();
  });

  it("Add another account for an api_key connection also takes the key and reuses the manifest's key transport", async () => {
    let posted: Record<string, unknown> | null = null;
    recording(
      (body) => {
        posted = body;
        return { status: 200, body: { id: "b2", tool_count: 6 } };
      },
      { ...EMPTY_LIST, servers: [BB_PRIMARY] },
    );
    visit("");

    const group = await screen.findByTestId("remote-group-browserbase");
    fireEvent.click(within(group).getByTestId("add-seat-browserbase"));
    const submit = within(group).getByTestId("add-seat-submit-browserbase") as HTMLButtonElement;
    fireEvent.change(within(group).getByLabelText("Account label for the new browserbase login"), {
      target: { value: "work" },
    });
    // A label alone is not enough for an api_key seat — the key is required too.
    expect(submit.disabled).toBe(true);
    fireEvent.change(within(group).getByLabelText("API key for the new browserbase login"), {
      target: { value: "bb_second_key" },
    });
    fireEvent.click(submit);

    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "browserbase",
      url: BROWSERBASE.url,
      auth: "api_key",
      account: "work",
      api_key: "bb_second_key",
      api_key_query: "browserbaseApiKey",
    });
  });

  it("an added directory entry offers Add another account through its guided form", async () => {
    let posted: Record<string, unknown> | null = null;
    recording(
      (body) => {
        posted = body;
        return { status: 200, body: { id: "b2", tool_count: 6 } };
      },
      { ...EMPTY_LIST, servers: [BB_PRIMARY] },
    );
    visit("");

    const card = await screen.findByTestId("dir-card-browserbase");
    // The primary Add is spent ("Added"); the second affordance opens the form.
    expect((within(card).getByTestId("dir-add-browserbase") as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(card).getByTestId("dir-add-account-browserbase"));
    await within(card).findByTestId("dir-form-browserbase");
    const add = within(card).getByTestId("dir-form-add-browserbase") as HTMLButtonElement;
    fireEvent.change(
      within(card).getByPlaceholderText("paste your key (stored encrypted, never shown again)"),
      { target: { value: "bb_third_key" } },
    );
    // Key alone is not enough: the second login needs its label.
    expect(add.disabled).toBe(true);
    fireEvent.change(within(card).getByTestId("dir-form-account-browserbase"), {
      target: { value: "personal" },
    });
    expect(add.disabled).toBe(false);
    fireEvent.click(add);

    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "browserbase",
      auth: "api_key",
      account: "personal",
      api_key: "bb_third_key",
      api_key_query: "browserbaseApiKey",
    });
  });

  it("Share with everyone arms first and POSTs the wildcard grantee on the second click", async () => {
    const fetchMock = mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY] });
    vi.stubGlobal("fetch", fetchMock);
    visit("");
    fireEvent.click(await screen.findByRole("button", { name: "Share" }));
    const everyone = await screen.findByTestId("share-everyone-g1");
    const sharePosts = () =>
      fetchMock.mock.calls.filter(
        ([u, i]) => String(u) === "/api/remote-mcp-servers/g1/shares" && i?.method === "POST",
      );
    // First click only arms — granting the whole workspace is not one click.
    fireEvent.click(everyone);
    expect(everyone).toHaveTextContent("Confirm share with everyone");
    expect(sharePosts()).toHaveLength(0);
    fireEvent.click(everyone);
    await waitFor(() => expect(sharePosts()).toHaveLength(1));
    expect(JSON.parse(String(sharePosts()[0][1]?.body))).toEqual({ grantee: "*" });
  });

  it("subscribes the OAuth-return focus refresh once, not on every render", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers: [GAMMA_PRIMARY] }));
    const addSpy = vi.spyOn(window, "addEventListener");
    visit("");
    const share = await screen.findByRole("button", { name: "Share" });
    const focusAdds = () => addSpy.mock.calls.filter(([type]) => type === "focus").length;
    const before = focusAdds();
    expect(before).toBeGreaterThan(0);
    // Any state change re-renders the page; the listener must not be torn
    // down and re-added for it.
    fireEvent.click(share);
    await screen.findByTestId("share-everyone-g1");
    fireEvent.click(share);
    await waitFor(() => expect(screen.queryByTestId("share-everyone-g1")).toBeNull());
    expect(focusAdds()).toBe(before);
  });

  it("shows the owner's account label on shared rows, without Set default", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, {
        ...EMPTY_LIST,
        shared_with_me: [
          { ...GAMMA_WORK, id: "s1", owner: "ann@example.com" },
          { ...GAMMA_WORK, id: "s2", account: "", owner: "bob@example.com" },
        ],
      }),
    );
    visit("");
    await screen.findByText("shared by ann@example.com");
    expect(screen.getByText("work")).toBeInTheDocument();
    expect(screen.getByText("primary")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Set default" })).toBeNull();
  });
});

// A manual-client OAuth entry whose vendor accepts no public clients (GitHub,
// #1006): the secret is required, not "optional" — a blank one used to send
// the user through GitHub's consent screen into an exchange GitHub refused.
const GITHUB = {
  name: "github",
  display_name: "GitHub",
  description: "Repositories, issues, pull requests.",
  url: "https://api.githubcopilot.com/mcp/",
  vendor: "GitHub, Inc.",
  category: "development",
  provenance: "official",
  auth: "oauth",
  client_registration: "manual",
  client_secret: "required",
  setup_hint: "Create a GitHub OAuth App.",
  featured: true,
  trust: "third_party",
};

describe("ConnectionsPage manual OAuth client with a required secret", () => {
  const catalog = { ...CATALOG, third_party: [GITHUB] };

  it("keeps Add disabled until both the client ID and the secret are filled", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, catalog));
    visit("?connector=github");

    await screen.findByTestId("dir-form-github");
    const add = screen.getByTestId("dir-form-add-github") as HTMLButtonElement;
    expect(add.disabled).toBe(true);
    expect(screen.getByText("OAuth client secret")).toBeInTheDocument();
    expect(screen.queryByText(/if your client has one/)).toBeNull();

    fireEvent.change(screen.getByTestId("dir-form-client-id-github"), {
      target: { value: "Iv1.client" },
    });
    // The ID alone used to be enough — that is the blank-secret path that
    // failed only after GitHub's consent screen.
    expect(add.disabled).toBe(true);

    fireEvent.change(screen.getByTestId("dir-form-client-secret-github"), {
      target: { value: "shh" },
    });
    await waitFor(() => expect(add.disabled).toBe(false));
  });

  it("keeps the client ID, but not the secret, for the next time the form opens", async () => {
    vi.stubGlobal("fetch", mockFetch(undefined, { ...catalog, third_party: [GITHUB, BROWSERBASE] }));
    visit("?connector=github");
    await screen.findByTestId("dir-form-github");
    fireEvent.change(screen.getByTestId("dir-form-client-id-github"), { target: { value: "Iv1.client" } });
    fireEvent.change(screen.getByTestId("dir-form-client-secret-github"), { target: { value: "shh" } });
    fireEvent.click(within(screen.getByTestId("dir-form-github")).getByRole("button", { name: "Cancel" }));
    const search = screen.getByLabelText("Search connections") as HTMLInputElement;
    fireEvent.change(search, { target: { value: "browserbase" } });
    await waitFor(() => expect(screen.queryByTestId("dir-card-github")).toBeNull());
    fireEvent.change(search, { target: { value: "github" } });

    fireEvent.click(await screen.findByTestId("dir-add-github"));
    await screen.findByTestId("dir-form-github");
    expect((screen.getByTestId("dir-form-client-id-github") as HTMLInputElement).value).toBe("Iv1.client");
    expect((screen.getByTestId("dir-form-client-secret-github") as HTMLInputElement).value).toBe("");
  });

  it("posts both credentials on Add", async () => {
    let posted: Record<string, unknown> | null = null;
    vi.stubGlobal(
      "fetch",
      mockFetch((body) => {
        posted = body;
        return { status: 200, body: { id: "srv1", name: "github" } };
      }, catalog),
    );
    visit("?connector=github");

    await screen.findByTestId("dir-form-github");
    expect(screen.getByLabelText("OAuth client ID")).toHaveAttribute(
      "id",
      "dirFormClientId-github",
    );
    fireEvent.change(screen.getByTestId("dir-form-client-id-github"), {
      target: { value: "Iv1.client" },
    });
    fireEvent.change(screen.getByTestId("dir-form-client-secret-github"), {
      target: { value: "shh" },
    });
    fireEvent.click(screen.getByTestId("dir-form-add-github"));

    await waitFor(() => expect(posted).not.toBeNull());
    expect(posted).toMatchObject({
      name: "github",
      client_id: "Iv1.client",
      client_secret: "shh",
    });
  });

  it("leaves the secret optional for a manual entry without the flag", async () => {
    const optional = { ...GITHUB, name: "acme_oauth", client_secret: undefined };
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, { ...CATALOG, third_party: [optional] }),
    );
    visit("?connector=acme_oauth");

    await screen.findByTestId("dir-form-acme_oauth");
    const add = screen.getByTestId("dir-form-add-acme_oauth") as HTMLButtonElement;
    expect(screen.getByText(/if your client has one/)).toBeInTheDocument();
    fireEvent.change(screen.getByTestId("dir-form-client-id-acme_oauth"), {
      target: { value: "Iv1.client" },
    });
    await waitFor(() => expect(add.disabled).toBe(false));
  });

  it("renders Create your own connection button and custom connector transport badges", async () => {
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, CATALOG, {
        ...EMPTY_LIST,
        servers: [
          {
            id: "c1",
            name: "acme_crm",
            url: "https://api.acme.example.com",
            transport: "http_tools",
            status: "connected",
            auth_kind: "api_key",
            account: "",
            is_default: true,
            created_at: 1,
            updated_at: 1,
            custom_tools: [{ name: "list_deals" }, { name: "get_deal" }],
          },
          {
            id: "c2",
            name: "legacy_portal",
            url: "https://portal.acme.example.com",
            transport: "playwright",
            status: "connected",
            auth_kind: "api_key",
            account: "",
            is_default: true,
            created_at: 1,
            updated_at: 1,
            custom_tools: [{ name: "export_report" }],
          },
        ],
      }),
    );
    visit("");

    const createBtn = await screen.findByTestId("create-custom-connection-btn");
    expect(createBtn).toHaveTextContent("Build a connection in chat");

    const crmGroup = await screen.findByTestId("remote-group-acme_crm");
    expect(within(crmGroup).getByText("Custom API · 2 tools")).toBeInTheDocument();

    const portalGroup = await screen.findByTestId("remote-group-legacy_portal");
    expect(within(portalGroup).getByText("Browser automation · 1 tool")).toBeInTheDocument();
  });
});

describe("ConnectionsPage Microsoft 365 Entra app setup & mobile layout", () => {
  const MS365_ENTRY = {
    name: "microsoft-365",
    display_name: "Microsoft 365 (Outlook, Teams & OneDrive)",
    description: "Built-in Microsoft Graph connector.",
    url: "https://fleet.elcanotek.com/api/mcp/ms365",
    vendor: "Microsoft",
    category: "productivity",
    provenance: "official",
    auth: "oauth",
    featured: true,
    trust: "third_party",
  };

  const MS365_SEAT = {
    id: "ms1",
    name: "microsoft-365",
    url: "https://fleet.elcanotek.com/api/mcp/ms365",
    transport: "http",
    status: "login_required",
    auth_kind: "oauth",
    account: "",
    is_default: true,
    created_at: 1,
    updated_at: 1,
  };

  it("opens the portalled sheetOnPhone MS365SetupDialog directly from the microsoft-365 row in Your connections", async () => {
    const catalogWithMS365 = {
      ...CATALOG,
      third_party: [MS365_ENTRY],
      oauth_redirect_uri: "https://fleet.elcanotek.com/api/mcp/oauth/callback",
      ms365_config: {
        configured: true,
        source: "db",
        client_id: "68dad9d6-e1aa-4195-9bd5-2e94a0e4a073",
        tenant_id: "5db5070c-2c68-449d-868f-2b0d3407f6d2",
        authorize_redirect_uri:
          "https://fleet.elcanotek.com/api/mcp/oauth/callback",
        can_edit: true,
      },
    };
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, catalogWithMS365, {
        ...EMPTY_LIST,
        servers: [MS365_SEAT],
      }),
    );
    const { container } = visit("");

    const group = await screen.findByTestId("remote-group-microsoft-365");
    const rowConfigureBtn = within(group).getByTestId("row-configure-ms365");
    expect(rowConfigureBtn).toHaveTextContent("Entra app");

    fireEvent.click(rowConfigureBtn);

    const dialog = await screen.findByRole("dialog", {
      name: "Set up Microsoft 365",
    });
    // Portalled to document.body outside the SetSection container so the
    // entrance animation stacking context cannot trap it on mobile.
    expect(container.contains(dialog)).toBe(false);
    expect(document.body.contains(dialog)).toBe(true);
    // sheetOnPhone + dialog layer + mobile full-height sheet classes
    expect(dialog.className).toContain("max-sm:rounded-none");
    expect(dialog.className).toContain("max-sm:h-[100dvh]");
    expect(dialog.parentElement?.className).toContain("z-(--layer-dialog)");
    expect(dialog.parentElement?.className).toContain("px-0 sm:px-4");

    // Redirect URI wraps on mobile (break-all) and truncates on sm+
    const redirectCode = within(dialog).getByTestId("ms365-redirect-uri");
    expect(redirectCode).toHaveTextContent(
      "https://fleet.elcanotek.com/api/mcp/oauth/callback",
    );
    expect(redirectCode.className).toContain("break-all");
    expect(redirectCode.className).toContain("sm:truncate");

    // Inputs are pre-populated with saved Entra IDs and Save is visible
    expect(
      (within(dialog).getByTestId("ms365-client-id-input") as HTMLInputElement)
        .value,
    ).toBe("68dad9d6-e1aa-4195-9bd5-2e94a0e4a073");
    expect(
      (within(dialog).getByTestId("ms365-tenant-id-input") as HTMLInputElement)
        .value,
    ).toBe("5db5070c-2c68-449d-868f-2b0d3407f6d2");
    expect(
      within(dialog).getByTestId("ms365-save-config-btn"),
    ).toHaveTextContent("Save");
    // Header and footer pad for mobile safe areas on full-height phone sheet
    expect(dialog.firstElementChild?.className).toContain(
      "env(safe-area-inset-top)",
    );
    expect(dialog.lastElementChild?.className).toContain(
      "env(safe-area-inset-bottom)",
    );
  });

  it("hides the row Entra app button for non-editors when not env-configured", async () => {
    const catalogReadOnly = {
      ...CATALOG,
      third_party: [MS365_ENTRY],
      ms365_config: {
        configured: true,
        source: "db",
        client_id: "68dad9d6-e1aa-4195-9bd5-2e94a0e4a073",
        tenant_id: "common",
        can_edit: false,
      },
    };
    vi.stubGlobal(
      "fetch",
      mockFetch(undefined, catalogReadOnly, {
        ...EMPTY_LIST,
        servers: [MS365_SEAT],
      }),
    );
    visit("");

    const group = await screen.findByTestId("remote-group-microsoft-365");
    expect(within(group).queryByTestId("row-configure-ms365")).toBeNull();
  });
});

describe("ConnectionsPage browsable connectors directory", () => {
  const NOTION = {
    name: "notion",
    display_name: "Notion",
    description: "Docs and wikis.",
    url: "https://mcp.notion.com/mcp",
    vendor: "Notion Labs",
    category: "productivity",
    provenance: "official",
    auth: "oauth",
    featured: true,
    trust: "third_party",
  };
  const SENTRY = {
    name: "sentry",
    display_name: "Sentry",
    description: "Error tracking and performance monitoring.",
    url: "https://mcp.sentry.dev/mcp",
    vendor: "Functional Software",
    category: "observability",
    provenance: "official",
    auth: "oauth",
    featured: false,
    trust: "third_party",
  };
  const SNOWFLAKE = {
    name: "snowflake",
    display_name: "Snowflake",
    description: "Cloud data warehouse.",
    url: "https://mcp.snowflake.com/mcp",
    vendor: "Snowflake",
    category: "databases",
    provenance: "official",
    auth: "oauth",
    featured: false,
    trust: "third_party",
  };

  it("lets users explore connectors by category pills, category cards, and grouped All view", async () => {
    const directoryCatalog = {
      ...CATALOG,
      third_party: [NOTION, GITHUB, BROWSERBASE, SENTRY, SNOWFLAKE],
    };
    vi.stubGlobal("fetch", mockFetch(undefined, directoryCatalog));
    visit("");

    // Category filter bar and Explore by category grid are rendered
    const catBar = await screen.findByTestId("dir-category-bar");
    expect(within(catBar).getByTestId("dir-cat-popular")).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(within(catBar).getByTestId("dir-cat-all")).toHaveTextContent("All");
    expect(within(catBar).getByTestId("dir-cat-observability")).toHaveTextContent(
      "Observability",
    );

    const catGrid = screen.getByTestId("dir-category-grid");
    expect(
      within(catGrid).getByTestId("dir-cat-card-observability"),
    ).toHaveTextContent("Sentry");

    // Clicking a category card filters to that category and shows the active category header
    fireEvent.click(within(catGrid).getByTestId("dir-cat-card-observability"));
    expect(
      await screen.findByTestId("dir-active-category-header"),
    ).toHaveTextContent("Observability");
    expect(screen.getByTestId("dir-card-sentry")).toBeInTheDocument();
    expect(screen.queryByTestId("dir-card-notion")).toBeNull();

    // Clicking All groups connectors by category with section headers
    fireEvent.click(within(catBar).getByTestId("dir-cat-all"));
    const grouped = await screen.findByTestId("dir-grouped-sections");
    expect(within(grouped).getByTestId("dir-group-productivity")).toBeInTheDocument();
    expect(within(grouped).getByTestId("dir-group-observability")).toBeInTheDocument();
    expect(within(grouped).getByTestId("dir-group-databases")).toBeInTheDocument();

    // Back to Popular resets the category filter
    fireEvent.click(screen.getByTestId("dir-reset-popular"));
    expect(screen.queryByTestId("dir-active-category-header")).toBeNull();
    expect(screen.getByTestId("dir-category-grid")).toBeInTheDocument();
  });
});

describe("ConnectionsPage with remote MCP not configured", () => {
  // The connections read answers 503 remote_mcp_disabled on every load while
  // the server has no remote-MCP bridge. That is a steady state: it used to
  // raise an error toast on each visit, naming two server variables to people
  // who cannot set them.
  it("explains it inline, in the reader's terms, without an error toast", async () => {
    const inner = mockFetch(undefined, { ...CATALOG, remote_mcp_enabled: false });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url.startsWith("/api/remote-mcp-servers") && (init?.method ?? "GET") === "GET") {
          return jsonResponse({ error: "remote_mcp_disabled", detail: "not configured" }, 503);
        }
        return inner(url, init);
      }),
    );
    toasts.length = 0;
    visit("");
    const notes = await screen.findAllByText(/ask your administrator to turn on remote MCP connections/);
    // Once in "Added by you" (in place of "Nothing added yet"), once under the directory.
    expect(notes.length).toBe(2);
    expect(screen.queryByText(/Nothing added yet/)).toBeNull();
    expect(toasts).toEqual([]);
  });

  it("still reports any other failure of the read", async () => {
    const inner = mockFetch();
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url.startsWith("/api/remote-mcp-servers") && (init?.method ?? "GET") === "GET") {
          return jsonResponse({ detail: "try again later" }, 503);
        }
        return inner(url, init);
      }),
    );
    toasts.length = 0;
    toastDurations.length = 0;
    visit("");
    await waitFor(() => expect(toasts.length).toBe(1));
    expect(screen.getByText(/Nothing added yet/)).toBeInTheDocument();
    // An error of the page's own goes after 6 s, as it did.
    expect(toastDurations).toEqual([6000]);
  });
});

// FU-75 (QA #2102): why a seat needs its user again is a line the server
// records in English (status_detail, worded by internal/connstatus), and the
// row showed it as recorded ("signed out — reconnect to use" on a Spanish
// page). Each reason the server words reads in the interface language: a row
// recorded before this change as well, since the wording did not change.
const STATUS_DETAILS = [
  "signed out — reconnect to use",
  "authorization expired — reconnect required",
  "the authorization server no longer recognizes this client — reconnect required",
  "this client is not permitted to refresh access — reconnect required",
  "the login expired and the authorization server issued no refresh token — reconnect to use",
  "the server rejected the stored credential (HTTP 401) — reconnect, or update the key, to use",
];

describe("a seat's status detail", () => {
  for (const [language, shown] of [
    [
      "es",
      [
        "sesión cerrada; restablece la conexión para usarla",
        "la autorización ha caducado; hay que restablecer la conexión",
        "el servidor de autorización ya no reconoce este cliente; hay que restablecer la conexión",
        "este cliente no tiene permiso para renovar el acceso; hay que restablecer la conexión",
        "la sesión ha caducado y el servidor de autorización no ha emitido ningún token de actualización; restablece la conexión para usarla",
        "el servidor rechazó la credencial guardada (HTTP 401); restablece la conexión o actualiza la clave para usarla",
      ],
    ],
    [
      "pt",
      [
        "sessão encerrada; reconecte para usá-la",
        "a autorização expirou; é necessário reconectar",
        "o servidor de autorização já não reconhece este cliente; é necessário reconectar",
        "este cliente não tem permissão para renovar o acesso; é necessário reconectar",
        "a sessão expirou e o servidor de autorização não emitiu nenhum token de atualização; reconecte para usá-la",
        "o servidor recusou a credencial salva (HTTP 401); reconecte ou atualize a chave para usá-la",
      ],
    ],
  ] as const) {
    it(`${language}: reads in the interface language`, async () => {
      const servers = STATUS_DETAILS.map((detail, index) => ({
        ...GAMMA_PRIMARY,
        id: `s${index}`,
        name: `conn${index}`,
        status: "needs_reauth",
        auth_kind: index === STATUS_DETAILS.length - 1 ? "api_key" : "oauth",
        status_detail: detail,
      }));
      vi.stubGlobal("fetch", mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers }));
      window.history.replaceState({}, "", `/settings/connections?lang=${language}`);
      vi.resetModules();
      try {
        const { default: Localized } = await import("./page");
        render(<Localized />);
        for (const text of shown) {
          expect(await screen.findByText(text)).toBeInTheDocument();
        }
        for (const detail of STATUS_DETAILS) {
          expect(screen.queryByText(detail)).toBeNull();
        }
      } finally {
        cleanup();
        window.history.replaceState({}, "", "/settings/connections");
        vi.resetModules();
      }
    });
  }

  it("en: reads as the server recorded it", async () => {
    const servers = STATUS_DETAILS.map((detail, index) => ({
      ...GAMMA_PRIMARY,
      id: `s${index}`,
      name: `conn${index}`,
      status: "needs_reauth",
      status_detail: detail,
    }));
    vi.stubGlobal("fetch", mockFetch(undefined, CATALOG, { ...EMPTY_LIST, servers }));
    visit("");
    for (const detail of STATUS_DETAILS) {
      expect(await screen.findByText(detail)).toBeInTheDocument();
    }
  });
});
