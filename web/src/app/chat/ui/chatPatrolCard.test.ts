import { describe, expect, it } from "vitest";
import { chatPatrolCard, parseChatPatrolSummary } from "./chatPatrolCard";
import type { ChatSchedule } from "./history";

// A chat_patrol card says what it sets up or changes in words (QA #2102: it
// read "Run "Chat patrol"?" over `cron: 0 9 * * *`).

const live = (over: Partial<ChatSchedule>): ChatSchedule => ({
  id: "cs-1",
  conversation_id: "c-1",
  title: "Morning pacing",
  prompt: "Check pacing.",
  kind: "patrol",
  cron: "0 9 * * *",
  timezone: "Europe/Prague",
  status: "active",
  next_run_at: 0,
  run_count: 3,
  ...over,
});

describe("parseChatPatrolSummary", () => {
  it("accepts the server's shape and nothing else", () => {
    expect(parseChatPatrolSummary({ action: "create", kind: "patrol", cron: "0 9 * * *", title: "  T ", max_runs: 3 })).toEqual({
      action: "create",
      kind: "patrol",
      cron: "0 9 * * *",
      title: "T",
      max_runs: 3,
    });
    expect(parseChatPatrolSummary(undefined)).toBeNull();
    expect(parseChatPatrolSummary([])).toBeNull();
    expect(parseChatPatrolSummary({ action: "pause" })).toBeNull();
    // A create always says what it makes.
    expect(parseChatPatrolSummary({ action: "create", cron: "0 9 * * *" })).toBeNull();
    expect(parseChatPatrolSummary({ action: "update", cron: 5, max_runs: "3" })).toEqual({ action: "update" });
  });
});

