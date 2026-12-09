import { afterEach, describe, expect, it, vi } from "vitest";
import {
  AGENT_CAPACITY_POLL_MS,
  AGENT_CAPACITY_STALE_MS,
  AGENT_CAPACITY_TIMEOUT_MS,
  _resetAgentCapacityForTests,
  agentCapacitySupported,
  cachedAgentCapacity,
  capacityTone,
  fetchAgentCapacity,
  parseAgentCapacity,
  subscribeAgentCapacity,
  type AgentCapacity,
} from "./agentCapacity";

const BODY = { total: 8, in_use: 5, available: 3, scheduled: 4, interactive: 1, scheduled_max: 6 };

afterEach(() => {
  _resetAgentCapacityForTests();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function stubFetch(impl: (url: string, init?: RequestInit) => Promise<Response>) {
  const fn = vi.fn(impl);
  vi.stubGlobal("fetch", fn);
  return fn;
}

function reading(over: Partial<AgentCapacity>): AgentCapacity {
  const base = { total: 8, in_use: 0, scheduled: 0, scheduled_max: 6, ...over };
  return { ...base, available: base.total - base.in_use, interactive: base.in_use - base.scheduled };
}

describe("fetchAgentCapacity", () => {
  it("reads /api/agent-capacity once for concurrent callers", async () => {
    const fetchMock = stubFetch(async () => Response.json(BODY));
    const [a, b] = await Promise.all([fetchAgentCapacity(), fetchAgentCapacity()]);
    expect(a).toEqual(BODY);
    expect(b).toEqual(BODY);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/agent-capacity",
      expect.objectContaining({ cache: "no-store", signal: expect.any(AbortSignal) }),
    );
  });

  it("reuses a reading on remount but re-reads when asked for a fresh one", async () => {
    const fetchMock = stubFetch(async () => Response.json(BODY));
    await fetchAgentCapacity();
    await fetchAgentCapacity();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await fetchAgentCapacity({ fresh: true });
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("keeps the last reading through a short outage, then drops it", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const fetchMock = stubFetch(async () => Response.json(BODY));
    await fetchAgentCapacity();
    fetchMock.mockImplementation(async () => new Response("bad gateway", { status: 502 }));
    expect(await fetchAgentCapacity({ fresh: true })).toEqual(BODY);
    vi.setSystemTime(Date.now() + AGENT_CAPACITY_STALE_MS + 1);
    fetchMock.mockImplementation(async () => {
      throw new TypeError("Failed to fetch");
    });
    expect(await fetchAgentCapacity({ fresh: true })).toBeNull();
    expect(agentCapacitySupported()).toBe(true);
  });

  it("gives up on a read that never answers, so a stale reading drops and the next poll re-reads", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const timeout = new AbortController();
    const timeoutSpy = vi.spyOn(AbortSignal, "timeout").mockReturnValue(timeout.signal);
    const fetchMock = stubFetch(async () => Response.json(BODY));
    await fetchAgentCapacity();

    // A read that hangs until its signal fires (a stalled network).
    fetchMock.mockImplementation(
      (_url, init) =>
        new Promise((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () => reject(init.signal?.reason));
        }),
    );
    vi.setSystemTime(Date.now() + AGENT_CAPACITY_STALE_MS + 1);
    const stalled = fetchAgentCapacity({ fresh: true });
    expect(timeoutSpy).toHaveBeenLastCalledWith(AGENT_CAPACITY_TIMEOUT_MS);
    timeout.abort(new DOMException("signal timed out", "TimeoutError"));
    expect(await stalled).toBeNull();

    fetchMock.mockImplementation(async () => Response.json(BODY));
    expect(await fetchAgentCapacity({ fresh: true })).toEqual(BODY);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it.each([501, 404])("turns itself off on a %i (a server without the endpoint)", async (status) => {
    const fetchMock = stubFetch(async () => Response.json({ error: "x" }, { status }));
    expect(await fetchAgentCapacity()).toBeNull();
    expect(agentCapacitySupported()).toBe(false);
    expect(await fetchAgentCapacity({ fresh: true })).toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});

describe("subscribeAgentCapacity", () => {
  it("runs one shared poll for every subscriber and tells each of them", async () => {
    vi.useFakeTimers();
    const fetchMock = stubFetch(async () => Response.json(BODY));
    const sidebar = vi.fn();
    const composer = vi.fn();
    const unsubSidebar = subscribeAgentCapacity(sidebar);
    const unsubComposer = subscribeAgentCapacity(composer);
    await vi.advanceTimersByTimeAsync(0);
    // Both asked for a reading at once; the one read served both.
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(cachedAgentCapacity()).toEqual(BODY);
    expect(sidebar).toHaveBeenCalled();
    expect(composer).toHaveBeenCalled();

    await vi.advanceTimersByTimeAsync(AGENT_CAPACITY_POLL_MS);
    expect(fetchMock).toHaveBeenCalledTimes(2);

    // The poll runs while anyone is subscribed, and stops with the last.
    unsubSidebar();
    await vi.advanceTimersByTimeAsync(AGENT_CAPACITY_POLL_MS);
    expect(fetchMock).toHaveBeenCalledTimes(3);
    unsubComposer();
    await vi.advanceTimersByTimeAsync(AGENT_CAPACITY_POLL_MS * 3);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it("stops polling a server without the endpoint", async () => {
    vi.useFakeTimers();
    const fetchMock = stubFetch(async () => Response.json({ error: "x" }, { status: 501 }));
    const unsubscribe = subscribeAgentCapacity(() => {});
    await vi.advanceTimersByTimeAsync(AGENT_CAPACITY_POLL_MS * 3);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(cachedAgentCapacity()).toBeNull();
    unsubscribe();
  });
});

describe("parseAgentCapacity", () => {
  it("derives free and chat counts from the busy total, never trusting them blindly", () => {
    expect(parseAgentCapacity({ total: 8, in_use: 9, scheduled: 12, scheduled_max: 20 })).toEqual({
      total: 8,
      in_use: 8,
      available: 0,
      scheduled: 8,
      interactive: 0,
      scheduled_max: 8,
    });
  });

  it.each([null, "8", {}, { total: 0, in_use: 0 }, { total: 8 }, { total: 8, in_use: -1 }, { total: 8.5, in_use: 1 }])(
    "rejects %j",
    (body) => {
      expect(parseAgentCapacity(body)).toBeNull();
    },
  );
});

describe("capacityTone", () => {
  it("is full only when no slot is free, busy at a quarter or less left", () => {
    expect(capacityTone(reading({ in_use: 8 }))).toBe("full");
    expect(capacityTone(reading({ in_use: 7 }))).toBe("busy");
    expect(capacityTone(reading({ in_use: 6 }))).toBe("busy");
    expect(capacityTone(reading({ in_use: 5 }))).toBe("ok");
    expect(capacityTone(reading({ in_use: 0 }))).toBe("ok");
  });

  it("calls a small pool busy with one slot left", () => {
    expect(capacityTone(reading({ total: 2, in_use: 1, scheduled_max: 2 }))).toBe("busy");
    expect(capacityTone(reading({ total: 1, in_use: 0, scheduled_max: 1 }))).toBe("busy");
  });
});
