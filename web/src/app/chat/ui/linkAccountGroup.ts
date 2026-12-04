// The ?group=<account group id> of a new-chat link (docs/ACCOUNT-GROUPS.md,
// "Opening a chat with a group"): the fresh chat the link opens starts with
// that account group switched on, as if its chip in the Tools picker had been
// pressed before the first message. fleet knows nothing about what a group
// is; the link only names one by id.
//
// The value comes from a URL, so it is held to the id rule the bundle loader
// enforces (internal/clientconfig/account_groups.go, accountGroupIDRE) and is
// never shown back to the user. Applying it is the chip's own rule
// (toggleAccountGroupIn), never a second one.

import {
  accountGroupState,
  toggleAccountGroupIn,
  type AccountGroup,
  type AccountGroups,
  type GroupRow,
} from "./accountGroups";

/** A group id as a bundle may carry one: lowercase letters, digits, hyphens
 *  and underscores, at most 64, starting with a letter or digit. */
const GROUP_ID = /^[a-z0-9][a-z0-9_-]{0,63}$/;

/**
 * The link's `group` value: null when the link has none (or an empty one),
 * `{ id: null }` when it has a value that is not a group id, else the id.
 * Case and surrounding space are folded: ids are lowercase.
 */
export function parseLinkGroup(raw: string | null): { id: string | null } | null {
  if (raw === null) return null;
  // A bound before any work on the string: an id is at most 64 characters.
  if (raw.length > 128) return { id: null };
  const id = raw.trim().toLowerCase();
  if (id === "") return null;
  return { id: GROUP_ID.test(id) ? id : null };
}

/**
 * How long to wait before reading the catalog again while the group is not
 * listed yet, one entry per extra read. A bundle's live group source answers
 * the first catalog read only if it is quick (two seconds); a slower first
 * answer reaches the next read. The reads span the source call's fifteen
 * seconds. An id that is still not listed after them is not a group here.
 */
export const LINK_GROUP_RETRY_MS: readonly number[] = [1000, 2000, 4000, 8000];

export type LinkGroupOutcome<T> =
  /** The rows with the group switched on, as its chip would set them. */
  | { kind: "apply"; group: AccountGroup; rows: T[] }
  /** The group is already on (the chat's defaults are its accounts). */
  | { kind: "on"; group: AccountGroup }
  /** Listed, but nothing in it can be switched on here (its chip is disabled). */
  | { kind: "unusable"; group: AccountGroup }
  /** Not listed: no such id, or no groups on this deployment. */
  | { kind: "missing" };

/**
 * What a link's group does to a fresh chat's picker rows. The chip's rule
 * decides: members that cannot be used here are skipped, as a chip press
 * skips them. A group that is already on is left on, where a chip press
 * would turn it off.
 */
export function linkGroupOutcome<T extends GroupRow>(
  rows: readonly T[],
  groups: AccountGroups | null | undefined,
  id: string | null,
): LinkGroupOutcome<T> {
  const all = groups?.groups ?? [];
  const group = id === null ? undefined : all.find((g) => g.id === id);
  if (!group) return { kind: "missing" };
  const state = accountGroupState(rows, all);
  if (state.on.has(group.id)) return { kind: "on", group };
  const change = toggleAccountGroupIn(state, group);
  if (!change.ok) return { kind: "unusable", group };
  return { kind: "apply", group, rows: change.rows };
}
