import { useSyncExternalStore } from "react";
import { getBootstrap } from "@/app/lib/bootstrap";
import { t as tr } from "@/app/lib/i18n";

// Centralized browser-session expiry state and proactive /api/session watch.
//
// Fleet's elcano_session cookie carries a 24-hour absolute deadline and a
// 12-hour idle deadline (ADR-0064). A long-lived open tab used to discover its
// expiry only when an upload or chat mutation failed with a raw 401
// `{"error":"Unauthorized"}`. This store keeps one shared reactive flag across
// the whole SPA:
//   - Reactive: any authenticated fetch/XHR that observes HTTP 401 calls
//     notifySessionExpired() (never on 403, 5xx, or network errors — see
//     chat/ui/bootstrapFailure.ts for why redirecting on non-401 causes login
//     loops).
//   - Proactive: startSessionExpiryWatch() schedules a single timer against
//     the earliest known deadline (expires_at / idle_expires_at from the boot
//     payload or GET /api/session) and probes GET /api/session when the tab
//     wakes (visibilitychange / focus / online). Only a real HTTP 401 flips
//     the flag; HTTP 200 refreshes the stored deadlines.

export type SessionDeadlineMetadata = {
  expires_at?: unknown;
  idle_expires_at?: unknown;
};

// Error thrown when an authenticated mutation (upload, chat send) fails with
// HTTP 401. Callers check `err instanceof SessionExpiredError` so they can
// preserve draft/attachments cleanly without showing a raw error banner.
export class SessionExpiredError extends Error {
  constructor() {
    super(tr("Your session has expired. Sign in again to continue."));
    this.name = "SessionExpiredError";
  }
}

// Small buffer past the server's unix-second deadline so the server's
// `exp*1000 < now` check has crossed by the time the proactive probe lands.
export const DEADLINE_BUFFER_MS = 1_000;
// Minimum spacing between non-overdue wake probes (visibilitychange/focus/online).
export const WAKE_PROBE_COOLDOWN_MS = 30_000;
// Backoff when our local clock is past the reported deadline yet the server
// answered 200 (client clock ahead) or was temporarily unreachable (5xx/network).
export const POST_PROBE_BACKOFF_MS = 60_000;
// JS timers clamp delays above 2^31 - 1 ms (~24.8 days).
const MAX_TIMER_DELAY_MS = 2_147_483_647;

let sessionExpired = false;
let expiresAtMs: number | null = null;
let idleExpiresAtMs: number | null = null;
let inFlight: Promise<boolean> | null = null;
let lastProbedAt = 0;
let timerId: number | null = null;
let watchCount = 0;
const listeners = new Set<() => void>();

function emit(): void {
  for (const listener of listeners) listener();
}

function clearDeadlineTimer(): void {
  if (timerId !== null) {
    window.clearTimeout(timerId);
    timerId = null;
  }
}

function parseEpochSeconds(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) && value > 0
    ? value * 1000
    : null;
}

function earliestDeadlineMs(): number | null {
  if (expiresAtMs !== null && idleExpiresAtMs !== null) {
    return Math.min(expiresAtMs, idleExpiresAtMs);
  }
  return expiresAtMs ?? idleExpiresAtMs;
}

function scheduleDeadlineTimer(minDelayMs = 0): void {
  clearDeadlineTimer();
  if (watchCount <= 0 || sessionExpired || typeof window === "undefined") return;
  const deadline = earliestDeadlineMs();
  if (deadline === null) return;
  const remaining = deadline - Date.now() + DEADLINE_BUFFER_MS;
  const delay = Math.min(MAX_TIMER_DELAY_MS, Math.max(minDelayMs, remaining));
  timerId = window.setTimeout(() => {
    timerId = null;
    if (sessionExpired || watchCount <= 0) return;
    const latest = earliestDeadlineMs();
    if (latest !== null && latest - Date.now() + DEADLINE_BUFFER_MS > 0) {
      scheduleDeadlineTimer();
      return;
    }
    if (typeof document !== "undefined" && document.visibilityState === "hidden") {
      return;
    }
    void probeSession();
  }, delay);
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function getSnapshot(): boolean {
  return sessionExpired;
}

function getServerSnapshot(): boolean {
  return false;
}

/** Reactive subscription to whether the current browser session has expired. */
export function useSessionExpired(): boolean {
  return useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot);
}

/** Synchronous snapshot of whether the current browser session has expired. */
export function isSessionExpired(): boolean {
  return sessionExpired;
}

/** Marks the browser session as expired and alerts subscribers once. */
export function notifySessionExpired(): void {
  clearDeadlineTimer();
  if (sessionExpired) return;
  sessionExpired = true;
  emit();
}

/**
 * Updates the known session deadlines from a boot payload or GET /api/session
 * response (unix epoch seconds) and re-arms the proactive deadline timer.
 */
