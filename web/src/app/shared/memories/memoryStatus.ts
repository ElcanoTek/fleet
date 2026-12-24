import { tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// How a memory stands (suggested, active, expired, retired) and the counts and
// filters both memory managers build on it. What a chat is given is the
// server's answer (`injection`, `expired`), never worked out here again.

import type { ChatMemoryUse, UserMemory } from "@/app/shared/lib/memoriesApi";

/** A proposal still waiting for Save or Skip: not a memory yet. */
export const isSuggestion = (m: UserMemory): boolean => m.source === "proposed" && m.retired_at == null;

export type MemoryFilter = "active" | "always" | "relevance" | "expired" | "retired" | "team" | "auto";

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
    case "team":
      return !retired && !m.expired && Boolean(m.team_chats);
    case "auto":
      return !retired && !m.expired && m.origin === "auto";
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
    team: count("team"),
    auto: count("auto"),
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

/**
 * What the chat the manager was opened from uses of the user's memories, in
 * one line; null for a chat only they can read, which uses them all.
 */
export function chatMemoryText(chat: ChatMemoryUse | null, allowed: number): string | null {
  if (!chat?.shared) return null;
  switch (chat.memories) {
    case "all":
      return tr("This chat is shared, but only you have written in it so far, so the assistant uses all your memories here. Once someone else writes, it stops using those you have not allowed in team chats.");
    case "team_chats":
      return allowed === 0
        ? tr("This chat is shared with your team, and you have not allowed any memory in team chats, so the assistant uses none of yours here.")
        : tCount(
            allowed,
            "This chat is shared with your team, so the assistant uses only the 1 memory you allow in team chats.",
            "This chat is shared with your team, so the assistant uses only the {0} memories you allow in team chats.",
          );
    default:
      return tr("This chat is not limited to your team, so the assistant uses none of your own memories here.");
  }
}
