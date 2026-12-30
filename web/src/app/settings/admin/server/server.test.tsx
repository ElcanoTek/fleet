import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import AdminServerPage, { ServerStatsView } from "./page";
import { jsonResponse, textResponse } from "@/test/fetch";

vi.mock("@/app/lib/navigation", () => ({ useRouter: () => ({ replace: vi.fn() }) }));
vi.mock("../../useIsAdmin", () => ({ useIsAdmin: () => "admin" }));

const STATS = {
  available: true,
  sampled_at: "2026-07-14T12:00:00Z",
  hostname: "fleet-box",
  platform: "linux/amd64",
  uptime_seconds: 90061,
  cpu: { available: true, cores: 8, usage_percent: 37.5, load_1: 0.5, load_5: 0.4, load_15: 0.3 },
  memory: { available: true, total_bytes: 8 * 1024 ** 3, used_bytes: 3 * 1024 ** 3, available_bytes: 5 * 1024 ** 3, swap_total_bytes: 0, swap_used_bytes: 0 },
  disk: { available: true, path: "/", total_bytes: 100 * 1024 ** 3, used_bytes: 25 * 1024 ** 3, available_bytes: 75 * 1024 ** 3, usage_percent: 25 },
  network: { available: true, interfaces: 1, received_bytes: 10 * 1024 ** 3, transmitted_bytes: 2 * 1024 ** 3, receive_bytes_per_second: 1536, transmit_bytes_per_second: 512 },
  agents: {
    active_agents_total: 6,
    active_chat_turns: 2,
    running_tasks: 1,
    queued_tasks: 4,
    completed_tasks_today: 18,
    failed_tasks_today: 0,
    tool_calls_24h: 420,
    tool_calls_total: 3100,
    active_conversations_24h: 19,
    llm_calls_today: 95,
    llm_cost_today_usd: 14.5,
    sandbox_pool_size: 4,
    sandbox_pool_available: 3,
    db_pool_in_use: 2,
    db_pool_idle: 6,
    db_pool_size: 8,
    mcp_servers_enabled: 11,
    mcp_servers_total: 14,
    goroutines: 64,
    process_memory_mb: 128.4,
    fleet_version: "v2026.11.10.6",
  },
  warnings: [],
};

afterEach(() => {
  cleanup();
});

const STORAGE = {
  disk_total_bytes: 100 * 1024 ** 3,
  disk_available_bytes: 75 * 1024 ** 3,
  uploads: { path: "./data/attachments/uploads", bytes: 2 * 1024 ** 3, files: 12 },
  temp_uploads: { path: "./data/temp_uploads", bytes: 512 * 1024 ** 2, files: 3 },
  workspaces: { path: "workspace", bytes: 4 * 1024 ** 3, files: 200 },
  conversations_total: 42,
  conversations_pinned: 5,
  conversations_protected: 9,
  reclaimable_conversations: 7,
  default_days: 30,
  largest_workspaces: [
    { conversation_id: "0b6f2c1e-1111-2222-3333-444455556666", bytes: 3 * 1024 ** 3, title: "big analysis", user_email: "u@x.com", pinned: false, orphaned: false },
  ],
};

// Serve each endpoint its own payload — the page fetches host stats AND
// the storage accounting on mount.
const routedFetch = (stats: unknown = STATS, storage: unknown = STORAGE) =>
  vi.fn().mockImplementation((input: RequestInfo | URL) => {
    const url = String(input);
    const body = url.includes("/api/admin/storage") ? storage : stats;
    return Promise.resolve(jsonResponse(body));
  });

