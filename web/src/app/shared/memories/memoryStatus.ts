import { tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// How a memory stands (suggested, active, expired, retired) and the counts and
// filters both memory managers build on it. What a chat is given is the
// server's answer (`injection`, `expired`), never worked out here again.

import type { UserMemory } from "@/app/shared/lib/memoriesApi";

/** A proposal still waiting for Save or Skip: not a memory yet. */
export const isSuggestion = (m: UserMemory): boolean => m.source === "proposed" && m.retired_at == null;

export type MemoryFilter = "active" | "always" | "relevance" | "expired" | "retired";

function matches(m: UserMemory, filter: MemoryFilter): boolean {
  if (isSuggestion(m)) return false;
  const retired = m.retired_at != null;
  switch (filter) {
    case "retired":
      return retired;
    case "expired":
      return !retired && Boolean(m.expired);
    case "active":
      return !retired && !m.expired;
    default:
      return m.injection === filter;
  }
}

export type MemoryCounts = Record<MemoryFilter, number>;

export function memoryCounts(memories: UserMemory[]): MemoryCounts {
  const count = (filter: MemoryFilter) => memories.filter((m) => matches(m, filter)).length;
  return {
    active: count("active"),
    always: count("always"),
    relevance: count("relevance"),
    expired: count("expired"),
    retired: count("retired"),
  };
}

/** The saved memories a manager lists. `kind` "" is every kind. */
export function filterMemories(
  memories: UserMemory[],
  { filter, kind, query }: { filter: MemoryFilter; kind: string; query: string },
): UserMemory[] {
  const q = query.trim().toLowerCase();
  return memories.filter(
    (m) =>
      matches(m, filter) &&
      (!kind || (m.kind || "fact") === kind) &&
      (!q || `${m.content} ${m.kind ?? ""} ${m.source}`.toLowerCase().includes(q)),
  );
}

/**
 * "12 active · up to 50 injected per chat: 5 always included, 7 matched by
 * relevance · 2 expired". Each count picks its own words, so a participle
 * agrees with it ("1 activo", "3 activos").
 */
export function memorySummaryText(counts: MemoryCounts, cap: number | null): string {
  const parts = [tCount(counts.active, "1 active memory", "{0} active memories")];
  if (cap !== null) {
    const always = tCount(counts.always, "1 always included", "{0} always included");
    const relevance = tCount(counts.relevance, "1 matched by relevance", "{0} matched by relevance");
    parts.push(tr("up to {0} injected per chat: {1}, {2}", [cap, always, relevance]));
  }
  if (counts.expired > 0) parts.push(tCount(counts.expired, "1 expired memory", "{0} expired memories"));
  return parts.join(" · ");
}
