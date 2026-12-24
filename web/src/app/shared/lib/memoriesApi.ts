// memoriesApi — the personal-memory record and its requests, shared by
// chat's memory manager (chat/ui/useChatMemories.ts) and Settings → Memories
// (#2008). Each surface keeps its own wording: a failed request throws a
// MemoriesApiError whose message is responseErrorText(res, `fail`), the
// server's reason or "<fail> (NNN)", and whose status lets a caller treat a
// 401 its own way (Settings goes to sign-in).

import { responseErrorText } from "@/app/lib/responseError";

export type UserMemory = {
  id: string;
  content: string;
  source: "manual" | "chat" | string;
  kind?: string;
  origin?: string;
  conversation_id?: string;
  pinned?: boolean;
  valid_from?: number;
  valid_to?: number;
  learned_at?: number;
  retired_at?: number;
  retired_by?: string;
  /** The saved memory a suggestion would replace. */
  supersedes?: string;
  /** Its valid_to has passed, so no chat is given it. */
  expired?: boolean;
  /** How a chat gets it: every time, when it fits, or (absent) never. */
  injection?: "always" | "relevance";
  /** Allowed in chats shared with the user's team (ADR-0129); on a suggestion,
   * what its card preselects. */
  team_chats?: boolean;
  created_at: number;
  updated_at: number;
};

export const MEMORY_KINDS = [
  "fact",
  "preference",
  "identity",
  "constraint",
  "context",
] as const;

export class MemoriesApiError extends Error {
  readonly status: number;
  constructor(message: string, status: number) {
    super(message);
    this.name = "MemoriesApiError";
    this.status = status;
  }
}

async function check(res: Response, fail: string): Promise<Response> {
  if (!res.ok) throw new MemoriesApiError(await responseErrorText(res, fail), res.status);
  return res;
}

const memoryUrl = (id: string) => `/api/memories/${encodeURIComponent(id)}`;

/** Which of the caller's memories one chat uses: the server's answer, by the
 * rule their next message there would get. */
export type ChatMemoryUse = { shared: boolean; memories: "all" | "team_chats" | "none"; team_only?: boolean };

/** The caller's personal memories, and how many of them one chat is given. */
export type MemoryList = {
  memories: UserMemory[];
  injectionCap: number | null;
  /** The caller's team, "" for none: without one there are no team chats. */
  team: string;
  /** The chat asked about, when the caller can write in it. */
  chat: ChatMemoryUse | null;
};

/** GET /api/memories, saying as well how `conversationId` uses them. */
export async function listMemories(fail: string, conversationId?: string | null): Promise<MemoryList> {
  const query = conversationId ? `?conversation_id=${encodeURIComponent(conversationId)}` : "";
  const res = await check(await fetch(`/api/memories${query}`, { cache: "no-store" }), fail);
  const data = (await res.json()) as {
    memories?: UserMemory[];
    injection_cap?: number;
    team?: string;
    chat?: ChatMemoryUse;
  };
  return {
    memories: data.memories ?? [],
    injectionCap: data.injection_cap ?? null,
    team: data.team ?? "",
    chat: data.chat ?? null,
  };
}

/** POST /api/memories (new) or PATCH /api/memories/{id} (edit): content and kind,
 * and for a new one whether team chats may use it (left out: the server's default). */
export async function saveMemory(
  input: { id?: string | null; content: string; kind: string; teamChats?: boolean },
  fail: string,
): Promise<void> {
  await check(
    await fetch(input.id ? memoryUrl(input.id) : "/api/memories", {
      method: input.id ? "PATCH" : "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        content: input.content,
        kind: input.kind,
        team_chats: input.id ? undefined : input.teamChats,
      }),
    }),
    fail,
  );
}

/** What a row's controls, or an edit in the chat, change. valid_to 0 clears the expiry. */
export type MemoryPatch = { content?: string; pinned?: boolean; retired?: boolean; valid_to?: number; team_chats?: boolean };

/**
 * PATCH /api/memories/{id} for the pin/unpin, retire/restore and expiry
 * controls (#515), and the wording of an automatically saved memory. The server treats absent fields as untouched, so each action sends
 * only its own flag.
 */