describe("AdminServerPage", () => {
  it("renders lightweight CPU, memory, disk, and network host metrics", async () => {
    vi.stubGlobal("fetch", routedFetch());
    render(<AdminServerPage />);

    const panel = await screen.findByTestId("server-stats-panel");
    expect(panel).toHaveTextContent("37.5%");
    expect(panel).toHaveTextContent("8 logical cores");
    expect(panel).toHaveTextContent("1d 1h");
    expect(panel).toHaveTextContent("fleet-box");
    expect(panel).toHaveTextContent("5.00 GB available");
    expect(panel).toHaveTextContent("75.0 GB available");
    expect(panel).toHaveTextContent("1.50 KB/s");
    expect(screen.getByLabelText("Memory: 37.5% used")).toBeInTheDocument();
    expect(screen.getByLabelText("Root disk: 25.0% used")).toBeInTheDocument();
  });

  it("manually refreshes and surfaces partial-collection warnings", async () => {
    const fetchMock = routedFetch({ ...STATS, warnings: ["network statistics unavailable"] });
    vi.stubGlobal("fetch", fetchMock);
    render(<AdminServerPage />);
    await screen.findByTestId("server-stats-panel");
    expect(screen.getByTestId("server-stats-warnings")).toHaveTextContent("network statistics unavailable");
    const before = fetchMock.mock.calls.length;
    fireEvent.click(screen.getByRole("button", { name: "Refresh server stats" }));
    await waitFor(() => expect(fetchMock.mock.calls.length).toBeGreaterThan(before));
  });

  it("renders the storage panel with tree totals and the cleanup preview", async () => {
    vi.stubGlobal("fetch", routedFetch());
    render(<AdminServerPage />);

    const panel = await screen.findByTestId("storage-panel");
    expect(panel).toHaveTextContent("Attachment uploads");
    expect(panel).toHaveTextContent("2.00 GB");
    expect(panel).toHaveTextContent("big analysis");
    expect(panel).toHaveTextContent("u@x.com");
    // Cleanup preview names the reclaimable count from the API.
    expect(panel).toHaveTextContent("would remove 7 conversations");
    expect(screen.getByTestId("storage-cleanup-run")).toBeEnabled();
  });

  it("says uploads are kept while the server is still recording which chats use them", async () => {
    vi.stubGlobal(
      "fetch",
      routedFetch(STATS, { ...STORAGE, upload_references: { complete: false, through_id: 4000, upto_id: 9000 } }),
    );
    render(<AdminServerPage />);

    const notice = await screen.findByTestId("storage-upload-references-pending");
    expect(notice).toHaveTextContent("message 4000 of 9000 checked");
    expect(notice).toHaveTextContent("keep every file uploaded in a chat");
  });

  it("shows no upload-record notice once the record is complete", async () => {
    vi.stubGlobal(
      "fetch",
      routedFetch(STATS, { ...STORAGE, upload_references: { complete: true, through_id: 9000, upto_id: 9000 } }),
    );
    render(<AdminServerPage />);

    await screen.findByTestId("storage-panel");
    expect(screen.queryByTestId("storage-upload-references-pending")).toBeNull();
  });

  it("associates the cleanup controls with their visible labels", async () => {
    vi.stubGlobal("fetch", routedFetch());
    render(<AdminServerPage />);

    await screen.findByTestId("storage-panel");
    expect(screen.getByLabelText(/Cutoff/)).toHaveAttribute(
      "id",
      "cleanupDays",
    );
    expect(screen.getByLabelText("Delete unpinned chats")).toHaveAttribute(
      "id",
      "cleanupDeleteChats",
    );
    expect(screen.getByLabelText("Delete old uploaded files")).toHaveAttribute(
      "id",
      "cleanupSweepFiles",
    );
  });

  it("runs cleanup only after the inline confirm's second click", async () => {
    const CLEANED = {
      deleted_conversations: 7,
      removed_workspaces: 3,
      removed_upload_files: 1,
      removed_temp_files: 0,
      bytes_freed: 1024 ** 3,
    };
    const fetchMock = vi.fn().mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const body = url.includes("/storage/cleanup") && init?.method === "POST"
        ? CLEANED
        : url.includes("/api/admin/storage")
          ? STORAGE
          : STATS;
      return Promise.resolve(jsonResponse(body));
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<AdminServerPage />);
    const run = await screen.findByTestId("storage-cleanup-run");
    const posts = () =>
      fetchMock.mock.calls.filter(([u, i]) => String(u).includes("/storage/cleanup") && i?.method === "POST");
    // First click arms; nothing is deleted yet.
    fireEvent.click(run);
    expect(run).toHaveTextContent("Permanently delete");
    expect(posts()).toHaveLength(0);
    // Second click fires the POST and the result line reports what went.
    fireEvent.click(run);
    await waitFor(() => expect(posts()).toHaveLength(1));
    expect(await screen.findByTestId("storage-cleanup-result")).toHaveTextContent(
      "Removed 7 conversations, 3 workspace dirs, and 1 file",
    );
  });

  it("keeps the cutoff a whole number of days within the server's maximum", async () => {
    const fetchMock = vi.fn().mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const body = url.includes("/storage/cleanup") && init?.method === "POST"
        ? { deleted_conversations: 0, removed_workspaces: 0, removed_upload_files: 0, removed_temp_files: 0, bytes_freed: 0 }
        : url.includes("/api/admin/storage")
          ? STORAGE
          : STATS;
      return Promise.resolve(jsonResponse(body));
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<AdminServerPage />);
    const run = await screen.findByTestId("storage-cleanup-run");
    const input = screen.getByLabelText(/Cutoff/);
    expect(input).toHaveAttribute("max", "36500");

    // A six-digit cutoff once overflowed the server's duration and deleted
    // every unprotected conversation; the form caps it at 100 years.
    fireEvent.change(input, { target: { value: "110000" } });
    expect(input).toHaveValue(36500);
    fireEvent.change(input, { target: { value: "2.7" } });
    expect(input).toHaveValue(2);
    fireEvent.change(input, { target: { value: "110000" } });

    fireEvent.click(run);
    fireEvent.click(run);
    const posts = () =>
      fetchMock.mock.calls.filter(([u, i]) => String(u).includes("/storage/cleanup") && i?.method === "POST");
    await waitFor(() => expect(posts()).toHaveLength(1));
    const sent = JSON.parse(String(posts()[0][1]?.body)) as { older_than_days: number };
    expect(sent.older_than_days).toBe(36500);
  });

  it("keeps the last good host sample on screen when a poll fails", async () => {
    let fail = false;
    const fetchMock = vi.fn().mockImplementation((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/api/admin/storage")) {
        return Promise.resolve(jsonResponse(STORAGE));
      }
      if (fail) return Promise.resolve(textResponse("", 502));
      return Promise.resolve(jsonResponse(STATS));
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<AdminServerPage />);
    await screen.findByTestId("server-stats-panel");

    fail = true;
    fireEvent.click(screen.getByRole("button", { name: "Refresh server stats" }));
    const banner = await screen.findByTestId("server-stats-error");
    expect(banner).toHaveTextContent("502");
    expect(banner).toHaveTextContent("showing the last successful sample");
    // The panel — with its numbers — is still there under the banner.
    expect(screen.getByTestId("server-stats-panel")).toHaveTextContent("8 logical cores");

    // The next good poll clears the banner.
    fail = false;
    fireEvent.click(screen.getByRole("button", { name: "Refresh server stats" }));
    await waitFor(() => expect(screen.queryByTestId("server-stats-error")).toBeNull());
  });

  it("shows only the banner when the very first sample fails", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: RequestInfo | URL) =>
        Promise.resolve(
          String(input).includes("/api/admin/storage")
            ? jsonResponse(STORAGE)
            : textResponse("", 500),
        ),
      ),
    );
    render(<AdminServerPage />);
    expect(await screen.findByTestId("server-stats-error")).toHaveTextContent("500");
    expect(screen.queryByTestId("server-stats-panel")).toBeNull();
    expect(screen.queryByTestId("server-stats-loading")).toBeNull();
  });

  it("reports a failed cleanup beside the button and keeps the statistics up", async () => {
    const fetchMock = vi.fn().mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/storage/cleanup") && init?.method === "POST") {
        return Promise.resolve(textResponse("sweep refused", 500));
      }
      const body = url.includes("/api/admin/storage") ? STORAGE : STATS;
      return Promise.resolve(jsonResponse(body));
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<AdminServerPage />);
    const run = await screen.findByTestId("storage-cleanup-run");
    fireEvent.click(run);
    fireEvent.click(run);
    const failure = await screen.findByTestId("storage-cleanup-error");
    expect(failure).toHaveTextContent("Cleanup failed: sweep refused");
    // The failure used to land in the load-error state, which unmounted the
    // whole panel as "Storage statistics unavailable: …".
    expect(screen.getByTestId("storage-panel")).toBeInTheDocument();
    expect(screen.queryByTestId("storage-error")).toBeNull();
    expect(screen.getByTestId("storage-cleanup-run")).toBeEnabled();
  });

  it("only quotes the reclaimable count while the cutoff matches the server default", async () => {
    vi.stubGlobal("fetch", routedFetch());
    render(<AdminServerPage />);
    const preview = await screen.findByTestId("storage-cleanup-preview");
    expect(preview).toHaveTextContent("A cleanup at 30 days would remove 7 conversations");

    // The server counted at ITS default (30 days); a different cutoff must not
    // borrow that number.
    fireEvent.change(screen.getByLabelText(/Cutoff/), { target: { value: "7" } });
    expect(preview).toHaveTextContent("At the default 30-day cutoff a cleanup would remove 7 conversations");
    expect(preview).toHaveTextContent("the count at 7 days isn't known until it runs");
    expect(preview).not.toHaveTextContent("A cleanup at 7 days would remove");

    // A cutoff of 1 day has messages of its own (it read "at 1 days").
    fireEvent.change(screen.getByLabelText(/Cutoff/), { target: { value: "1" } });
    expect(preview).toHaveTextContent("At the default 30-day cutoff a cleanup would remove 7 conversations; the count at 1 day isn't known until it runs.");

    fireEvent.change(screen.getByLabelText(/Cutoff/), { target: { value: "30" } });
    expect(preview).toHaveTextContent("A cleanup at 30 days would remove 7 conversations");
  });

  it("degrades to an error banner when the storage endpoint is missing", async () => {
    // Older server: /api/admin/storage returns a non-storage payload.
    vi.stubGlobal("fetch", routedFetch(STATS, { error: "not found" }));
    render(<AdminServerPage />);
    await screen.findByTestId("server-stats-panel");
    expect(await screen.findByTestId("storage-error")).toHaveTextContent("storage stats unavailable on this server");
  });

  it("renders bot activity and hides destructive cleanup button when allowCleanup=false", async () => {
    vi.stubGlobal("fetch", routedFetch());
    render(<ServerStatsView allowCleanup={false} />);

    const agentPanel = await screen.findByTestId("server-agent-stats-panel");
    expect(agentPanel).toHaveTextContent("2 chat · 1 task bot");
    expect(agentPanel).toHaveTextContent("420");
    expect(agentPanel).toHaveTextContent("3,100 total tool calls logged");

    await screen.findByTestId("storage-panel");
    expect(screen.queryByTestId("storage-cleanup-run")).toBeNull();
    expect(screen.getByTestId("storage-readonly-note")).toHaveTextContent(
      "Settings → Admin → Server",
    );
  });
});