export function recordSessionDeadlines(
  meta: SessionDeadlineMetadata | null | undefined,
): void {
  if (!meta) return;
  const nextExp = parseEpochSeconds(meta.expires_at);
  const nextIdle = parseEpochSeconds(meta.idle_expires_at);
  if (nextExp === null && nextIdle === null) return;
  if (nextExp !== null) {
    expiresAtMs = nextExp;
    // elcano_auth sessions omit idle_expires_at; clear any older idle value
    // when a fresh server payload carries expires_at without idle_expires_at.
    idleExpiresAtMs = nextIdle;
  } else if (nextIdle !== null) {
    idleExpiresAtMs = nextIdle;
  }
  if (watchCount > 0 && !sessionExpired) {
    scheduleDeadlineTimer();
  }
}

/**
 * Probes GET /api/session once (sharing any in-flight probe).
 *
 * ONLY HTTP 401 marks the session expired. HTTP 403 (valid session, not
 * provisioned), 5xx (restarting/unreachable server), and network errors leave
 * the session untouched so we never cause a login loop.
 *
 * Resolves to false when the session is confirmed expired (401), true otherwise.
 */
export function probeSession(): Promise<boolean> {
  if (sessionExpired) return Promise.resolve(false);
  if (!inFlight) {
    inFlight = fetchSessionProbe().finally(() => {
      inFlight = null;
    });
  }
  return inFlight;
}

async function fetchSessionProbe(): Promise<boolean> {
  lastProbedAt = Date.now();
  try {
    const res = await fetch("/api/session", { cache: "no-store" });
    if (res.status === 401) {
      notifySessionExpired();
      return false;
    }
    if (res.ok) {
      const data = (await res.json().catch(() => null)) as SessionDeadlineMetadata | null;
      if (data) recordSessionDeadlines(data);
      if (!sessionExpired) {
        const deadline = earliestDeadlineMs();
        if (deadline !== null && deadline - Date.now() + DEADLINE_BUFFER_MS <= 0) {
          // Client clock is ahead of the server, which just confirmed the
          // session is still live. Back off rather than spinning at 0 ms.
          scheduleDeadlineTimer(POST_PROBE_BACKOFF_MS);
        }
      }
      return true;
    }
    // 403, 5xx, etc.: never mark expired. Back off if locally overdue.
    if (!sessionExpired) {
      const deadline = earliestDeadlineMs();
      if (deadline !== null && deadline - Date.now() + DEADLINE_BUFFER_MS <= 0) {
        scheduleDeadlineTimer(POST_PROBE_BACKOFF_MS);
      }
    }
    return true;
  } catch {
    // Offline or transient network error: never mark expired.
    if (!sessionExpired) {
      const deadline = earliestDeadlineMs();
      if (deadline !== null && deadline - Date.now() + DEADLINE_BUFFER_MS <= 0) {
        scheduleDeadlineTimer(POST_PROBE_BACKOFF_MS);
      }
    }
    return true;
  }
}

/**
 * Starts the tab-wide session expiry watcher: arms the deadline timer from the
 * bootstrap session metadata and probes /api/session on tab wake
 * (visibilitychange, focus, online). Returns its cleanup function.
 */
export function startSessionExpiryWatch(): () => void {
  watchCount += 1;
  if (expiresAtMs === null && idleExpiresAtMs === null) {
    recordSessionDeadlines(getBootstrap().session);
  } else {
    scheduleDeadlineTimer();
  }

  const probeOnWake = () => {
    if (sessionExpired) return;
    if (typeof document !== "undefined" && document.visibilityState === "hidden") {
      return;
    }
    const deadline = earliestDeadlineMs();
    const overdue = deadline !== null && Date.now() >= deadline;
    if (!overdue && lastProbedAt > 0 && Date.now() - lastProbedAt < WAKE_PROBE_COOLDOWN_MS) {
      return;
    }
    void probeSession();
  };

  document.addEventListener("visibilitychange", probeOnWake);
  window.addEventListener("focus", probeOnWake);
  window.addEventListener("online", probeOnWake);

  return () => {
    watchCount = Math.max(0, watchCount - 1);
    if (watchCount === 0) clearDeadlineTimer();
    document.removeEventListener("visibilitychange", probeOnWake);
    window.removeEventListener("focus", probeOnWake);
    window.removeEventListener("online", probeOnWake);
  };
}

/** Test seam: clears all module state between test cases. */
export function __resetSessionExpiryForTests(): void {
  clearDeadlineTimer();
  sessionExpired = false;
  expiresAtMs = null;
  idleExpiresAtMs = null;
  inFlight = null;
  lastProbedAt = 0;
  watchCount = 0;
  listeners.clear();
}
