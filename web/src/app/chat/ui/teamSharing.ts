import { localizeError } from "@/app/lib/i18n/errors";
import { formatNumber, t as tr, tCount } from "@/app/lib/i18n";
import { getLanguage } from "@/app/lib/i18n";
// Shared types and fetch helpers for team sharing with files (docs/TEAM-SHARING.md).
//
// One module so the share dialog, the project home, the sidebar confirms and
// the teammate viewer all speak the same wire shapes. The Go handlers are the
// source of truth; every helper here is a thin, typed wrapper over one route.

import { conversationApiUrl } from "@/app/lib/conversationApiUrl";
import type { ChatToastInput } from "./ChatToasts";

/** One output: a workspace file the agent presented in a reply (a file chip). */
export type OutputFile = {
  path: string;
  name: string;
  size: number;
  modified_at: number;
  /**
   * The file's revision (modification time in nanoseconds and size): changes
   * whenever its bytes are rewritten, even within the same second. Optional
   * so an older server still type-checks.
   */
  rev?: string;
  /** Not excluded by the owner. Independent of whether the chat itself is shared. */
  shared: boolean;
};

export type ConversationOutputs = {
  outputs: OutputFile[];
  total: number;
  shared_count: number;
  team_visible: boolean;
  /**
   * True when the chat references more distinct files than output discovery
   * considers (the server keeps the most recent 500): older references are
   * not in `outputs`. Optional so an older server still type-checks.
   */
  truncated?: boolean;
};

export type ShareWithTeamResult = {
  team_visible: boolean;
  /** Shared outputs after the change; for an unshare, how many just stopped being shared. */
  shared_files: number;
  total_files: number;
};

/** The viewer's own most recent branch of a teammate's chat. */
export type ViewerBranch = {
  conversation_id: string;
  branched_at: number;
  /** The original changed after the branch was made. */
  changed_since: boolean;
};

export type BranchOrigin = {
  source_conversation_id: string;
  source_owner_email: string;
  source_title: string;
  branched_at: number;
  copied_files: { path: string; name: string; size: number }[];
  withheld_files: string[];
  /**
   * The transcript referenced more files than withheld_files records (it is
   * bounded): a reference in neither list is then treated as withheld unless
   * the branch's own workspace has the file. Absent on older origins.
   */
  withheld_truncated?: boolean;
  source_still_shared: boolean;
  /**
   * The branch's owner may take part in the source as a Multiplayer chat
   * right now (computed per read): the link back opens it live, not
   * read-only. Absent from older servers, which read as false.
   */
  source_multiplayer?: boolean;
};

export type TeamLinkStatus = {
  /**
   * owner: the viewer's own chat. multiplayer: a Multiplayer chat the viewer
   * may take part in — open it live. open: the read-only view. not_on_team /
   * not_shared: dead ends (docs/TEAM-SHARING.md).
   */
  status: "owner" | "multiplayer" | "open" | "not_on_team" | "not_shared";
  team_id?: string;
  viewer_email: string;
  project?: { id: string; name: string };
};

/**
 * Where a team link lands, from the server's answer (null: the lookup
 * failed). "boot": the chat is the viewer's own and the boot opens it like
 * ?c=. "live": a Multiplayer chat they take part in, opened in the chat view
 * as its Team chats row opens it (falling back to the read-only view if that
 * changed since). "read_only": the viewer, which also reports a failed
 * lookup's error. "notice": a dead end that says why.
 */
export type TeamLinkRoute = "boot" | "live" | "read_only" | "notice";

export function teamLinkRoute(status: TeamLinkStatus | null): TeamLinkRoute {
  switch (status?.status) {
    case "owner":
      return "boot";
    case "multiplayer":
      return "live";
    case "not_on_team":
    case "not_shared":
      return "notice";
    default:
      return "read_only";
  }
}

/**
 * Where the branch banner's link back to the source opens: live while the
 * server says the branch's owner may take part in it as a Multiplayer chat,
 * read-only while it is still shared with their team, and nowhere (no link)
 * otherwise.
 */
export function branchSourceRoute(origin: BranchOrigin): "live" | "read_only" | null {
  if (origin.source_multiplayer) return "live";
  if (origin.source_still_shared) return "read_only";
  return null;
}