describe("chatPatrolCard", () => {
  it("a new patrol: its name, schedule in words, zone, run limit and instructions", () => {
    const view = chatPatrolCard(
      { action: "create", kind: "patrol", title: "Morning pacing", cron: "0 9 * * *", timezone: "Europe/Prague", max_runs: 10, prompt: "Check pacing." },
      [],
    );
    expect(view.card.title).toBe("Start the patrol “Morning pacing”");
    expect(view.card.items).toEqual([
      {
        label: "Morning pacing",
        settings: [
          // The zone has a row of its own: Repeats does not name it too.
          { label: "Repeats", value: "Daily at 09:00" },
          { label: "Time zone", value: "Europe/Prague" },
          { label: "Run limit", value: "Stops after 10 runs" },
        ],
      },
    ]);
    expect(view.card.footer).toBeUndefined();
    expect(view.instructions).toEqual({ label: "Each run", text: "Check pacing." });
  });

  // QA #2102 review: without allow_multiple, CreateChatSchedule changes the
  // person's newest live patrol in place (name, instructions, cadence, zone
  // and run limit) and resumes it. The card says so, as a change of it.
  it("a create that changes the chat's patrol in place reads as that change", () => {
    const older = live({ id: "cs-0", title: "Older", created_at: 100 });
    const newest = live({ id: "cs-1", title: "Morning pacing", status: "paused", max_runs: 5, created_at: 200 });
    const timer = live({ id: "cs-9", kind: "timer", cron: undefined, duration_seconds: 600, created_at: 300 });
    const view = chatPatrolCard(
      { action: "create", kind: "patrol", cron: "0 */2 * * *", timezone: "UTC", prompt: "New task." },
      [older, newest, timer],
    );
    expect(view.card.title).toBe("Change the patrol “Morning pacing”");
    expect(view.card.items).toEqual([
      {
        label: "Morning pacing",
        changes: [
          // A create without a name gives the patrol the store's default.
          { label: "Name", before: "Morning pacing", after: "Chat Patrol" },
          { label: "Repeats", before: "Daily at 09:00", after: "Every 2h" },
          { label: "Time zone", before: "Europe/Prague", after: "UTC" },
          { label: "Run limit", before: "Stops after 5 runs", after: "None: it runs until you stop it" },
        ],
      },
    ]);
    expect(view.card.footer).toBe(
      "Approving changes your patrol “Morning pacing” instead of adding a second one. It is paused, and approving resumes it.",
    );
    expect(view.instructions).toEqual({ label: "New instructions", text: "New task." });
  });

  it("picks the newest live patrol as the store does, by created_at then id", () => {
    const pick = (schedules: ChatSchedule[]) =>
      chatPatrolCard({ action: "create", kind: "patrol", title: "T", cron: "0 9 * * *", timezone: "Europe/Prague", prompt: "Check pacing." }, schedules).card
        .title;
    expect(pick([live({ id: "a", title: "A", created_at: 5 }), live({ id: "b", title: "B", created_at: 5 })])).toBe("Change the patrol “B”");
    expect(pick([live({ id: "b", title: "B", created_at: 4 }), live({ id: "a", title: "A", created_at: 5 })])).toBe("Change the patrol “A”");
    // Ended ones and timers are not candidates.
    expect(pick([live({ status: "cancelled" }), live({ id: "t", kind: "timer", cron: undefined, duration_seconds: 60 })])).toBe(
      "Start the patrol “T”",
    );
    // Same instructions: said as unchanged.
    const same = chatPatrolCard(
      { action: "create", kind: "patrol", title: "Morning pacing", cron: "0 9 * * *", timezone: "Europe/Prague", prompt: "Check pacing." },
      [live({})],
    );
    expect(same.card.items[0].changes).toEqual([]);
    expect(same.instructions?.label).toBe("Each run (unchanged)");
    expect(same.card.footer).toBe("Approving changes your patrol “Morning pacing” instead of adding a second one.");
  });

  it("allow_multiple adds a patrol beside the chat's own, and a settled create names only the patrol", () => {
    expect(chatPatrolCard({ action: "create", kind: "patrol", cron: "0 * * * *", allow_multiple: true }, [live({})]).card.title).toBe(
      "Start a patrol in this chat",
    );
    const settled = chatPatrolCard({ action: "create", kind: "patrol", title: "T", cron: "0 * * * *" }, null);
    expect(settled.card.title).toBe("The patrol “T”");
    expect(settled.card.footer).toBeUndefined();
  });

  it("says when a card changes how much of the chat each run rereads, and only then", () => {
    const created = chatPatrolCard({ action: "create", kind: "patrol", title: "T", cron: "0 * * * *", allow_multiple: true, full_history: true }, []);
    expect(created.card.items[0].settings).toContainEqual({ label: "Chat history", value: "Reread in full on every run" });
    const changed = chatPatrolCard({ action: "update", schedule_id: "cs-1", full_history: false }, [live({ full_history: true })]);
    expect(changed.card.items[0].changes).toEqual([
      { label: "Chat history", before: "Reread in full on every run", after: "Shortened after an idle hour" },
    ]);
    const silent = chatPatrolCard({ action: "update", schedule_id: "cs-1", prompt: "New task." }, [live({ full_history: true })]);
    expect(silent.card.items[0].changes).toEqual([]);
    expect(parseChatPatrolSummary({ action: "update", full_history: "yes" })).toEqual({ action: "update" });
  });

  it("a timer: once, how long after approval", () => {
    const view = chatPatrolCard({ action: "create", kind: "timer", title: "Backfill", duration_seconds: 5400, prompt: "Check it." }, []);
    expect(view.card.title).toBe("Set the timer “Backfill”");
    expect(view.card.items[0].settings).toEqual([{ label: "Runs once", value: "1h 30m after you approve" }]);
    expect(view.instructions).toEqual({ label: "Instructions", text: "Check it." });
  });

  it("an update names the patrol it changes and shows each change from → to", () => {
    const view = chatPatrolCard(
      { action: "update", schedule_id: "cs-1", cron: "0 */2 * * *", max_runs: 0, prompt: "New task." },
      [live({ id: "cs-0", title: "Other" }), live({ max_runs: 5 })],
    );
    expect(view.card.title).toBe("Change the patrol “Morning pacing”");
    expect(view.card.items).toEqual([
      {
        label: "Morning pacing",
        changes: [
          { label: "Repeats", before: "Daily at 09:00", after: "Every 2h" },
          // Unchanged values are not listed: the zone stays Europe/Prague.
          { label: "Run limit", before: "Stops after 5 runs", after: "None: it runs until you stop it" },
        ],
        // The zone the new cadence runs in.
        settings: [{ label: "Time zone", value: "Europe/Prague" }],
      },
    ]);
    expect(view.instructions).toEqual({ label: "New instructions", text: "New task." });
  });

  it("an update without an id changes the chat's only schedule, as the server picks it", () => {
    const view = chatPatrolCard({ action: "update", duration_seconds: 600 }, [live({ kind: "timer", cron: undefined, duration_seconds: 1800, title: "Ping" })]);
    expect(view.card.title).toBe("Change the timer “Ping”");
    expect(view.card.items[0].changes).toEqual([{ label: "Runs once", before: "One-shot (30m)", after: "10m after you approve" }]);
  });

  it("an update it cannot place says what changes without naming one", () => {
    const view = chatPatrolCard({ action: "update", title: "Renamed", cron: "*/30 * * * *" }, [live({}), live({ id: "cs-2" })]);
    expect(view.card.title).toBe("Change a patrol or timer in this chat");
    expect(view.card.items).toEqual([
      {
        label: "Patrol or timer",
        changes: [
          { label: "Name", after: "Renamed" },
          { label: "Repeats", after: "Every 30m" },
        ],
      },
    ]);
  });

  // QA #2102 review: the card says only what applyChatSchedulePatch does.
  it("an update shows a run limit only where it applies, and when a new zone restarts a timer", () => {
    const timer = live({ id: "cs-t", kind: "timer", cron: undefined, duration_seconds: 1800, title: "Ping", timezone: "UTC" });
    // A timer keeps no run limit: an update that sets one without a cadence changes nothing there.
    const noLimit = chatPatrolCard({ action: "update", schedule_id: "cs-t", max_runs: 3 }, [timer]);
    expect(noLimit.card.items[0].changes).toEqual([]);
    // A timer turned into a patrol runs until stopped, in the timer's zone.
    const toPatrol = chatPatrolCard({ action: "update", schedule_id: "cs-t", cron: "0 9 * * *" }, [timer]);
    expect(toPatrol.card.items[0]).toEqual({
      label: "Ping",
      changes: [
        { label: "Repeats", before: "One-shot (30m)", after: "Daily at 09:00" },
        { label: "Run limit", after: "None: it runs until you stop it" },
      ],
      settings: [{ label: "Time zone", value: "UTC" }],
    });
    // A new zone on a running timer starts its countdown again.
    const zoneOnly = chatPatrolCard({ action: "update", schedule_id: "cs-t", timezone: "Asia/Tokyo" }, [timer]);
    expect(zoneOnly.card.items[0].changes).toEqual([{ label: "Time zone", before: "UTC", after: "Asia/Tokyo" }]);
    expect(zoneOnly.card.footer).toBe("This restarts the timer: it goes off 30m after you approve.");
    expect(chatPatrolCard({ action: "update", schedule_id: "cs-t", timezone: "Asia/Tokyo" }, [{ ...timer, status: "paused" }]).card.footer).toBe(
      "It stays paused after you approve.",
    );
  });

  it("says a paused schedule stays paused, and a timer it becomes starts when it is resumed", () => {
    // applyChatSchedulePatch keeps the status, and only an active timer's
    // deadline is set from now: a paused one's is set when it is resumed.
    const paused = live({ status: "paused" });
    const toTimer = chatPatrolCard({ action: "update", kind: "timer", duration_seconds: 1800 }, [paused]);
    expect(toTimer.card.items[0].changes).toEqual([
      { label: "Runs once", before: "Daily at 09:00", after: "30m after you resume it" },
    ]);
    expect(toTimer.card.footer).toBe("It stays paused after you approve.");
    const renamed = chatPatrolCard({ action: "update", title: "Evening deal check" }, [paused]);
    expect(renamed.card.footer).toBe("It stays paused after you approve.");
    // Running, the timer starts from the approval and nothing more is said.
    const running = chatPatrolCard({ action: "update", kind: "timer", duration_seconds: 1800 }, [live({})]);
    expect(running.card.items[0].changes?.[0].after).toBe("30m after you approve");
    expect(running.card.footer).toBeUndefined();
    // Settled, the target's status is no longer known.
    const settled = chatPatrolCard({ action: "update", kind: "timer", duration_seconds: 1800 }, null);
    expect(settled.card.items[0].changes).toEqual([
      { label: "Runs once", after: "30m after approval, or after it is resumed if it was paused" },
    ]);
  });
});