// The Server & Live Agents tab of /analytics renders this view too (#2105 QA):
// in Spanish and Portuguese its figures and the server's known host warnings
// show translated, and a warning this UI does not know stays as sent.
for (const language of ["es", "pt"] as const) {
  it(`${language}: the DB pool, a minutes-only uptime and the known host warnings are translated`, async () => {
    window.history.replaceState({}, "", `/?lang=${language}`);
    vi.resetModules();
    try {
      const { translate } = await import("@/app/lib/i18n");
      const t = (source: string, values: unknown[] = []) => translate(language, source, values);
      const { ServerStatsView: Localized } = await import("./page");
      vi.stubGlobal(
        "fetch",
        routedFetch({ ...STATS, uptime_seconds: 12 * 60, warnings: ["network statistics unavailable", "a warning from a newer server"] }),
      );
      render(<Localized allowCleanup={false} />);
      const agents = await screen.findByTestId("server-agent-stats-panel");
      expect(agents).toHaveTextContent(t("{0} / {1} DB conns", [2, 8]));
      expect(agents).not.toHaveTextContent("DB conns");
      const panel = screen.getByTestId("server-stats-panel");
      expect(panel).toHaveTextContent(t("{0}m", [12]));
      expect(screen.getByTestId("server-stats-warnings")).toHaveTextContent(
        `${t("network statistics unavailable")}; a warning from a newer server.`,
      );
      expect(screen.getByTestId("server-stats-warnings")).not.toHaveTextContent("network statistics unavailable");
    } finally {
      cleanup();
      window.history.replaceState({}, "", "/");
      vi.resetModules();
    }
  });
}