export type SourcesFile = {
  path: string;
  name: string;
  size: number;
  modified_at: number;
  shared: boolean;
  /** Presented in a reply. Non-outputs are download-only and never counted. */
  output: boolean;
  /** Copied in when the caller branched a teammate's chat. */
  your_copy: boolean;
};

export type SourcesGroup = {
  conversation_id: string;
  title: string;
  owner_email: string;
  mine: boolean;
  team_visible: boolean;
  is_branch: boolean;
  branched_at?: number;
  last_active_at: number;
  file_count: number;
  shared_count: number;
  files: SourcesFile[];
};

export type ProjectSources = {
  groups: SourcesGroup[];
  truncated: boolean;
};

export type ProjectMyState = {
  kept_personal: boolean;
  has_shared_chat: boolean;
  sources_open: Record<string, boolean>;
};

const enc = encodeURIComponent;

// conversationUrl is the gated conversation route for a fetch helper below:
// an id that is not a single path-safe token never reaches fetch (the
// helper rejects instead, like any other failed request).
function conversationUrl(conversationId: string, suffix: string): string {
  const url = conversationApiUrl(conversationId, suffix);
  if (!url) throw new Error(tr("Invalid conversation id."));
  return url;
}

/**
 * The team link a teammate opens: the live chat when it is in Multiplayer mode
 * and they may take part, the read-only view otherwise (teamLinkRoute).
 */
export function teamLinkUrl(conversationId: string, origin?: string): string {
  const base =
    origin ?? (typeof window !== "undefined" ? window.location.origin : "");
  return `${base}/chat?team=${enc(conversationId)}`;
}

// REQUEST_FAILED names the error thrown for a refusal with no body, so a
// caller can tell its own fallback from the server's reason in any language.
const REQUEST_FAILED = "TeamSharingRequestFailed";

/** True when err is a refusal that carried no reason of the server's. */
export function isBareRequestFailure(err: unknown): boolean {
  return err instanceof Error && err.name === REQUEST_FAILED;
}

async function json<T>(res: Response): Promise<T> {
  if (!res.ok) {
    const text = (await res.text().catch(() => "")).trim();
    if (text) throw new Error(localizeError(text));
    const bare = new Error(tr("request failed ({0})", [res.status]));
    bare.name = REQUEST_FAILED;
    throw bare;
  }
  return (await res.json()) as T;
}

export async function fetchConversationOutputs(
  conversationId: string,
): Promise<ConversationOutputs> {
  return json(
    await fetch(conversationUrl(conversationId, "/outputs"), {
      cache: "no-store",
    }),
  );
}

export async function setOutputShared(
  conversationId: string,
  path: string,
  shared: boolean,
): Promise<ConversationOutputs> {
  return json(
    await fetch(conversationUrl(conversationId, "/outputs/share"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path, shared }),
    }),
  );
}

/**
 * The share dialog's checklist as the owner saw it: every path it LISTED and
 * the ones they unchecked. The server applies it to exactly the listed paths —
 * an exclusion for a file the checklist did not show (missing on disk right
 * now, past the listing bound) is left alone, so re-sharing with everything
 * checked can never re-expose it.
 */
export type OutputChecklist = {
  listedPaths: string[];
  unsharedPaths: string[];
};

/**
 * Share or stop sharing a chat with the team. `checklist`, when given with
 * visible=true, is applied to the paths it listed; omitted, the owner's
 * earlier choices are kept.
 */
export async function shareChatWithTeam(
  conversationId: string,
  visible: boolean,
  checklist?: OutputChecklist,
): Promise<ShareWithTeamResult> {
  const body: {
    visible: boolean;
    unshared_paths?: string[];
    listed_paths?: string[];
  } = { visible };
  if (visible && checklist) {
    body.unshared_paths = checklist.unsharedPaths;
    body.listed_paths = checklist.listedPaths;
  }
  return json(
    await fetch(conversationUrl(conversationId, "/share-with-team"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    }),
  );
}

export async function fetchTeamLinkStatus(
  conversationId: string,
): Promise<TeamLinkStatus> {
  return json(
    await fetch(conversationUrl(conversationId, "/team-link"), {
      cache: "no-store",
    }),
  );
}

