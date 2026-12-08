// agentCapacity — the box's concurrent-agent slots, GET /api/agent-capacity
// (internal/httpapi/agent_capacity.go). The sidebar's indicator reads it so
// "the workspace is at capacity" is never a surprise: the same limiter that
// turns a chat message away when every slot is busy answers this read.
//
// Every page renders its own sidebar, so the indicator mounts again on each
// navigation. The last reading is kept here and shown at once on the next
// mount, and a read already in flight is shared, so moving between pages
// costs no extra requests. A failed read keeps the last reading for a short
// while (a blip should not make the indicator flicker) and then drops it, so
// stale numbers are never shown as current. A 501 (a server without the
// endpoint wired) or a 404 (one older than it) turns the indicator off for
// the rest of the page's life: it cannot start answering without a deploy,
// and the deploy reloads the page.

export type AgentCapacity = {
  /** Agents that may run at once (FLEET_MAX_CONCURRENT_AGENTS). */
  total: number;
  /** Running now; `available` is the rest. */
  in_use: number;
  available: number;
  /** Of `in_use`: background tasks, and chat turns (patrol runs included). */
  scheduled: number;
  interactive: number;
  /** The most background tasks that may run at once; the rest are kept for chats. */
  scheduled_max: number;
};

/** How often the indicator re-reads while the tab is visible. */
export const AGENT_CAPACITY_POLL_MS = 15_000;
/** A reading is fresh enough to show without a new read on mount. */
const FRESH_MS = 5_000;
/** How long a reading outlives failed re-reads before it is dropped. */
export const AGENT_CAPACITY_STALE_MS = 45_000;
/**
 * A read that has not answered by then fails. Without it a stalled request
 * would be the shared in-flight read for every later poll, so the last
 * reading would stay on screen past the stale limit and nothing would re-read.
 */
export const AGENT_CAPACITY_TIMEOUT_MS = 10_000;

let cached: AgentCapacity | null = null;
let cachedAt = 0;
let unsupported = false;
let inflight: Promise<AgentCapacity | null> | null = null;

/** The last reading, if it is still current enough to show. */
export function cachedAgentCapacity(): AgentCapacity | null {
  return cached;
}

/** Whether this server answers the endpoint at all. */
export function agentCapacitySupported(): boolean {
  return !unsupported;
}

/**
 * Reads the pool. Resolves to the reading to show (the new one, the last one
 * after a recent failure, or null). `fresh` skips the short reuse window.
 */
export function fetchAgentCapacity(opts: { fresh?: boolean } = {}): Promise<AgentCapacity | null> {
  if (unsupported) return Promise.resolve(null);
  if (!opts.fresh && cached && Date.now() - cachedAt < FRESH_MS) return Promise.resolve(cached);
  if (inflight) return inflight;
  const p = readAgentCapacity().finally(() => {
    if (inflight === p) inflight = null;
  });
  inflight = p;
  return p;
}

async function readAgentCapacity(): Promise<AgentCapacity | null> {
  try {
    // The signal also bounds reading the body below.
    const res = await fetch("/api/agent-capacity", {
      cache: "no-store",
      signal: AbortSignal.timeout(AGENT_CAPACITY_TIMEOUT_MS),
    });
    if (res.status === 501 || res.status === 404) {
      unsupported = true;
      cached = null;
      return null;
    }
    if (!res.ok) return failed();
    const reading = parseAgentCapacity(await res.json());
    if (!reading) return failed();
    cached = reading;
    cachedAt = Date.now();
    return reading;
  } catch {
    return failed();
  }
}

function failed(): AgentCapacity | null {
  if (cached && Date.now() - cachedAt > AGENT_CAPACITY_STALE_MS) cached = null;
  return cached;
}

function count(v: unknown): number | null {
  return typeof v === "number" && Number.isInteger(v) && v >= 0 ? v : null;
}

/** Validates the wire shape; null for anything the indicator cannot draw. */
export function parseAgentCapacity(body: unknown): AgentCapacity | null {
  if (!body || typeof body !== "object") return null;
  const b = body as Record<string, unknown>;
  const total = count(b.total);
  const inUse = count(b.in_use);
  if (total === null || total < 1 || inUse === null) return null;
  const busy = Math.min(inUse, total);
  const scheduled = Math.min(count(b.scheduled) ?? 0, busy);
  return {
    total,
    in_use: busy,
    available: total - busy,
    scheduled,
    interactive: busy - scheduled,
    scheduled_max: Math.min(count(b.scheduled_max) ?? total, total),
  };
}

export type CapacityTone = "ok" | "busy" | "full";

/**
 * The indicator's colour: full when no slot is free (a chat message is turned
 * away), busy when a quarter or less is left (at least one slot), ok otherwise.
 */
export function capacityTone(c: AgentCapacity): CapacityTone {
  if (c.available <= 0) return "full";
  if (c.available <= Math.max(1, Math.floor(c.total / 4))) return "busy";
  return "ok";
}

/** Test seam: forget everything between cases. */
export function _resetAgentCapacityForTests(): void {
  cached = null;
  cachedAt = 0;
  unsupported = false;
  inflight = null;
}