export async function patchMemory(
  id: string,
  patch: MemoryPatch,
  fail: string,
): Promise<void> {
  await check(
    await fetch(memoryUrl(id), {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(patch),
    }),
    fail,
  );
}

// The server refuses more ids than this in one request.
const TEAM_CHATS_BATCH = 200;

/** POST /api/memories/team-chats: allow the memories in team chats, or stop. */
export async function setMemoriesTeamChats(ids: string[], teamChats: boolean, fail: string): Promise<void> {
  for (let i = 0; i < ids.length; i += TEAM_CHATS_BATCH) {
    await check(
      await fetch("/api/memories/team-chats", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ids: ids.slice(i, i + TEAM_CHATS_BATCH), team_chats: teamChats }),
      }),
      fail,
    );
  }
}

/** DELETE /api/memories/{id}. */
export async function deleteMemory(id: string, fail: string): Promise<void> {
  await check(await fetch(memoryUrl(id), { method: "DELETE" }), fail);
}

/**
 * POST /api/projects/{id}/memories {from_memory_id} — MOVES one personal
 * memory into a project's team learnings (Item D5). A move, not a copy: two
 * rows saying the same thing would be injected twice in every project chat.
 * The server enforces both halves (the row must be the caller's own personal
 * memory; the caller must be a member of the project).
 */
export async function promoteMemory(id: string, projectId: string, fail: string): Promise<void> {
  await check(
    await fetch(`/api/projects/${encodeURIComponent(projectId)}/memories`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ from_memory_id: id }),
    }),
    fail,
  );
}

/** The caller's memory settings (GET and PUT /api/memories/prefs). */
export type MemoryPrefs = { auto_suggest: boolean; auto_save_preferences: boolean };

export async function getMemoryPrefs(fail: string): Promise<MemoryPrefs> {
  const res = await check(await fetch("/api/memories/prefs", { cache: "no-store" }), fail);
  return (await res.json()) as MemoryPrefs;
}

/** PUT /api/memories/prefs; a setting left out keeps its value. */
export async function putMemoryPrefs(patch: Partial<MemoryPrefs>, fail: string): Promise<MemoryPrefs> {
  const res = await check(
    await fetch("/api/memories/prefs", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(patch),
    }),
    fail,
  );
  return (await res.json()) as MemoryPrefs;
}

/**
 * One change of a clean-up. Apply takes back what the preview sent, whole:
 * content_hashes is how the server skips a memory edited since the review.
 */
export type ConsolidationAction = {
  type: "retire" | "merge" | "pin";
  target_id?: string;
  source_ids?: string[];
  merged_content?: string;
  merged_kind?: string;
  reason?: string;
  content_hashes: Record<string, string>;
  /** The start of each memory's text, by id. */
  previews?: Record<string, string>;
};

export type ConsolidationPreview = { actions: ConsolidationAction[]; reviewed: number; total: number };

/** Counts actions, not memories: a merge of three is one. */
export type ConsolidationResult = { retired: number; merged: number; pinned: number; skipped: number };

/** POST /api/memories/consolidate/preview: one model call; changes nothing. */
export async function previewConsolidation(fail: string, signal?: AbortSignal): Promise<ConsolidationPreview> {
  const res = await check(await fetch("/api/memories/consolidate/preview", { method: "POST", signal }), fail);
  return (await res.json()) as ConsolidationPreview;
}

/** POST /api/memories/consolidate/apply with the actions the user kept. */
export async function applyConsolidation(actions: ConsolidationAction[], fail: string): Promise<ConsolidationResult> {
  const res = await check(
    await fetch("/api/memories/consolidate/apply", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ actions }),
    }),
    fail,
  );
  return (await res.json()) as ConsolidationResult;
}

/** POST /api/memories/{id}/undo: takes back a memory saved without a click. */
export async function undoAutoSavedMemory(id: string, fail: string): Promise<void> {
  await check(await fetch(`${memoryUrl(id)}/undo`, { method: "POST" }), fail);
}