// focus (optional) is the chat "Manage in Sources" is opening: the server
// lists its group even past the per-half group cap, when the caller may see it.
export async function fetchProjectSources(
  projectId: string,
  focus?: string | null,
): Promise<ProjectSources> {
  const query = focus ? `?focus=${enc(focus)}` : "";
  return json(
    await fetch(`/api/projects/${enc(projectId)}/files${query}`, {
      cache: "no-store",
    }),
  );
}

export async function fetchProjectMyState(
  projectId: string,
): Promise<ProjectMyState> {
  return json(
    await fetch(`/api/projects/${enc(projectId)}/my-state`, {
      cache: "no-store",
    }),
  );
}

export async function updateProjectMyState(
  projectId: string,
  patch: Partial<Pick<ProjectMyState, "kept_personal" | "sources_open">>,
): Promise<ProjectMyState> {
  return json(
    await fetch(`/api/projects/${enc(projectId)}/my-state`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(patch),
    }),
  );
}

/** "1 file" / "3 files". */
export function filesLabel(n: number): string {
  return tCount(n, "{0} file", "{0} files", [formatNumber(n)]);
}

/** "Oct 5" — a row's or a file's day (unix seconds); "" when unknown. */
export function formatDay(unixSeconds: number): string {
  if (!unixSeconds) return "";
  try {
    return new Date(unixSeconds * 1000).toLocaleDateString(getLanguage(), {
      month: "short",
      day: "numeric",
    });
  } catch {
    return "";
  }
}

/**
 * The one confirmation sentence every file-sharing path ends with (B5):
 * "'Q3 recap' is shared with Elcano, with 2 files." — or, with no outputs
 * yet, that files it creates will be shared too.
 */
function sharedToastText(
  title: string,
  team: string,
  sharedFiles: number,
): string {
  if (sharedFiles > 0) {
    return tCount(sharedFiles, "“{0}” is shared with {1}, with 1 file.", "“{0}” is shared with {1}, with {2} files.", [title, team, formatNumber(sharedFiles)]);
  }
  return tr("“{0}” is shared with {1}. Files it creates will be shared too.", [title, team]);
}

/** "3 shared files will stop being shared too." — the line an unshare
 * confirm adds when the chat has shared files: one sentence per count, so
 * its verb agrees with it in Spanish and Portuguese. */
export function sharedFilesStopText(n: number): string {
  return tCount(n, "1 shared file will stop being shared too.", "{0} shared files will stop being shared too.", [formatNumber(n)]);
}

/** "3 of 4 files shared" — how many of a chat's files are shared. Each count
 * picks its form: the participle agrees with the shared count, the noun
 * with the total. */
export function sharedOfTotalText(shared: number, total: number): string {
  // One file is shared or not: a yes or no, not a count.
  if (total === 1) return shared === 1 ? tr("The file is shared") : tr("The file is not shared");
  // never-one: {1} is the total; one file returns above.
  return tCount(shared, "1 of {1} files shared", "{0} of {1} files shared", [formatNumber(shared), formatNumber(total)]);
}

/**
 * The whole B5 toast, so every share path (dialog, row pill, card, move
 * toast) says the same thing: sharedToastText plus "Manage", which opens
 * Sources at this chat's group. Manage only appears when there are files to
 * manage — Sources hides a chat with none, so the button would land nowhere.
 */
export function sharedToast(
  title: string,
  team: string,
  sharedFiles: number,
  onManage?: () => void,
): ChatToastInput {
  return {
    message: sharedToastText(title, team, sharedFiles),
    action:
      onManage && sharedFiles > 0 ? { label: tr("Manage"), onClick: onManage } : undefined,
  };
}

/**
 * The owner's first name for sentences ("Read-only. This is Sam’s chat."):
 * the email's local part up to the first `.`, `_`, `-` or `+`, capitalised.
 * Chips and banners that identify the owner show the full email instead.
 */
export function ownerFirstName(email: string): string {
  const at = email.indexOf("@");
  const local = at > 0 ? email.slice(0, at) : email;
  const first = local.split(/[._+-]/).find((s) => s.length > 0) ?? local;
  return first ? first[0].toUpperCase() + first.slice(1) : email;
}