// FU-70 (QA #2102): "{0} usados" and "{0} disponibles" agree with their amount
// in Spanish and Portuguese, so one byte read "1 B usados". Each label has its
// one-form; any amount above a byte is written with decimals ("1,00 KB"),
// which Spanish counts in the plural, and so does the Portuguese catalog, by
// the European rule it keeps (docs/LOCALIZATION.md).
const at = (n: number) => ({
  ...STATS,
  memory: { available: true, total_bytes: 8 * 1024 ** 3, used_bytes: n, available_bytes: n, swap_total_bytes: 2 * 1024 ** 3, swap_used_bytes: n },
  disk: { available: true, path: "/", total_bytes: 100 * 1024 ** 3, used_bytes: n, available_bytes: n, usage_percent: 0 },
});
for (const [language, one, many] of [
  ["es", ["1 B usado", "1 B disponible · 1 B de intercambio usado", "1 B libre de 100 GB"], ["1,00 KB usados", "1,00 KB disponibles · 1,00 KB de intercambio usados", "2 B libres de 100 GB"]],
  ["pt", ["1 B utilizado", "1 B disponível · 1 B de swap utilizado", "1 B livre de 100 GB"], ["1,00 KB utilizados", "1,00 KB disponíveis · 1,00 KB de swap utilizados", "2 B livres de 100 GB"]],
] as const) {
  it(`${language}: a byte amount and the word that agrees with it, at 1 B and above`, async () => {
    window.history.replaceState({}, "", `/?lang=${language}`);
    vi.resetModules();
    try {
      const { ServerStatsView: Localized } = await import("./page");
      for (const [n, disk, expected] of [[1, 1, one], [1024, 2, many]] as const) {
        vi.stubGlobal("fetch", routedFetch(at(n), { ...STORAGE, disk_available_bytes: disk }));
        render(<Localized allowCleanup={false} />);
        const panel = await screen.findByTestId("server-stats-panel");
        expect(panel).toHaveTextContent(expected[0]);
        expect(panel).toHaveTextContent(expected[1]);
        expect(await screen.findByTestId("storage-panel")).toHaveTextContent(expected[2]);
        cleanup();
      }
    } finally {
      cleanup();
      window.history.replaceState({}, "", "/");
      vi.resetModules();
    }
  });
}
