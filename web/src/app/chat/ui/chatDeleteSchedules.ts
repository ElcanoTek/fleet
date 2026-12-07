import { t as tr } from "@/app/lib/i18n";
import type { ChatSchedule } from "./history";

// What deleting a chat does to its patrols and timers, for the delete
// confirmations (QA #2102). A chat's schedules go with it (docs/CHAT-PATROLS.md:
// deleting a conversation deletes its schedules), so a person deleting a chat
// that still checks in on a schedule is told that it stops. A chat with none
// says nothing about them.

/**
 * A chat's armed or paused schedules, by kind; "some" when the page cannot
 * count them exactly but knows the chat has some, null when it has none.
 */
export type ChatScheduleCount = { patrols: number; timers: number } | "some" | null;

/**
 * chatScheduleCount reads what the page knows of one chat. Deleting a chat
 * stops every schedule in it, whoever set it up, but the schedules the page
 * reads are only the viewer's own (ListChatSchedules filters on the person),
 * while the listing's has_schedule counts everyone's. So:
 *   - the viewer's own schedules count exactly, but only in a chat nobody
 *     else can set one up in (not Multiplayer, no participants);
 *   - otherwise any live schedule, or has_schedule, says "some";
 *   - nothing on either side says nothing.
 * The page's own list wins where it has one: a patrol made a minute ago is
 * counted at once, though the listing has not caught up.
 */
export function chatScheduleCount(
  schedules: readonly ChatSchedule[] | undefined,
  hasSchedule: boolean | undefined,
  shared = false,
): ChatScheduleCount {
  let patrols = 0;
  let timers = 0;
  for (const s of schedules ?? []) {
    if (s.status !== "active" && s.status !== "paused") continue;
    if (s.kind === "timer") timers++;
    else patrols++;
  }
  if (patrols + timers > 0) return shared ? "some" : { patrols, timers };
  // None of the viewer's own: another member's, or one the page has not
  // read yet, keeps the listing's word.
  return hasSchedule ? "some" : null;
}

/** "This also stops its patrol." — or "" for a chat with no patrol or timer. */
export function deleteStopsSchedulesText(count: ChatScheduleCount): string {
  if (count === null) return "";
  if (count === "some") return tr("This also stops any patrol or timer in it.");
  const { patrols, timers } = count;
  if (patrols > 0 && timers > 0) return tr("This also stops its patrols and timers.");
  if (patrols > 0) {
    return patrols === 1 ? tr("This also stops its patrol.") : tr("This also stops its {0} patrols.", [patrols]);
  }
  if (timers > 0) {
    return timers === 1 ? tr("This also stops its timer.") : tr("This also stops its {0} timers.", [timers]);
  }
  return "";
}

/**
 * The bulk delete's line: how many of the selected chats have a patrol or
 * timer. A selection of one reads as the single delete does.
 */
export function bulkDeleteStopsSchedulesText(counts: readonly ChatScheduleCount[]): string {
  if (counts.length === 1) return deleteStopsSchedulesText(counts[0]);
  const scheduled = counts.filter((c) => c !== null).length;
  if (scheduled === 0) return "";
  return scheduled === 1
    ? tr("One of these has a patrol or timer, which stops too.")
    : tr("{0} of these have patrols or timers, which stop too.", [scheduled]);
}
