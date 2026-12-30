import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import {
  formatScheduleCadence,
  PatrolBanner,
  scheduleMetaParts,
} from "./PatrolBanner";
import { editBody, PatrolsDialog } from "./PatrolsDialog";
import type { ChatSchedule } from "./history";

describe("formatScheduleCadence", () => {
  it("formats recurring cron cadences and one-shot timers", () => {
    expect(
      formatScheduleCadence({
        id: "1",
        conversation_id: "c1",
        kind: "patrol",
        title: "Hourly",
        prompt: "check",
        cron: "0 * * * *",
        timezone: "UTC",
        status: "active",
        run_count: 2,
        next_run_at: 2000,
        created_at: 1000,
        updated_at: 1000,
      }),
    ).toBe("Every hour");

    expect(
      formatScheduleCadence({
        id: "2",
        conversation_id: "c1",
        kind: "timer",
        title: "Timer",
        prompt: "check",
        timezone: "UTC",
        duration_seconds: 1800,
        status: "active",
        run_count: 0,
        next_run_at: 2000,
        created_at: 1000,
        updated_at: 1000,
      }),
    ).toBe("One-shot (30m)");

    expect(
      formatScheduleCadence({
        id: "3",
        conversation_id: "c1",
        kind: "patrol",
        title: "Weekday Digest",
        prompt: "check inbox",
        cron: "0 9 * * 1-5",
        timezone: "America/New_York",
        status: "active",
        run_count: 4,
        next_run_at: 2000,
        created_at: 1000,
        updated_at: 1000,
      }),
    ).toBe("Weekdays at 09:00 · America/New_York");
  });

  // 10:00 in Prague is 04:00 in New York: a clock time names its zone, so a
  // reader elsewhere does not take it for their own 10:00. An interval reads
  // the same everywhere and names none.
  it("names the patrol's zone beside a clock time, not beside an interval", () => {
    const at = (cron: string, timezone?: string) =>
      formatScheduleCadence({ ...sampleSchedule, cron, timezone });
    expect(at("0 10 * * *", "Europe/Prague")).toBe("Daily at 10:00 · Europe/Prague");
    expect(at("30 7 * * 1-5", "America/Argentina/Buenos_Aires")).toBe(
      "Weekdays at 07:30 · America/Argentina/Buenos_Aires",
    );
    expect(at("0 10 * * *", "UTC")).toBe("Daily at 10:00 · UTC");
    expect(at("0 */2 * * *", "Europe/Prague")).toBe("Every 2h");
    expect(at("*/30 * * * *", "Europe/Prague")).toBe("Every 30m");
    // The add form passes no zone: it names the zone on its own line.
    expect(at("0 10 * * *")).toBe("Daily at 10:00");
    // A timer counts down from when it was set: no clock time, no zone.
    expect(formatScheduleCadence({ ...timerSchedule, timezone: "Europe/Prague" })).toBe("One-shot (2h)");
  });
});

const nowSec = () => Math.floor(Date.now() / 1000);

// The status line as ScheduleMetaLine reads it.
const metaText = (sc: ChatSchedule, now: number) => scheduleMetaParts(sc, now).join(" · ");

const sampleSchedule: ChatSchedule = {
  id: "sched-1",
  conversation_id: "conv-1",
  kind: "patrol",
  title: "Pacing & Margin Patrol",
  prompt: "Check margin and pacing every 2 hours.",
  cron: "0 */2 * * *",
  timezone: "America/New_York",
  status: "active",
  run_count: 3,
  next_run_at: nowSec() + 3600,
  created_at: nowSec() - 7200,
  updated_at: nowSec() - 60,
};

const timerSchedule: ChatSchedule = {
  ...sampleSchedule,
  id: "sched-2",
  kind: "timer",
  title: "Follow up on deal IDs",
  prompt: "Confirm the deal IDs are live.",
  cron: undefined,
  duration_seconds: 7200,
  run_count: 0,
  max_runs: 1,
};

describe("scheduleMetaParts", () => {
  it("leads with Paused for a paused patrol and drops the countdown", () => {
    const now = nowSec();
    expect(metaText({ ...sampleSchedule, next_run_at: now + 3600 }, now)).toBe(
      "Every 2h · in 1h · Run #3",
    );
    expect(metaText({ ...sampleSchedule, status: "paused" }, now)).toBe(
      "Paused · Every 2h · Run #3",
    );
  });

  it("names the zone after a clock time, before the countdown", () => {
    const now = nowSec();
    const prague = { ...sampleSchedule, cron: "0 10 * * *", timezone: "Europe/Prague", next_run_at: now + 3600 };
    expect(metaText(prague, now)).toBe("Daily at 10:00 · Europe/Prague · in 1h · Run #3");
    expect(metaText({ ...prague, status: "paused" }, now)).toBe(
      "Paused · Daily at 10:00 · Europe/Prague · Run #3",
    );
  });
});

function renderBar(overrides: Partial<Parameters<typeof PatrolBanner>[0]> = {}) {
  const props = {
    schedules: [sampleSchedule],
    approvalMode: "auto" as const,
    isStreaming: false,
    onChangeApprovalMode: vi.fn(),
    onRunNow: vi.fn(),
    onTogglePause: vi.fn(),
    onHide: vi.fn(),
    onReview: vi.fn(),
    ...overrides,
  };
  render(<PatrolBanner {...props} />);
  return props;
}