// QA #2102 follow-up: the server cuts long instructions (and a long name) on
// the card, so the card's copy never equals the patrol's whole text, and the
// same long instructions read as "New instructions". The server sends the
// sha256 of each whole value, with the card and with the schedules: those
// decide.
describe("a chat_patrol card with a long name or long instructions", () => {
  const SAME = "a".repeat(64);
  const OTHER = "b".repeat(64);
  const TITLE_SHA = "c".repeat(64);
  const whole = "Check every deal's pacing. ".repeat(300).trim();
  const cut = whole.slice(0, 6000) + "… [shortened on this card]";
  const longTitle = "Deal pacing ".repeat(15).trim();
  const cutTitle = longTitle.slice(0, 120) + "…";
  const patrolWith = (over: Partial<ChatSchedule> = {}) =>
    live({ title: longTitle, prompt: whole, title_sha256: TITLE_SHA, prompt_sha256: SAME, created_at: 100, ...over });

  it("parses the digests the server sends, and nothing else", () => {
    expect(parseChatPatrolSummary({ action: "update", title_sha256: TITLE_SHA, prompt_sha256: SAME })).toEqual({
      action: "update",
      title_sha256: TITLE_SHA,
      prompt_sha256: SAME,
    });
    expect(parseChatPatrolSummary({ action: "update", title_sha256: "nope", prompt_sha256: 5 })).toEqual({ action: "update" });
  });

  it("a create that keeps the patrol's long instructions and name says so", () => {
    const view = chatPatrolCard(
      { action: "create", kind: "patrol", title: cutTitle, title_sha256: TITLE_SHA, cron: "0 9 * * *", timezone: "Europe/Prague", prompt: cut, prompt_sha256: SAME },
      [patrolWith()],
    );
    expect(view.card.items[0].changes).toEqual([]);
    // The card still shows the instructions as cut.
    expect(view.instructions).toEqual({ label: "Each run (unchanged)", text: cut });
  });

  it("a create whose instructions or name differ past the cut says they change", () => {
    const view = chatPatrolCard(
      { action: "create", kind: "patrol", title: cutTitle, title_sha256: OTHER, cron: "0 9 * * *", timezone: "Europe/Prague", prompt: cut, prompt_sha256: OTHER },
      [patrolWith()],
    );
    expect(view.card.items[0].changes).toEqual([{ label: "Name", before: longTitle, after: cutTitle }]);
    expect(view.instructions?.label).toBe("New instructions");
  });

  it("an update that gives the patrol's long name again lists no name change", () => {
    const same = chatPatrolCard({ action: "update", schedule_id: "cs-1", title: cutTitle, title_sha256: TITLE_SHA, cron: "0 */2 * * *" }, [patrolWith()]);
    expect(same.card.items[0].changes?.map((c) => c.label)).toEqual(["Repeats"]);
    const renamed = chatPatrolCard({ action: "update", schedule_id: "cs-1", title: cutTitle, title_sha256: OTHER }, [patrolWith()]);
    expect(renamed.card.items[0].changes).toEqual([{ label: "Name", before: longTitle, after: cutTitle }]);
  });

  it("an update that gives the instructions again says they are unchanged, on the whole text", () => {
    const update = (prompt_sha256: string, over: Partial<ChatSchedule> = {}) =>
      chatPatrolCard({ action: "update", schedule_id: "cs-1", cron: "0 */2 * * *", prompt: cut, prompt_sha256 }, [patrolWith(over)]).instructions;
    expect(update(SAME)).toEqual({ label: "Each run (unchanged)", text: cut });
    expect(update(OTHER)?.label).toBe("New instructions");
    // What a timer is given is not "each run".
    const timer = { id: "cs-1", kind: "timer" as const, cron: undefined, duration_seconds: 1800 };
    expect(
      chatPatrolCard({ action: "update", schedule_id: "cs-1", prompt: cut, prompt_sha256: SAME }, [patrolWith(timer)]).instructions?.label,
    ).toBe("Instructions (unchanged)");
    expect(update(SAME, timer)?.label).toBe("Each run (unchanged)"); // the update makes it a patrol
    // A patrol the update makes a timer: the same instructions, for its one run.
    expect(
      chatPatrolCard({ action: "update", schedule_id: "cs-1", duration_seconds: 1800, prompt: cut, prompt_sha256: SAME }, [patrolWith()]).instructions,
    ).toEqual({ label: "Instructions (unchanged)", text: cut });
    // Short instructions without digests compare as text.
    expect(chatPatrolCard({ action: "update", prompt: "Check pacing." }, [live({})]).instructions?.label).toBe("Each run (unchanged)");
  });

  // Once the card is being applied or is settled, the page passes no
  // schedules (they may already show the change), so whether the
  // instructions change is not known: the label is the plain one, and
  // approving an unchanged card does not make it read "New instructions".
  it("an update without its schedule (applied, settled or not placed) gives the plain label", () => {
    const call = { action: "update" as const, schedule_id: "cs-1", cron: "0 */2 * * *", prompt: cut, prompt_sha256: SAME };
    expect(chatPatrolCard(call, [patrolWith()]).instructions?.label).toBe("Each run (unchanged)");
    expect(chatPatrolCard(call, null).instructions).toEqual({ label: "Each run", text: cut });
    expect(chatPatrolCard({ action: "update", duration_seconds: 600, prompt: "Check." }, null).instructions?.label).toBe("Instructions");
    // Neither a cadence nor a timer: the kind is not known either.
    expect(chatPatrolCard({ action: "update", prompt: "Check." }, null).instructions?.label).toBe("Instructions");
    // Two live schedules and no id: the card cannot place the update.
    expect(chatPatrolCard({ action: "update", cron: "0 9 * * *", prompt: "Check." }, [live({}), live({ id: "cs-2" })]).instructions?.label).toBe(
      "Each run",
    );
  });

  it("without the digests (a card staged before them), compares the text as before", () => {
    const view = chatPatrolCard({ action: "create", kind: "patrol", title: "Morning pacing", cron: "0 9 * * *", timezone: "Europe/Prague", prompt: "Check pacing." }, [
      live({ created_at: 100, prompt_sha256: SAME, title_sha256: TITLE_SHA }),
    ]);
    expect(view.card.items[0].changes).toEqual([]);
    expect(view.instructions?.label).toBe("Each run (unchanged)");
  });
});
