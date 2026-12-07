import { describe, expect, it } from "vitest";
import { bulkDeleteStopsSchedulesText, chatScheduleCount, deleteStopsSchedulesText } from "./chatDeleteSchedules";
import type { ChatSchedule } from "./history";

// A delete confirm says the chat's patrols and timers stop, and says nothing
// about them for a chat that has none (QA #2102).

const sched = (kind: "patrol" | "timer", status: ChatSchedule["status"] = "active"): ChatSchedule => ({
  id: `${kind}-${status}`,
  conversation_id: "c-1",
  title: kind,
  prompt: "p",
  kind,
  status,
  next_run_at: 0,
  run_count: 0,
});

describe("chatScheduleCount", () => {
  it("counts armed and paused schedules by kind, where the page has read them", () => {
    expect(chatScheduleCount([sched("patrol"), sched("patrol", "paused"), sched("timer"), sched("timer", "completed")], false)).toEqual({
      patrols: 2,
      timers: 1,
    });
  });

  // The page reads only the viewer's own schedules, but deleting the chat
  // stops everyone's, and the listing's has_schedule counts everyone's.
  it("says some, not none, when the listing knows of schedules the page's own list lacks", () => {
    expect(chatScheduleCount([sched("patrol", "cancelled")], true)).toBe("some");
    expect(chatScheduleCount([], true)).toBe("some");
    expect(chatScheduleCount([sched("patrol", "cancelled")], false)).toBeNull();
  });

  it("does not claim an exact count in a chat others can set schedules up in", () => {
    expect(chatScheduleCount([sched("patrol")], false, true)).toBe("some");
    expect(chatScheduleCount([sched("timer")], true, true)).toBe("some");
    expect(chatScheduleCount([], false, true)).toBeNull();
  });

  it("falls back to the listing's has_schedule", () => {
    expect(chatScheduleCount(undefined, true)).toBe("some");
    expect(chatScheduleCount(undefined, false)).toBeNull();
    expect(chatScheduleCount(undefined, undefined)).toBeNull();
  });
});

describe("deleteStopsSchedulesText", () => {
  it("names what stops", () => {
    expect(deleteStopsSchedulesText({ patrols: 1, timers: 0 })).toBe("This also stops its patrol.");
    expect(deleteStopsSchedulesText({ patrols: 3, timers: 0 })).toBe("This also stops its 3 patrols.");
    expect(deleteStopsSchedulesText({ patrols: 0, timers: 1 })).toBe("This also stops its timer.");
    expect(deleteStopsSchedulesText({ patrols: 0, timers: 2 })).toBe("This also stops its 2 timers.");
    expect(deleteStopsSchedulesText({ patrols: 1, timers: 1 })).toBe("This also stops its patrols and timers.");
    expect(deleteStopsSchedulesText("some")).toBe("This also stops any patrol or timer in it.");
  });

  it("says nothing for a chat with none", () => {
    expect(deleteStopsSchedulesText(null)).toBe("");
  });
});

describe("bulkDeleteStopsSchedulesText", () => {
  it("counts the selected chats that have one", () => {
    expect(bulkDeleteStopsSchedulesText([null, null])).toBe("");
    expect(bulkDeleteStopsSchedulesText([{ patrols: 1, timers: 0 }, null])).toBe("One of these has a patrol or timer, which stops too.");
    expect(bulkDeleteStopsSchedulesText([{ patrols: 1, timers: 0 }, "some", null])).toBe("2 of these have patrols or timers, which stop too.");
  });

  it("reads as the single delete for a selection of one", () => {
    expect(bulkDeleteStopsSchedulesText([{ patrols: 0, timers: 1 }])).toBe("This also stops its timer.");
    expect(bulkDeleteStopsSchedulesText([null])).toBe("");
  });
});