describe("PatrolBanner", () => {
  it("renders the patrol summary with Run now, Pause and Hide, and no stop control", async () => {
    const props = renderBar();
    expect(screen.getByTestId("patrol-banner")).toBeInTheDocument();
    expect(screen.getByText("Pacing & Margin Patrol")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Run now" }));
    await waitFor(() => expect(props.onRunNow).toHaveBeenCalledWith("sched-1"));
    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    await waitFor(() => expect(props.onTogglePause).toHaveBeenCalledWith("sched-1", "active"));

    // Ryan (Raptive, 2026-11-17) clicked the bar's "×" to dismiss it and it
    // cancelled his patrol. Nothing on the bar may stop a patrol now.
    expect(screen.queryByRole("button", { name: /stop|cancel|remove/i })).toBeNull();
    const hide = screen.getByRole("button", { name: "Hide patrol bar. The patrol keeps running." });
    fireEvent.click(hide);
    expect(props.onHide).toHaveBeenCalledTimes(1);
  });

  it("names a clock-time patrol's zone, in a line that wraps between its pieces", () => {
    renderBar({
      schedules: [{ ...sampleSchedule, cron: "0 10 * * *", timezone: "Europe/Prague", next_run_at: nowSec() + 3630 }],
    });
    const line = screen.getByTestId("patrol-bar-meta");
    expect(line).toHaveTextContent("Daily at 10:00 · Europe/Prague · in 1h · Run #3");
    // Cut off with an ellipsis, the zone would push the countdown out of
    // sight; each piece wraps whole instead, the "·" ending its line.
    expect(line).not.toHaveClass("truncate");
    expect(Array.from(line.children, (c) => c.textContent)).toEqual([
      "Daily at 10:00\u00a0·",
      "Europe/Prague\u00a0·",
      "in 1h\u00a0·",
      "Run #3",
    ]);
    // A zone wider than the line breaks at its slashes, not mid-word, and
    // copies as it is: nothing invisible between its pieces.
    expect(Array.from(line.children[1].querySelectorAll(".break-mark"), (s) => s.previousSibling?.textContent)).toEqual([
      "Europe/",
    ]);
    expect(line.textContent).not.toMatch(/[\u200b\u00ad]/);
  });

  it("keeps Run now for a paused patrol (the server runs it once) and offers Resume", () => {
    const props = renderBar({ schedules: [{ ...sampleSchedule, status: "paused" }] });
    const run = screen.getByRole("button", { name: "Run now" });
    expect(run).toBeEnabled();
    expect(screen.getByRole("button", { name: "Resume" })).toBeEnabled();
    fireEvent.click(run);
    expect(props.onRunNow).toHaveBeenCalledWith("sched-1");
  });

  it("shows the approval mode as a dropdown and switches without asking for Manual/Auto", async () => {
    const user = userEvent.setup();
    const props = renderBar({ approvalMode: "auto" });
    const trigger = screen.getByRole("button", { name: "Approval mode: Auto-approve" });
    await user.click(trigger);
    const menu = await screen.findByTestId("patrol-mode-menu-content");
    expect(within(menu).getByRole("menuitemradio", { name: /Auto-approve/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    await user.click(within(menu).getByRole("menuitemradio", { name: /Manual/ }));
    expect(props.onChangeApprovalMode).toHaveBeenCalledWith("manual");
  });

  it("asks before switching an armed patrol to Autonomous", async () => {
    const user = userEvent.setup();
    const props = renderBar({ approvalMode: "manual" });
    await user.click(screen.getByRole("button", { name: "Approval mode: Manual" }));
    const menu = await screen.findByTestId("patrol-mode-menu-content");
    await user.click(within(menu).getByRole("menuitemradio", { name: /Autonomous/ }));
    expect(props.onChangeApprovalMode).not.toHaveBeenCalled();
    expect(screen.getByTestId("patrol-mode-confirm")).toBeInTheDocument();

    await user.click(screen.getByRole("menuitem", { name: "Keep current" }));
    expect(screen.queryByTestId("patrol-mode-confirm")).toBeNull();
    expect(props.onChangeApprovalMode).not.toHaveBeenCalled();

    await user.click(within(menu).getByRole("menuitemradio", { name: /Autonomous/ }));
    await user.click(screen.getByTestId("patrol-mode-confirm-autonomous"));
    expect(props.onChangeApprovalMode).toHaveBeenCalledWith("autonomous");
  });

  it("switches a paused patrol to Autonomous without the extra confirm", async () => {
    const user = userEvent.setup();
    const props = renderBar({
      approvalMode: "manual",
      schedules: [{ ...sampleSchedule, status: "paused" }],
    });
    await user.click(screen.getByRole("button", { name: "Approval mode: Manual" }));
    const menu = await screen.findByTestId("patrol-mode-menu-content");
    await user.click(within(menu).getByRole("menuitemradio", { name: /Autonomous/ }));
    expect(props.onChangeApprovalMode).toHaveBeenCalledWith("autonomous");
  });

  it("hides the approval-mode control from someone who cannot change it", () => {
    renderBar({ onChangeApprovalMode: undefined });
    expect(screen.queryByTestId("patrol-mode-menu")).toBeNull();
  });

  it("offers no Hide while an approval waits, since the bar must stay", () => {
    renderBar({ pendingApprovals: 1 });
    expect(screen.queryByTestId("patrol-bar-hide")).toBeNull();
  });

  it("keeps each row's controls busy until its own request settles", async () => {
    let finishA!: () => void;
    const onTogglePause = vi.fn((id: string) =>
      id === "sched-1" ? new Promise<void>((r) => (finishA = r)) : new Promise<void>(() => {}),
    );
    renderBar({ schedules: [sampleSchedule, { ...timerSchedule, title: "Timer B" }], onTogglePause });
    const [pauseA, pauseB] = screen.getAllByRole("button", { name: "Pause" });
    fireEvent.click(pauseA);
    fireEvent.click(pauseB);
    await act(async () => finishA());
    expect(pauseA).toBeEnabled();
    expect(pauseB).toBeDisabled();
  });

  it("flags a waiting approval with a Review button", () => {
    const props = renderBar({ pendingApprovals: 1 });
    expect(screen.getByTestId("patrol-bar-attention")).toHaveTextContent(
      "An action is waiting for your approval",
    );
    fireEvent.click(screen.getByRole("button", { name: "Review" }));
    expect(props.onReview).toHaveBeenCalledTimes(1);
  });
});

// The card's expand toggle: the one button on it carrying aria-expanded.
function cardToggle(index: number) {
  const card = screen.getAllByTestId("patrols-card")[index];
  return within(card).getByRole("button", { expanded: false });
}

function dialogProps(overrides: Partial<Parameters<typeof PatrolsDialog>[0]> = {}) {
  return {
    schedules: [sampleSchedule, timerSchedule],
    approvalMode: "auto" as const,
    canChangeApprovalMode: true,
    onRequireAutonomousAccept: vi.fn(),
    onChangeApprovalMode: vi.fn(),
    barShown: true,
    onSetBarShown: vi.fn(),
    onReview: vi.fn(),
    onRunNow: vi.fn(),
    onTogglePause: vi.fn(),
    onRemove: vi.fn().mockResolvedValue(true),
    onSave: vi.fn().mockResolvedValue(true),
    onStart: vi.fn().mockResolvedValue(true),
    onClose: vi.fn(),
    ...overrides,
  };
}

function renderDialog(overrides: Partial<Parameters<typeof PatrolsDialog>[0]> = {}) {
  const props = dialogProps(overrides);
  render(<PatrolsDialog {...props} />);
  return props;
}

describe("PatrolsDialog", () => {
  it("lists the chat's patrols and toggles the Patrol bar", () => {
    const props = renderDialog({ barShown: false });
    expect(screen.getByRole("dialog", { name: "Patrols & timers" })).toBeInTheDocument();
    expect(screen.getAllByTestId("patrols-card")).toHaveLength(2);
    // A hidden bar is still reachable here: the switch shows it again.
    const toggle = screen.getByRole("switch", { name: "Show bar above composer" });
    expect(toggle).toHaveAttribute("aria-checked", "false");
    fireEvent.click(toggle);
    expect(props.onSetBarShown).toHaveBeenCalledWith(true);
    // With patrols listed, the new-patrol form waits behind its button.
    expect(screen.queryByTestId("patrol-form-new")).toBeNull();
    expect(screen.getByTestId("patrols-add")).toBeInTheDocument();
  });

  it("names a clock-time patrol's zone in its card, beside the approval mode", () => {
    renderDialog({
      schedules: [{ ...sampleSchedule, cron: "0 10 * * *", timezone: "Europe/Prague", next_run_at: nowSec() + 3630 }],
    });
    const line = screen.getByTestId("patrols-card-meta");
    expect(line).toHaveTextContent("Daily at 10:00 · Europe/Prague · in 1h · Run #3 · Auto-approve");
    expect(line).not.toHaveClass("truncate");
  });

  it("removes a patrol only on a second, confirming click", async () => {
    const props = renderDialog();
    fireEvent.click(cardToggle(0));
    const remove = screen.getByTestId("patrols-remove");
    expect(remove).toHaveTextContent("Remove patrol");
    fireEvent.click(remove);
    expect(props.onRemove).not.toHaveBeenCalled();
    expect(remove).toHaveTextContent("Confirm remove");
    fireEvent.click(remove);
    await waitFor(() => expect(props.onRemove).toHaveBeenCalledWith("sched-1"));
  });

  it("drops a pending remove confirmation when the card collapses", () => {
    const props = renderDialog();
    const header = cardToggle(0);
    fireEvent.click(header);
    fireEvent.click(screen.getByTestId("patrols-remove"));
    fireEvent.click(header);
    fireEvent.click(header);
    expect(screen.getByTestId("patrols-remove")).toHaveTextContent("Remove patrol");
    expect(props.onRemove).not.toHaveBeenCalled();
  });

  it("calls a timer's stop Cancel timer", () => {
    renderDialog();
    fireEvent.click(cardToggle(1));
    expect(screen.getByTestId("patrols-remove")).toHaveTextContent("Cancel timer");
  });

  it("edits the task and sends only what changed", async () => {
    const props = renderDialog();
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const form = screen.getByTestId("patrol-form-edit");
    fireEvent.change(within(form).getByRole("textbox", { name: "What to check & do each run" }), {
      target: { value: "Check margin only." },
    });
    fireEvent.click(within(form).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(props.onSave).toHaveBeenCalledTimes(1));
    expect(props.onSave).toHaveBeenCalledWith("sched-1", { prompt: "Check margin only." }, "auto");
    await waitFor(() => expect(screen.queryByTestId("patrol-form-edit")).toBeNull());
  });

  it("turns rereading the whole chat on for one patrol", async () => {
    const props = renderDialog();
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const form = screen.getByTestId("patrol-form-edit");
    const toggle = within(form).getByRole("switch", { name: "Reread the whole chat on every run" });
    expect(toggle).not.toBeChecked();
    expect(toggle).toHaveAccessibleDescription(/reads notes the last run saved/);
    fireEvent.click(toggle);
    fireEvent.click(within(form).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(props.onSave).toHaveBeenCalledWith("sched-1", { full_history: true }, "auto"));
  });

  // An edit can stay open, hidden, while other cards are looked at; what
  // changed meanwhile and was left alone in the form is not put back.
  it("shows and sends only what was changed in the form, not what changed elsewhere since it opened", async () => {
    const props = dialogProps();
    const { rerender } = render(<PatrolsDialog {...props} />);
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    // The edit is kept, hidden, while the other card is open.
    fireEvent.click(cardToggle(1));
    // The task, the schedule and the chat's approval mode change elsewhere
    // meanwhile.
    rerender(
      <PatrolsDialog
        {...props}
        approvalMode="manual"
        schedules={[
          { ...sampleSchedule, prompt: "Check margin, pacing and spend.", cron: "30 6 * * *", timezone: "UTC" },
          timerSchedule,
        ]}
      />,
    );
    fireEvent.click(cardToggle(0));
    const form = screen.getByTestId("patrol-form-edit");
    // The form shows them as they are now.
    expect((within(form).getByRole("textbox", { name: "What to check & do each run" }) as HTMLTextAreaElement).value).toBe(
      "Check margin, pacing and spend.",
    );
    expect(within(form).getByRole("radio", { name: /^Manual/ })).toBeChecked();
    expect(within(form).getByTestId("patrol-form-summary")).toHaveTextContent("Daily at 06:30");
    fireEvent.change(within(form).getByLabelText(/^Label/), { target: { value: "Pacing watch" } });
    fireEvent.click(within(form).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(props.onSave).toHaveBeenCalledTimes(1));
    expect(props.onSave).toHaveBeenCalledWith("sched-1", { title: "Pacing watch" }, "manual");
  });

  // A stored schedule the rules refuse today (made before them, or one whose
  // cadence verdict the clock has moved) is not re-judged by an edit that
  // leaves it alone, and is not shown as wrong while Save stays on.
  it("leaves a stored schedule alone until the edit touches it, then names its problem once", async () => {
    const stored: ChatSchedule = { ...sampleSchedule, cron: "*/2 * * * *", timezone: "UTC" };
    const props = renderDialog({ schedules: [stored] });
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const form = screen.getByTestId("patrol-form-edit");
    expect(within(form).queryByTestId("patrol-popover-schedule-problem")).toBeNull();
    fireEvent.change(within(form).getByRole("textbox", { name: "What to check & do each run" }), {
      target: { value: "Check margin only." },
    });
    const save = within(form).getByRole("button", { name: "Save changes" });
    expect(save).toBeEnabled();

    fireEvent.change(within(form).getByTestId("patrol-popover-schedule-frequency"), { target: { value: "custom_cron" } });
    fireEvent.change(within(form).getByTestId("patrol-popover-schedule-raw-cron"), { target: { value: "61 * * * *" } });
    const message = "The minute field allows 0–59; 61 is out of range.";
    expect(within(form).getAllByText(message)).toHaveLength(1);
    expect(save).toBeDisabled();
    expect(document.getElementById(save.getAttribute("aria-describedby") ?? "")?.textContent).toBe(message);
    expect(within(form).getByTestId("patrol-form-summary")).toHaveTextContent("Choose when it should run");

    fireEvent.change(within(form).getByTestId("patrol-popover-schedule-raw-cron"), { target: { value: "*/2 * * * *" } });
    expect(save).toBeDisabled();
    fireEvent.change(within(form).getByTestId("patrol-popover-schedule-raw-cron"), { target: { value: "*/10 * * * *" } });
    fireEvent.click(save);
    await waitFor(() => expect(props.onSave).toHaveBeenCalledTimes(1));
    expect(props.onSave).toHaveBeenCalledWith(
      "sched-1",
      expect.objectContaining({ prompt: "Check margin only.", cron: "*/10 * * * *" }),
      "auto",
    );
  });

  // #2105 QA: the cards take turns being open, and opening another card, or
  // the new form, threw away an edit in progress.
  it("keeps an edit in progress, and the new form's, while another card or form is shown", () => {
    renderDialog();
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const edit = screen.getByTestId("patrol-form-edit");
    const task = () => within(edit).getByLabelText("What to check & do each run") as HTMLTextAreaElement;
    fireEvent.change(task(), { target: { value: "Check margin only." } });

    // Another card opens: the edit is hidden, not dropped.
    fireEvent.click(cardToggle(1));
    expect(edit).not.toBeVisible();

    // The new form opens beside it, and gets its own text.
    fireEvent.click(screen.getByTestId("patrols-add"));
    const fresh = screen.getByTestId("patrol-form-new");
    const freshTask = () => within(fresh).getByLabelText("What to check & do each run") as HTMLTextAreaElement;
    fireEvent.change(freshTask(), { target: { value: "Watch the budget." } });

    // Opening the edited card shows its edit again, one form at a time.
    fireEvent.click(cardToggle(0));
    expect(edit).toBeVisible();
    expect(task().value).toBe("Check margin only.");
    expect(fresh).not.toBeVisible();

    // And the new form comes back with what was typed in it.
    fireEvent.click(screen.getByTestId("patrols-add"));
    expect(fresh).toBeVisible();
    expect(freshTask().value).toBe("Watch the budget.");
    expect(edit).not.toBeVisible();

    // Closing the card itself still ends its edit.
    fireEvent.click(cardToggle(0));
    fireEvent.click(within(screen.getAllByTestId("patrols-card")[0]).getByRole("button", { expanded: true }));
    fireEvent.click(cardToggle(0));
    expect(screen.queryByTestId("patrol-form-edit")).toBeNull();
    expect(screen.getByRole("button", { name: "Edit schedule & task" })).toBeInTheDocument();
  });

  it("keeps a half-filled new patrol while another one's edit is open", () => {
    renderDialog();
    fireEvent.click(screen.getByTestId("patrols-add"));
    const fresh = screen.getByTestId("patrol-form-new");
    const freshTask = () => within(fresh).getByLabelText("What to check & do each run") as HTMLTextAreaElement;
    fireEvent.change(freshTask(), { target: { value: "Watch the budget." } });

    fireEvent.click(cardToggle(1));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    expect(screen.getByTestId("patrol-form-edit")).toBeVisible();
    expect(fresh).not.toBeVisible();

    fireEvent.click(screen.getByTestId("patrols-add"));
    expect(fresh).toBeVisible();
    expect(freshTask().value).toBe("Watch the budget.");
  });

  it("shows the half-filled new patrol again when the one being edited goes away", () => {
    const props = dialogProps();
    const { rerender } = render(<PatrolsDialog {...props} />);
    fireEvent.click(screen.getByTestId("patrols-add"));
    const fresh = () => screen.getByTestId("patrol-form-new");
    const freshTask = () => within(fresh()).getByLabelText("What to check & do each run") as HTMLTextAreaElement;
    fireEvent.change(freshTask(), { target: { value: "Watch the budget." } });
    fireEvent.click(cardToggle(1));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    expect(fresh()).not.toBeVisible();

    // The timer being edited ends: its card goes, and the new patrol is back.
    rerender(<PatrolsDialog {...props} schedules={[sampleSchedule]} />);
    expect(fresh()).toBeVisible();
    expect(freshTask().value).toBe("Watch the budget.");

    // The same when the last patrol, being edited, is removed elsewhere.
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    expect(fresh()).not.toBeVisible();
    rerender(<PatrolsDialog {...props} schedules={[]} />);
    expect(fresh()).toBeVisible();
    expect(freshTask().value).toBe("Watch the budget.");
  });

  it("starts a new patrol from the add form", async () => {
    const props = renderDialog({ initialPrompt: "Check Deal 123 pacing." });
    fireEvent.click(screen.getByTestId("patrols-add"));
    const form = screen.getByTestId("patrol-form-new");
    fireEvent.click(within(form).getByRole("radio", { name: "Every 1h" }));
    fireEvent.click(within(form).getByRole("button", { name: "Start patrol" }));
    await waitFor(() => expect(props.onStart).toHaveBeenCalledTimes(1));
    expect(vi.mocked(props.onStart).mock.calls[0][0]).toMatchObject({
      title: "Recurring Patrol",
      prompt: "Check Deal 123 pacing.",
      cron: "0 * * * *",
      autoApprove: true,
      approvalMode: "auto",
      // Adding next to a running patrol must add, never overwrite it.
      allowMultiple: true,
    });
  });

  it("asks before the dialog's mode control switches a running patrol to Autonomous", () => {
    const props = renderDialog();
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByTestId("patrols-mode-autonomous"));
    expect(props.onChangeApprovalMode).not.toHaveBeenCalled();
    const confirm = screen.getByTestId("patrols-autonomous-confirm");
    fireEvent.click(within(confirm).getByRole("button", { name: "Keep current" }));
    expect(props.onChangeApprovalMode).not.toHaveBeenCalled();
    fireEvent.click(screen.getByTestId("patrols-mode-autonomous"));
    fireEvent.click(screen.getByRole("button", { name: "Switch to Autonomous" }));
    expect(props.onChangeApprovalMode).toHaveBeenCalledWith("autonomous");
  });

  it("moves through a running patrol's modes by arrow without switching it; Space or Enter picks", () => {
    const props = renderDialog();
    fireEvent.click(cardToggle(0));
    const auto = screen.getByTestId("patrols-mode-auto");
    auto.focus();
    fireEvent.keyDown(auto, { key: "ArrowRight" });
    expect(document.activeElement).toBe(screen.getByTestId("patrols-mode-autonomous"));
    fireEvent.keyDown(document.activeElement!, { key: "Home" });
    expect(document.activeElement).toBe(screen.getByTestId("patrols-mode-manual"));
    // From Manual, ArrowLeft wraps to Autonomous: no confirmation opens.
    fireEvent.keyDown(document.activeElement!, { key: "ArrowLeft" });
    expect(document.activeElement).toBe(screen.getByTestId("patrols-mode-autonomous"));
    expect(props.onChangeApprovalMode).not.toHaveBeenCalled();
    expect(screen.queryByTestId("patrols-autonomous-confirm")).toBeNull();
    expect(screen.getByTestId("patrols-mode-auto")).toHaveAttribute("aria-checked", "true");
    // Space or Enter is the button's click.
    fireEvent.keyDown(document.activeElement!, { key: "Home" });
    fireEvent.click(document.activeElement!);
    expect(props.onChangeApprovalMode).toHaveBeenCalledWith("manual");
  });

  it("asks before the edit form picks Autonomous while a patrol runs, then shows the risk prompt", () => {
    const props = renderDialog();
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const form = screen.getByTestId("patrol-form-edit");
    fireEvent.click(within(form).getByRole("radio", { name: "Autonomous" }));
    expect(within(form).getByRole("radio", { name: "Autonomous" })).toHaveAttribute("aria-checked", "false");
    fireEvent.click(within(form).getByRole("button", { name: "Switch to Autonomous" }));
    // Entering Autonomous always shows the risk prompt; only its acceptance picks it.
    expect(props.onRequireAutonomousAccept).toHaveBeenCalledTimes(1);
    expect(within(form).getByRole("radio", { name: "Autonomous" })).toHaveAttribute("aria-checked", "false");
    act(() => vi.mocked(props.onRequireAutonomousAccept).mock.calls[0][0]());
    expect(within(form).getByRole("radio", { name: "Autonomous" })).toHaveAttribute("aria-checked", "true");
  });

  it("keeps each card busy until its own request settles", async () => {
    let finishA!: () => void;
    const onTogglePause = vi.fn((id: string) =>
      id === "sched-1" ? new Promise<void>((r) => (finishA = r)) : new Promise<void>(() => {}),
    );
    renderDialog({ onTogglePause });
    const pauseA = screen.getByRole("button", { name: `Pause ${sampleSchedule.title}` });
    const pauseB = screen.getByRole("button", { name: `Pause ${timerSchedule.title}` });
    fireEvent.click(pauseA);
    fireEvent.click(pauseB);
    await act(async () => finishA());
    expect(pauseA).toBeEnabled();
    expect(pauseB).toBeDisabled();
  });

  it("keeps a card's Edit off while its Run now is pending", async () => {
    let finish!: () => void;
    renderDialog({ onRunNow: vi.fn(() => new Promise<void>((r) => (finish = r))) });
    fireEvent.click(cardToggle(0));
    const edit = screen.getByRole("button", { name: "Edit schedule & task" });
    fireEvent.click(screen.getAllByRole("button", { name: "Run now" })[0]);
    await waitFor(() => expect(edit).toBeDisabled());
    await act(async () => finish());
    expect(edit).toBeEnabled();
  });

  it("keeps a card's Run now and Pause off while its edit is saving", async () => {
    let finish!: (ok: boolean) => void;
    renderDialog({ onSave: vi.fn(() => new Promise<boolean>((r) => (finish = r))) });
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const form = screen.getByTestId("patrol-form-edit");
    fireEvent.change(within(form).getByRole("textbox", { name: "What to check & do each run" }), {
      target: { value: "Check margin only." },
    });
    fireEvent.click(within(form).getByRole("button", { name: "Save changes" }));
    const pause = screen.getByRole("button", { name: `Pause ${sampleSchedule.title}` });
    await waitFor(() => expect(pause).toBeDisabled());
    await act(async () => finish(true));
    expect(pause).toBeEnabled();
  });

  it("shows an action's failure inside the dialog, above its scrim", () => {
    const props = renderDialog({ error: "Patrol not found", onDismissError: vi.fn() });
    expect(screen.getByTestId("patrols-error")).toHaveTextContent("Patrol not found");
    fireEvent.click(screen.getByRole("button", { name: "Dismiss error" }));
    expect(props.onDismissError).toHaveBeenCalledTimes(1);
  });

  it("shows a running timer's own deadline until its schedule is changed", () => {
    const due = new Date(Date.now() + 15 * 60_000);
    const time = due.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
    renderDialog({ schedules: [{ ...timerSchedule, next_run_at: Math.floor(due.getTime() / 1000) }] });
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const form = screen.getByTestId("patrol-form-edit");
    if (due.toDateString() === new Date().toDateString()) {
      expect(form).toHaveTextContent(`Runs once · today at ${time}`);
    } else {
      expect(form).toHaveTextContent(time);
    }
  });

  it("shows a paused timer's delay, not a deadline it won't keep", () => {
    // Pausing keeps next_run_at (here already past); resuming restarts the delay.
    renderDialog({
      schedules: [{ ...timerSchedule, status: "paused", next_run_at: nowSec() - 600 }],
    });
    fireEvent.click(cardToggle(0));
    fireEvent.click(screen.getByRole("button", { name: "Edit schedule & task" }));
    const form = screen.getByTestId("patrol-form-edit");
    expect(form).toHaveTextContent("Paused · One-shot (2h)");
    expect(form).not.toHaveTextContent("Runs once");
  });

  it("keeps the remove confirmation armed when the DELETE fails", async () => {
    const props = renderDialog({ onRemove: vi.fn().mockResolvedValue(false) });
    fireEvent.click(cardToggle(0));
    const remove = screen.getByTestId("patrols-remove");
    fireEvent.click(remove);
    fireEvent.click(remove);
    await waitFor(() => expect(props.onRemove).toHaveBeenCalledTimes(1));
    expect(screen.getByTestId("patrols-remove")).toHaveTextContent("Confirm remove");
  });
});

describe("PatrolsDialog in a sealed (lockdown) chat", () => {
  it("manages existing patrols but offers no way to start one", () => {
    renderDialog({ canCreate: false });
    expect(screen.getAllByTestId("patrols-card")).toHaveLength(2);
    expect(screen.queryByTestId("patrols-add")).toBeNull();
    expect(screen.queryByTestId("patrol-form-new")).toBeNull();
    fireEvent.click(cardToggle(0));
    expect(screen.getByTestId("patrols-remove")).toBeInTheDocument();
  });

  it("says so instead of showing the form once none are left", () => {
    renderDialog({ canCreate: false, schedules: [] });
    expect(screen.queryByTestId("patrol-form-new")).toBeNull();
    expect(screen.getByText("No patrols or timers in this chat.")).toBeInTheDocument();
  });
});

describe("PatrolsDialog with no patrols (first patrol)", () => {
  it("opens straight on the new-patrol form, with no Cancel", () => {
    renderDialog({ schedules: [] });
    const form = screen.getByTestId("patrol-form-new");
    expect(form).toBeInTheDocument();
    expect(within(form).queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(screen.queryByTestId("patrols-add")).toBeNull();
  });

  it("builds a custom recurring schedule without typing raw cron", async () => {
    const props = renderDialog({ schedules: [], initialPrompt: "Summarize unread emails." });
    const repeats = screen.getByRole("group", { name: "Repeats" });
    fireEvent.click(within(repeats).getByRole("radio", { name: "Custom" }));
    expect(screen.getByTestId("patrol-custom-builder")).toBeInTheDocument();
    fireEvent.change(screen.getByTestId("patrol-popover-schedule-frequency"), {
      target: { value: "weekdays" },
    });
    fireEvent.change(screen.getByTestId("patrol-popover-schedule-time"), {
      target: { value: "08:30" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Start patrol" }));
    await waitFor(() => expect(props.onStart).toHaveBeenCalledTimes(1));
    expect(vi.mocked(props.onStart).mock.calls[0][0]).toMatchObject({
      prompt: "Summarize unread emails.",
      cron: "30 8 * * 1-5",
    });
    // A chat's first patrol is a plain create.
    expect(vi.mocked(props.onStart).mock.calls[0][0].allowMultiple).toBeUndefined();
  });

  it("makes the schedule presets one radio group: one Tab stop, the arrows move the choice through Repeats and Once", () => {
    renderDialog({ schedules: [], initialPrompt: "Check pacing." });
    const schedule = screen.getByRole("radiogroup", { name: "Schedule" });
    const repeats = within(schedule).getByRole("group", { name: "Repeats" });
    const once = within(schedule).getByRole("group", { name: "Once (timer)" });
    const tabStops = () =>
      within(schedule).getAllByRole("radio").filter((r) => r.tabIndex === 0).map((r) => r.textContent);
    const start = within(repeats).getAllByRole("radio").find((r) => r.getAttribute("aria-checked") === "true")!;
    expect(tabStops()).toEqual([start.textContent]);
    start.focus();
    fireEvent.keyDown(start, { key: "Home" });
    expect(document.activeElement).toBe(within(repeats).getByRole("radio", { name: "Every 1h" }));
    expect(within(repeats).getByRole("radio", { name: "Every 1h" })).toHaveAttribute("aria-checked", "true");
    // The arrows carry on from Repeats into Once: one choice across both.
    fireEvent.keyDown(document.activeElement!, { key: "ArrowLeft" });
    expect(document.activeElement).toBe(within(once).getByRole("radio", { name: "Custom" }));
    fireEvent.keyDown(document.activeElement!, { key: "ArrowUp" });
    fireEvent.keyDown(document.activeElement!, { key: "ArrowUp" });
    expect(within(once).getByRole("radio", { name: "In 30m" })).toHaveAttribute("aria-checked", "true");
    fireEvent.keyDown(document.activeElement!, { key: "ArrowLeft" });
    expect(within(repeats).getByRole("radio", { name: "Custom" })).toHaveAttribute("aria-checked", "true");
    fireEvent.keyDown(document.activeElement!, { key: "End" });
    expect(within(once).getByRole("radio", { name: "Custom" })).toHaveAttribute("aria-checked", "true");
    expect(within(repeats).queryAllByRole("radio", { checked: true })).toHaveLength(0);
    expect(tabStops()).toEqual(["Custom"]);
    expect(within(once).getByRole("radio", { name: "Custom" }).tabIndex).toBe(0);
    // The custom timer's quick picks are a group of their own.
    const delays = screen.getByRole("radiogroup", { name: "Run once in" });
    expect(within(delays).getAllByRole("radio").filter((r) => r.tabIndex === 0)).toHaveLength(1);
  });

  it("sets a one-time timer, clamping a custom duration when the unit changes", async () => {
    const props = renderDialog({ schedules: [], initialPrompt: "Follow up once." });
    const once = screen.getByRole("group", { name: "Once (timer)" });
    fireEvent.click(within(once).getByRole("radio", { name: "Custom" }));
    fireEvent.change(screen.getByLabelText("Timer duration"), { target: { value: "1440" } });
    fireEvent.change(screen.getByLabelText("Timer unit"), { target: { value: "hours" } });
    fireEvent.click(screen.getByRole("button", { name: "Set timer" }));
    await waitFor(() => expect(props.onStart).toHaveBeenCalledTimes(1));
    expect(vi.mocked(props.onStart).mock.calls[0][0]).toMatchObject({ durationSeconds: 168 * 3600 });
  });

  it("offers a non-owner no approval mode, and starts without one", async () => {
    const props = renderDialog({ schedules: [], approvalMode: "autonomous", canChangeApprovalMode: false });
    const form = screen.getByTestId("patrol-form-new");
    expect(within(form).queryByRole("radiogroup", { name: "Approval mode while patrolling" })).toBeNull();
    fireEvent.click(within(form).getByRole("radio", { name: "Every 1h" }));
    fireEvent.click(within(form).getByRole("button", { name: "Start patrol" }));
    await waitFor(() => expect(props.onStart).toHaveBeenCalledTimes(1));
    const input = vi.mocked(props.onStart).mock.calls[0][0];
    expect(input).not.toHaveProperty("approvalMode");
    expect(input).not.toHaveProperty("autoApprove");
    expect(props.onRequireAutonomousAccept).not.toHaveBeenCalled();
  });

  it("asks for the Autonomous risk prompt before picking Autonomous, every time", () => {
    const props = renderDialog({ schedules: [] });
    fireEvent.click(screen.getByRole("radio", { name: "Autonomous" }));
    expect(props.onRequireAutonomousAccept).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("radio", { name: "Autonomous" })).toHaveAttribute("aria-checked", "false");
  });
});

describe("editBody", () => {
  it("keeps cron and duration out of a label- or task-only edit", () => {
    expect(
      editBody(sampleSchedule, {
        title: "New name",
        prompt: sampleSchedule.prompt,
        kind: "patrol",
        cron: "0 */2 * * *",
        timezone: "America/New_York",
        approvalMode: "auto",
        scheduleChanged: false,
        approvalModeChanged: false,
      }),
    ).toEqual({ title: "New name" });
  });

  it("sends full_history only when the edit changed it", () => {
    const edit = (schedule: typeof sampleSchedule, fullHistory: boolean) =>
      editBody(schedule, {
        title: schedule.title,
        prompt: schedule.prompt,
        kind: "patrol",
        approvalMode: "auto",
        scheduleChanged: false,
        approvalModeChanged: false,
        fullHistory,
      });
    expect(edit(sampleSchedule, false)).toEqual({});
    expect(edit(sampleSchedule, true)).toEqual({ full_history: true });
    expect(edit({ ...sampleSchedule, full_history: true }, false)).toEqual({ full_history: false });
  });

  it("sends a new cron with its zone, and turns a timer into a patrol", () => {
    expect(
      editBody(timerSchedule, {
        title: timerSchedule.title,
        prompt: timerSchedule.prompt,
        kind: "patrol",
        cron: "0 9 * * *",
        timezone: "UTC",
        approvalMode: "auto",
        scheduleChanged: true,
        approvalModeChanged: false,
      }),
    ).toEqual({ cron: "0 9 * * *", timezone: "UTC" });
  });

  it("never re-arms a timer the form cannot show exactly (90s) on a rename", () => {
    expect(
      editBody({ ...timerSchedule, duration_seconds: 90 }, {
        title: "Renamed",
        prompt: timerSchedule.prompt,
        kind: "timer",
        durationSeconds: 120,
        approvalMode: "auto",
        scheduleChanged: false,
        approvalModeChanged: false,
      }),
    ).toEqual({ title: "Renamed" });
  });
});

describe("a patrol that is not doing well (docs/PATROL-ALERTS.md)", () => {
  const sc = (over: Partial<ChatSchedule>): ChatSchedule => ({
    id: "s1",
    conversation_id: "c1",
    title: "Deal sweep",
    prompt: "check",
    kind: "patrol",
    cron: "0 * * * *",
    status: "active",
    next_run_at: 0,
    run_count: 3,
    ...over,
  });
  const show = (schedule: ChatSchedule, onTogglePause = vi.fn()) => {
    render(<PatrolBanner schedules={[schedule]} onRunNow={vi.fn()} onTogglePause={onTogglePause} onHide={vi.fn()} />);
    return onTogglePause;
  };

  it("says why fleet paused it, beside Resume", async () => {
    const onTogglePause = show(
      sc({ status: "paused", last_result: "failed", pause_reason: "failures", pause_cause: "model_not_available" }),
    );
    expect(screen.getByTestId("patrol-bar-health")).toHaveTextContent(
      "Paused because its runs kept failing. The chat's model is no longer available.",
    );
    await userEvent.click(screen.getByRole("button", { name: "Resume" }));
    expect(onTogglePause).toHaveBeenCalledWith("s1", "paused");
  });

  it("says nothing for one a person paused or one that is fine", () => {
    show(sc({ status: "paused", last_result: "succeeded" }));
    show(sc({ id: "s2", last_result: "succeeded" }));
    show(sc({ id: "s3" }));
    expect(screen.queryByTestId("patrol-bar-health")).toBeNull();
  });
});
