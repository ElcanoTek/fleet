import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setBootstrapForTest } from "@/app/lib/bootstrap";
import {
  __resetSessionExpiryForTests,
  DEADLINE_BUFFER_MS,
  isSessionExpired,
  notifySessionExpired,
  POST_PROBE_BACKOFF_MS,
  probeSession,
  recordSessionDeadlines,
  SessionExpiredError,
  startSessionExpiryWatch,
  useSessionExpired,
  WAKE_PROBE_COOLDOWN_MS,
} from "./sessionExpiry";

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function setVisibility(state: DocumentVisibilityState) {
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => state,
  });
}

describe("sessionExpiry", () => {
  let fetchMock: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    __resetSessionExpiryForTests();
    setBootstrapForTest(null);
    setVisibility("visible");
    fetchMock = vi.fn(async () => jsonResponse({ email: "alice@example.com" }));
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.useRealTimers();
    setBootstrapForTest(null);
    vi.unstubAllGlobals();
  });

  it("notifies reactive subscribers when notifySessionExpired is called", () => {
    const { result } = renderHook(() => useSessionExpired());
    expect(result.current).toBe(false);
    expect(isSessionExpired()).toBe(false);

    act(() => notifySessionExpired());

    expect(result.current).toBe(true);
    expect(isSessionExpired()).toBe(true);
    expect(new SessionExpiredError().message).toBe(
      "Your session has expired. Sign in again to continue.",
    );
  });

  it("marks the session expired ONLY on HTTP 401, never on 403, 5xx, or network errors", async () => {
    const { result } = renderHook(() => useSessionExpired());

    fetchMock.mockResolvedValueOnce(jsonResponse({ error: "not_a_member" }, 403));
    await act(() => probeSession());
    expect(result.current).toBe(false);

    fetchMock.mockResolvedValueOnce(new Response("bad gateway", { status: 502 }));
    await act(() => probeSession());
    expect(result.current).toBe(false);

    fetchMock.mockResolvedValueOnce(new Response("server error", { status: 500 }));
    await act(() => probeSession());
    expect(result.current).toBe(false);

    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await act(() => probeSession());
    expect(result.current).toBe(false);

    fetchMock.mockResolvedValueOnce(jsonResponse({ error: "Unauthorized" }, 401));
    await act(() => probeSession());
    expect(result.current).toBe(true);
    expect(fetchMock).toHaveBeenLastCalledWith("/api/session", { cache: "no-store" });

    // Once expired, the same answers leave it expired.
    for (const status of [401, 403, 502]) {
      fetchMock.mockResolvedValueOnce(jsonResponse({ error: "x" }, status));
      expect(await act(() => probeSession())).toBe(false);
      expect(result.current).toBe(true);
    }
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    expect(await act(() => probeSession())).toBe(false);
    expect(result.current).toBe(true);
  });

  it.each(["focus", "visibilitychange"])(
    "recovers on %s when /api/session answers 200 after a sign-in in another tab",
    async (wake) => {
      vi.useFakeTimers();
      const t0 = 1_750_000_000_000;
      vi.setSystemTime(t0);
      setBootstrapForTest({
        session: { email: "alice@example.com", expires_at: t0 / 1000 + 10 },
      });
      const { result } = renderHook(() => useSessionExpired());
      const stop = startSessionExpiryWatch();
      const comeBack = () =>
        act(async () => {
          (wake === "focus" ? window : document).dispatchEvent(new Event(wake));
          await vi.advanceTimersByTimeAsync(0);
        });

      fetchMock.mockResolvedValueOnce(jsonResponse({ error: "Unauthorized" }, 401));
      await act(() => vi.advanceTimersByTimeAsync(10_000 + DEADLINE_BUFFER_MS));
      expect(result.current).toBe(true);

      // Back before signing in: still expired. The next return follows within
      // the wake cooldown and must probe all the same.
      fetchMock.mockResolvedValueOnce(jsonResponse({ error: "Unauthorized" }, 401));
      await comeBack();
      expect(result.current).toBe(true);

      const renewed = Date.now() / 1000 + 600;
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ email: "alice@example.com", expires_at: renewed }),
      );
      await comeBack();
      expect(result.current).toBe(false);
      expect(fetchMock).toHaveBeenCalledTimes(3);

      // The new session's deadline is watched like the first one's.
      fetchMock.mockResolvedValueOnce(jsonResponse({ error: "Unauthorized" }, 401));
      await act(() => vi.advanceTimersByTimeAsync(600_000 + DEADLINE_BUFFER_MS));
      expect(result.current).toBe(true);
      stop();
    },
  );

  it("stays expired when a different account signed in", async () => {
    setBootstrapForTest({ session: { email: "alice@example.com" } });
    notifySessionExpired();
    fetchMock.mockResolvedValueOnce(jsonResponse({ email: "bob@example.com" }));
    expect(await probeSession()).toBe(false);
    expect(isSessionExpired()).toBe(true);
  });

  it("a 200 to a probe sent before the expiry does not clear it", async () => {
    let resolve!: (res: Response) => void;
    fetchMock.mockImplementationOnce(() => new Promise<Response>((r) => (resolve = r)));
    const probe = probeSession();
    notifySessionExpired();
    resolve(jsonResponse({ email: "alice@example.com" }));
    expect(await probe).toBe(false);
    expect(isSessionExpired()).toBe(true);
  });

  it("deduplicates overlapping in-flight probes", async () => {
    let resolve!: (res: Response) => void;
    fetchMock.mockImplementationOnce(() => new Promise<Response>((r) => (resolve = r)));

    const first = probeSession();
    const second = probeSession();
    expect(fetchMock).toHaveBeenCalledTimes(1);

    resolve(jsonResponse({ email: "alice@example.com" }));
    await Promise.all([first, second]);
  });

  it("probes when the earliest known deadline (idle or absolute) passes", async () => {
    vi.useFakeTimers();
    const t0 = 1_750_000_000_000;
    vi.setSystemTime(t0);

    // idle_expires_at is earlier than expires_at; timer should fire at idle_expires_at + buffer.
    setBootstrapForTest({
      session: {
        email: "alice@example.com",
        expires_at: t0 / 1000 + 3600,
        idle_expires_at: t0 / 1000 + 60,
      },
    });

    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        email: "alice@example.com",
        expires_at: t0 / 1000 + 3600,
        idle_expires_at: t0 / 1000 + 180,
      }),
    );

    const stop = startSessionExpiryWatch();
    expect(fetchMock).not.toHaveBeenCalled();

    // Advance just before idle_expires_at + buffer: no probe yet.
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchMock).not.toHaveBeenCalled();

    // Cross the buffer: probe fires and refreshes idle_expires_at to t0 + 180s.
    await vi.advanceTimersByTimeAsync(DEADLINE_BUFFER_MS);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(isSessionExpired()).toBe(false);

    // Now the renewed idle deadline expires and server answers 401.
    fetchMock.mockResolvedValueOnce(jsonResponse({ error: "Unauthorized" }, 401));
    await vi.advanceTimersByTimeAsync(120_000 + DEADLINE_BUFFER_MS);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(isSessionExpired()).toBe(true);

    stop();
  });

  it("backs off rather than spinning when client clock is ahead of the server", async () => {
    vi.useFakeTimers();
    const t0 = 1_750_000_000_000;
    vi.setSystemTime(t0);

    // Server returns a deadline already in the past according to our fast client clock.
    fetchMock.mockResolvedValue(
      jsonResponse({
        email: "alice@example.com",
        expires_at: t0 / 1000 - 10,
      }),
    );

    const stop = startSessionExpiryWatch();
    recordSessionDeadlines({ expires_at: t0 / 1000 + 5 });

    await vi.advanceTimersByTimeAsync(5_000 + DEADLINE_BUFFER_MS);
    expect(fetchMock).toHaveBeenCalledTimes(1);

    // Should NOT spin at 0 ms while waiting out the backoff window.
    await vi.advanceTimersByTimeAsync(POST_PROBE_BACKOFF_MS - 1_000);
    expect(fetchMock).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(1_000);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(isSessionExpired()).toBe(false);

    stop();
  });

  it("probes on visibilitychange / focus when waking, throttled by cooldown unless overdue", async () => {
    vi.useFakeTimers();
    const t0 = 1_750_000_000_000;
    vi.setSystemTime(t0);

    setBootstrapForTest({
      session: {
        email: "alice@example.com",
        expires_at: t0 / 1000 + 300,
      },
    });
    const stop = startSessionExpiryWatch();

    // First wake probes immediately.
    setVisibility("visible");
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    // Immediate focus right after visibilitychange is within cooldown: skipped.
    window.dispatchEvent(new Event("focus"));
    await act(async () => {});
    expect(fetchMock).toHaveBeenCalledTimes(1);

    // After cooldown, focus probes again.
    await vi.advanceTimersByTimeAsync(WAKE_PROBE_COOLDOWN_MS);
    window.dispatchEvent(new Event("focus"));
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));

    // Hidden tab does not probe when deadline passes, but probes immediately upon becoming visible.
    setVisibility("hidden");
    fetchMock.mockResolvedValueOnce(jsonResponse({ error: "Unauthorized" }, 401));
    await vi.advanceTimersByTimeAsync(300_000);
    expect(fetchMock).toHaveBeenCalledTimes(2);

    setVisibility("visible");
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.waitFor(() => expect(isSessionExpired()).toBe(true));
    expect(fetchMock).toHaveBeenCalledTimes(3);

    stop();
  });
});
