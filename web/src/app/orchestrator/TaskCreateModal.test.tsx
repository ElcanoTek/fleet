import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, cleanup, within } from "@testing-library/react";
import { TaskCreateModal, normalizeRunIfTimeout } from "./TaskCreateModal";
import type { McpServer, Task, TaskTemplate } from "@/app/shared/lib/orchestratorApi";
import { buildPromptWithRecipients } from "./taskEmailBlock";
import { browserTimeZone } from "@/app/shared/lib/timezones";
import {
  DEFAULT_MODEL,
  DEFAULT_TASK_FALLBACK_MODEL,
  _resetModelTiersForTests,
  setModelTiers,
} from "@/app/lib/modelAliases";
import { __resetClientConfigCacheForTests } from "@/app/lib/useClientConfig";

// Component tests for the redesigned New Task modal: schedule mode segment,
// launch gating + footer reason, blur validation with the design's error copy,
// the email chip field, the dirty-close guard (with form reset on discard),
// and the create path.

const taskTemplates = vi.fn();
const createTask = vi.fn();
const estimateTask = vi.fn();
const uploadFile = vi.fn();
const updateTask = vi.fn();
const rerunTask = vi.fn();
const prompts = vi.fn();
const recipientHistory = vi.fn();

vi.mock("@/app/shared/lib/orchestratorApi", () => ({
  orchestratorApi: {
    taskTemplates: (...args: unknown[]) => taskTemplates(...args),
    createTask: (...args: unknown[]) => createTask(...args),
    estimateTask: (...args: unknown[]) => estimateTask(...args),
    uploadFile: (...args: unknown[]) => uploadFile(...args),
    updateTask: (...args: unknown[]) => updateTask(...args),
    rerunTask: (...args: unknown[]) => rerunTask(...args),
    prompts: (...args: unknown[]) => prompts(...args),
    recipientHistory: (...args: unknown[]) => recipientHistory(...args),
  },
}));

const SERVERS: McpServer[] = [
  { name: "xandr", description: "Xandr DSP", tool_count: 7, accounts: ["client_a"] },
];

const DEFAULT_ON_SERVERS: McpServer[] = [
  { name: "email", description: "Inbound reports", tool_count: 10, enabled: true },
  ...SERVERS,
];

const ALWAYS_ON_SERVERS: McpServer[] = [
  { name: "email", description: "Inbound reports", tool_count: 10, enabled: true, always_on: true },
  ...SERVERS,
];

function renderModal(
  overrides: Partial<Parameters<typeof TaskCreateModal>[0]> = {},
  templateList: TaskTemplate[] = [],
) {
  taskTemplates.mockResolvedValue(templateList);
  const onClose = vi.fn();
  const onCreated = vi.fn();
  const utils = render(
    <TaskCreateModal open servers={SERVERS} onClose={onClose} onCreated={onCreated} {...overrides} />,
  );
  return { ...utils, onClose, onCreated };
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.unstubAllGlobals();
  _resetModelTiersForTests();
  __resetClientConfigCacheForTests();
});

// The pre-filled model pair is the LIVE workspace task tier + the operator's
// scheduler fallback (both from /api/client-config), not a compiled-in pair:
// an admin who changes the task model in Settings must see new tasks pick it
// up, or the setting is a lie for the Operations Center. The task tier is NOT
// the chat default: chat runs on the fast tier, a task on the strong one.
describe("TaskCreateModal — default model pair", () => {
  it("launches with the compiled-in pair before any client config lands", async () => {
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({
      model: DEFAULT_MODEL,
      fallback_model: DEFAULT_TASK_FALLBACK_MODEL,
    });
  });

  // The modal mounts with the page, before /api/client-config resolves. The
  // pristine create form must adopt the live pair when it lands — otherwise
  // the first task of the session ships the compiled-in slugs and the admin's
  // setting is a lie for the Operations Center.
  it("adopts the live pair when client config lands after mount", async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        models: { task_model: "acme/frontier-1", task_fallback_model: "acme/cheap-1" },
      }),
    });
    vi.stubGlobal("fetch", fetchMock);
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    // The admin's default replaces the compiled-in pre-fill without a reopen.
    await waitFor(() =>
      expect((screen.getByLabelText("Primary") as HTMLInputElement).value).toBe("acme/frontier-1"),
    );
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({
      model: "acme/frontier-1",
      fallback_model: "acme/cheap-1",
    });
  });

  // The module cache can hold an OLDER admin slug from a previous mount; the
  // mount-time refresh must still move a pristine form to the newer one.
  it("refreshes a pristine form from a stale cached admin default", async () => {
    setModelTiers({ task_model: "acme/old-default", task_fallback_model: "acme/old-cheap" });
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        models: { task_model: "acme/new-default", task_fallback_model: "acme/new-cheap" },
      }),
    });
    vi.stubGlobal("fetch", fetchMock);
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    expect((screen.getByLabelText("Primary") as HTMLInputElement).value).toBe("acme/old-default");
    await waitFor(() =>
      expect((screen.getByLabelText("Primary") as HTMLInputElement).value).toBe("acme/new-default"),
    );
    expect((screen.getByLabelText("Fallback") as HTMLInputElement).value).toBe("acme/new-cheap");
  });

  it("does not overwrite a model the user already picked when config lands", async () => {
    let resolveConfig: (v: unknown) => void = () => {};
    const fetchMock = vi.fn().mockReturnValue(
      new Promise((resolve) => {
        resolveConfig = resolve;
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    fireEvent.change(screen.getByLabelText("Primary"), { target: { value: "user/pick-1" } });
    resolveConfig({
      ok: true,
      json: async () => ({
        models: { task_model: "acme/frontier-1", task_fallback_model: "acme/cheap-1" },
      }),
    });
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    // The untouched fallback still adopts the live value; the user's primary stays.
    await waitFor(() =>
      expect((screen.getByLabelText("Fallback") as HTMLInputElement).value).toBe("acme/cheap-1"),
    );
    expect((screen.getByLabelText("Primary") as HTMLInputElement).value).toBe("user/pick-1");
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({
      model: "user/pick-1",
      fallback_model: "acme/cheap-1",
    });
  });

  it("pre-fills the admin's task model and the operator's task fallback", async () => {
    setModelTiers({ task_model: "acme/frontier-1", task_fallback_model: "acme/cheap-1" });
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({
      model: "acme/frontier-1",
      fallback_model: "acme/cheap-1",
    });
  });

  // With no task-model override the server sends task_model = the default
  // frontier tier; an older server sends none, and the form still follows the
  // default frontier tier.
  it("follows the default frontier tier when task_model is unset", async () => {
    setModelTiers({ default_model: "acme/frontier-pro", advanced_model: "acme/fallback" });
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({ model: "acme/frontier-pro" });
  });
});

describe("TaskCreateModal — launch gating", () => {
  it("disables Launch with a visible reason only while the prompt is empty", () => {
    renderModal();
    const launch = screen.getByRole("button", { name: "Run task now" });
    expect(launch).toBeDisabled();
    expect(screen.getByText("Add a prompt to launch")).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    expect(launch).toBeEnabled();
    expect(screen.queryByText("Add a prompt to launch")).not.toBeInTheDocument();
  });
});

describe("TaskCreateModal — schedule modes", () => {
  it("defaults to Run now and swaps fields per mode (only one mode's fields exist)", () => {
    renderModal();
    expect(screen.getByRole("radio", { name: "Run now" })).toHaveAttribute("aria-checked", "true");
    expect(screen.getByText("Runs immediately after launch.")).toBeInTheDocument();
    expect(screen.queryByLabelText("Cron expression")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Schedule date")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    expect(screen.getByRole("combobox", { name: "Repeat" })).toBeInTheDocument();
    expect(screen.queryByLabelText("Cron expression")).not.toBeInTheDocument();
    expect(screen.getByText(/Next run/)).toBeInTheDocument();
    expect(screen.queryByText("Weekdays 9am")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: "Advanced cron" }));
    expect(screen.getByText("Weekdays 9am")).toBeInTheDocument();
    expect(screen.queryByLabelText("Schedule date")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("radio", { name: "Run once" }));
    expect(screen.getByLabelText("Schedule date")).toBeInTheDocument();
    expect(screen.queryByLabelText("Cron expression")).not.toBeInTheDocument();
  });

  it("validates cron on blur with the specific field-count copy and counts it in the footer", () => {
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.click(screen.getByRole("tab", { name: "Advanced cron" }));
    const cron = screen.getByLabelText("Cron expression");
    fireEvent.change(cron, { target: { value: "0 9 * *" } });
    fireEvent.blur(cron);
    expect(
      screen.getByText("A cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has 4."),
    ).toBeInTheDocument();
    expect(screen.getByText("Fix 1 field above")).toBeInTheDocument();
    // Launch stays ENABLED with field errors — only an empty prompt disables it.
    expect(screen.getByRole("button", { name: "Start schedule" })).toBeEnabled();

    // A preset fixes the field and clears the error + echo returns.
    fireEvent.click(screen.getByText("Weekdays 9am"));
    expect(screen.queryByText(/A cron expression has 5 fields/)).not.toBeInTheDocument();
    expect(screen.getByText(/At 09:00, Monday through Friday/)).toBeInTheDocument();
  });

  // QA #2102 follow-up: a sixth (seconds) field passed the form, and its echo
  // read "Schedule ready" ("At 00:00, on the 9th of the month"), until the
  // server refused the task. Now it reads as refused before anything is sent.
  it("refuses a seconds field the server would refuse, and never calls it ready", () => {
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.click(screen.getByRole("tab", { name: "Advanced cron" }));
    const cron = screen.getByLabelText("Cron expression");
    fireEvent.change(cron, { target: { value: "0 0 9 * * *" } });
    expect(screen.queryByText("Schedule ready")).not.toBeInTheDocument();
    expect(screen.queryByText(/on the 9th of the month/)).not.toBeInTheDocument();
    fireEvent.blur(cron);
    expect(screen.getByTestId("error-recurrence")).toHaveTextContent(
      "A cron expression has 5 fields (minute, hour, day of month, month, day of week); this one has 6.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Start schedule" }));
    expect(createTask).not.toHaveBeenCalled();
  });

  // An accepted schedule the echo cannot put into words (a descriptor, an
  // @every, a CRON_TZ= prefix) reads as ready, not as no schedule chosen.
  it.each(["@daily", "@every 30m", "CRON_TZ=America/New_York 0 9 * * 1-5"])(
    "calls %s ready, without words for it",
    (value) => {
      renderModal();
      fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
      fireEvent.click(screen.getByRole("tab", { name: "Advanced cron" }));
      const cron = screen.getByLabelText("Cron expression");
      fireEvent.change(cron, { target: { value } });
      fireEvent.blur(cron);
      expect(document.getElementById("recurrence-echo")).toHaveTextContent(/^Schedule ready$/);
      expect(screen.queryByText("Choose a schedule above or enter an advanced cron expression.")).not.toBeInTheDocument();
      expect(screen.queryByTestId("error-recurrence")).not.toBeInTheDocument();
    },
  );

  // The prefix's zone, not the picker's, is the one the schedule runs in:
  // the hint under the picker says so, and a zone the server does not know
  // is the prefix's to fix, not the picker's.
  it("names the zone a CRON_TZ= prefix runs the schedule in, instead of the picker's", () => {
    const picked = browserTimeZone() === "Asia/Tokyo" ? "Europe/Madrid" : "Asia/Tokyo";
    renderModal();
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.click(screen.getByRole("tab", { name: "Advanced cron" }));
    fireEvent.change(screen.getByLabelText("Repeat time zone"), { target: { value: picked } });
    const cron = screen.getByLabelText("Cron expression");
    fireEvent.change(cron, { target: { value: "CRON_TZ=America/New_York 0 9 * * 1-5" } });
    const hint = screen.getByTestId("repeat-timezone-hint");
    expect(hint).toHaveTextContent(
      "This schedule runs in America/New_York, the time zone its CRON_TZ= prefix names, not in the one picked above.",
    );
    expect(hint).not.toHaveTextContent(picked);
    expect(screen.getByLabelText("Repeat time zone")).toHaveAccessibleDescription(hint.textContent ?? "");

    fireEvent.change(cron, { target: { value: "CRON_TZ=Mars/Olympus 0 9 * * 1-5" } });
    fireEvent.blur(cron);
    expect(screen.getByTestId("error-recurrence")).toHaveTextContent(
      "“Mars/Olympus”, the time zone the CRON_TZ= prefix names, isn't one the server recognizes.",
    );
    expect(screen.getByTestId("error-recurrence")).not.toHaveTextContent(/pick one from the list/);
    // A prefix with an unknown zone runs nowhere: the hint is the picker's again.
    expect(screen.getByTestId("repeat-timezone-hint")).toHaveTextContent(`Times above are in ${picked}`);
  });

  it("builds a multi-day weekly cron schedule without requiring cron knowledge", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.change(screen.getByRole("combobox", { name: "Repeat" }), { target: { value: "weekly" } });
    const monday = screen.getByRole("button", { name: "Mon" });
    expect(monday).toHaveAttribute("aria-pressed", "true");
    // The only day on stays on, says why, and stays reachable.
    expect(monday).toHaveAttribute("aria-disabled", "true");
    expect(monday).toHaveAccessibleDescription("Monday. At least one day is needed.");
    expect(monday).toBeEnabled();
    fireEvent.click(monday);
    expect(monday).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(screen.getByRole("button", { name: "Wed" }));
    expect(screen.getByRole("button", { name: "Wed" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(monday).not.toHaveAttribute("aria-disabled");
    expect(monday).toHaveAccessibleDescription("Monday");
    fireEvent.change(screen.getByLabelText("At"), { target: { value: "13:30" } });
    fireEvent.click(screen.getByRole("button", { name: "Start schedule" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({ recurrence: "30 13 * * 1,3" });
  });

  // WCAG 2.5.3: a control's name holds the words shown on or beside it, so
  // speech input reaches it ("Mon", "At", "Ends on"), and the day buttons'
  // full names are their descriptions.
  it("names each repeat control by the words shown on or beside it", () => {
    renderModal();
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.change(screen.getByRole("combobox", { name: "Repeat" }), { target: { value: "weekly" } });
    const days = screen.getByRole("group", { name: "On days" });
    const buttons = within(days).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual(["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"]);
    for (const button of buttons) expect(button).toHaveAccessibleName(button.textContent ?? "");
    expect(within(days).getByRole("button", { name: "Tue" })).toHaveAccessibleDescription("Tuesday");
    // getByLabelText also matches by the <label> around a field, so the
    // names themselves are checked.
    expect(screen.getByLabelText("At")).toHaveAccessibleName("At");
    expect(screen.getByLabelText("At")).toHaveAttribute("type", "time");
    fireEvent.change(screen.getByRole("combobox", { name: "End repeat" }), { target: { value: "date" } });
    expect(screen.getByLabelText("Ends on")).toHaveAccessibleName("Ends on");
    expect(screen.getByLabelText("Ends on")).toHaveAttribute("type", "date");
  });

  it("sends the author's own time zone with a repeat and names it in the echo", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    const zone = browserTimeZone();
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    expect(screen.getByLabelText("Repeat time zone")).toHaveValue(zone);
    // The echo names the real zone instead of an ambiguous "local time".
    expect(screen.queryByText(/local time/)).not.toBeInTheDocument();
    expect(document.getElementById("recurrence-echo")).toHaveTextContent(`· ${zone}`);
    expect(screen.queryByTestId("repeat-timezone-hint")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Start schedule" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({ recurrence: "0 9 * * 1-5", timezone: zone });
  });

  // The arrow keys check a mode through its click, so Repeat starts with the
  // same schedule a pointer gets (they once set the mode alone, and a
  // keyboard Repeat had no schedule to launch).
  it("Repeat reached with the arrow keys starts with a schedule, as a click does", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    const now = screen.getByRole("radio", { name: "Run now" });
    now.focus();
    fireEvent.keyDown(now, { key: "End" });
    const repeat = screen.getByRole("radio", { name: "Repeat" });
    expect(document.activeElement).toBe(repeat);
    expect(repeat).toHaveAttribute("aria-checked", "true");
    fireEvent.click(screen.getByRole("button", { name: "Start schedule" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({ recurrence: "0 9 * * 1-5" });
  });

  it("an edited task keeps its stored zone and flags a zone other than the viewer's", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    const other = browserTimeZone() === "Asia/Tokyo" ? "America/New_York" : "Asia/Tokyo";
    renderModal({
      editTask: { ...baseEdit, recurrence: "0 8 * * 1-5", timezone: other },
      onUpdated: vi.fn(),
    });
    expect(screen.getByLabelText("Repeat time zone")).toHaveValue(other);
    expect(screen.getByTestId("repeat-timezone-hint")).toHaveTextContent(`Times above are in ${other}`);

    // Switching to UTC is an edit the PUT carries.
    fireEvent.change(screen.getByLabelText("Repeat time zone"), { target: { value: "UTC" } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    fireEvent.click(await screen.findByTestId("edit-scope-definition"));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    expect(updateTask.mock.calls[0][1]).toMatchObject({ recurrence: "0 8 * * 1-5", timezone: "UTC" });
  });

  it("a repeat end date is the end of that day in the repeat's zone, and reads back there", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    renderModal({
      editTask: {
        ...baseEdit,
        recurrence: "0 8 * * *",
        timezone: "Asia/Tokyo",
        // 23:59:59 on Jul 31 in Tokyo.
        recurrence_until: "2026-07-31T14:59:59Z",
      },
      onUpdated: vi.fn(),
    });
    expect(screen.getByLabelText("Ends on")).toHaveValue("2026-07-31");
    fireEvent.change(screen.getByLabelText("Ends on"), { target: { value: "2026-08-15" } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    fireEvent.click(await screen.findByTestId("edit-scope-definition"));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    expect(updateTask.mock.calls[0][1]).toMatchObject({
      timezone: "Asia/Tokyo",
      recurrence_until: "2026-08-15T14:59:59.000Z",
    });
  });

  it("hydrates the friendly controls from a supported multi-day cron expression", () => {
    renderModal();
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.click(screen.getByRole("tab", { name: "Advanced cron" }));
    fireEvent.change(screen.getByLabelText("Cron expression"), {
      target: { value: "0 9 * * 1,4" },
    });
    fireEvent.click(screen.getByRole("tab", { name: "Simple schedule" }));

    expect(screen.getByRole("combobox", { name: "Repeat" })).toHaveValue("weekly");
    expect(screen.getByLabelText("At")).toHaveValue("09:00");
    expect(screen.getByRole("button", { name: "Mon" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(screen.getByRole("button", { name: "Thu" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(screen.getByRole("button", { name: "Wed" })).toHaveAttribute(
      "aria-pressed",
      "false",
    );
  });

  it("requires a date in Run once mode at submit and focuses it", async () => {
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("radio", { name: "Run once" }));
    fireEvent.click(screen.getByRole("button", { name: "Schedule task" }));
    expect(await screen.findByText("Pick a date and time.")).toBeInTheDocument();
    expect(createTask).not.toHaveBeenCalled();
  });
});

describe("TaskCreateModal — remembered recipients", () => {
  const HISTORY = [
    { email: "jeanne@elcanotek.com", task_count: 32, last_used: "2026-10-21T09:00:00Z" },
    { email: "connor@elcanotek.com", task_count: 18, last_used: "2026-10-21T09:00:00Z" },
    { email: "jane.blumin@weather.com", task_count: 3, last_used: "2026-10-21T06:00:00Z" },
  ];

  const suggestionOptions = () => within(screen.getByTestId("email-suggestions")).getAllByRole("option");

  async function openSuggestions() {
    recipientHistory.mockReset();
    recipientHistory.mockResolvedValue(HISTORY);
    const utils = renderModal();
    await waitFor(() => expect(recipientHistory).toHaveBeenCalled());
    const input = screen.getByLabelText(/Email results/);
    fireEvent.focus(input);
    await screen.findByTestId("email-suggestions");
    return { ...utils, input };
  }

  it("offers recipients other tasks use, most used first, and adds one on click", async () => {
    const { input } = await openSuggestions();
    const options = suggestionOptions();
    expect(options.map((o) => o.textContent)).toEqual([
      "jeanne@elcanotek.com32 tasks",
      "connor@elcanotek.com18 tasks",
      "jane.blumin@weather.com3 tasks",
    ]);
    expect(input).toHaveAttribute("aria-expanded", "true");
    expect(input).toHaveAttribute("autocomplete", "off");

    fireEvent.mouseDown(options[2]);
    fireEvent.click(options[2]);
    expect(screen.getByText("jane.blumin@weather.com", { selector: ".task-chip" })).toBeInTheDocument();
    // An added address leaves the list.
    expect(suggestionOptions()).toHaveLength(2);
  });

  it("filters as you type and picks with the arrow keys and Enter", async () => {
    const { input } = await openSuggestions();
    fireEvent.change(input, { target: { value: "con" } });
    expect(suggestionOptions().map((o) => o.textContent)).toEqual(["connor@elcanotek.com18 tasks"]);
    fireEvent.keyDown(input, { key: "ArrowDown" });
    expect(input).toHaveAttribute("aria-activedescendant", "email-suggestion-0");
    fireEvent.keyDown(input, { key: "Enter" });
    expect(screen.getByText("connor@elcanotek.com", { selector: ".task-chip" })).toBeInTheDocument();
    expect(input).toHaveValue("");
  });

  it("closes the list on Escape without closing the form, and the next Escape closes it", async () => {
    const { input, onClose } = await openSuggestions();
    fireEvent.keyDown(input, { key: "Escape" });
    expect(screen.queryByTestId("email-suggestions")).not.toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.keyDown(input, { key: "Escape" });
    expect(onClose).toHaveBeenCalled();
  });

  it("still takes a typed address when the history cannot load", async () => {
    recipientHistory.mockReset();
    recipientHistory.mockRejectedValue(new Error("offline"));
    renderModal();
    await waitFor(() => expect(recipientHistory).toHaveBeenCalled());
    const input = screen.getByLabelText(/Email results/);
    fireEvent.focus(input);
    expect(screen.queryByTestId("email-suggestions")).not.toBeInTheDocument();
    fireEvent.change(input, { target: { value: "new@client.com" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(screen.getByText("new@client.com")).toBeInTheDocument();
  });
});

describe("TaskCreateModal — email chip field", () => {
  it("adds valid emails as chips on Enter and names why an address is invalid", () => {
    renderModal();
    const input = screen.getByLabelText(/Email results/);
    fireEvent.change(input, { target: { value: "traders@elcanotek" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(
      screen.getByText('Not a valid email: "traders@elcanotek" — missing domain.'),
    ).toBeInTheDocument();

    fireEvent.change(input, { target: { value: "sam@elcanotek.com" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(screen.queryByText(/Not a valid email/)).not.toBeInTheDocument();
    expect(screen.getByText("sam@elcanotek.com")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Remove sam@elcanotek.com" }));
    expect(screen.queryByText("sam@elcanotek.com")).not.toBeInTheDocument();
  });

  // Submitting while an address is still typed in the field (no Enter, no
  // blur — e.g. the form submitted from the keyboard) must send it: submit
  // uses the list commit() returns, not the pre-commit state (#2034).
  it("includes a typed but uncommitted address when the form is submitted", async () => {
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    const input = screen.getByLabelText(/Email results/);
    fireEvent.change(input, { target: { value: "first@elcanotek.com" } });
    fireEvent.keyDown(input, { key: "Enter" });
    fireEvent.change(input, { target: { value: "Late@Elcanotek.com" } });
    fireEvent.submit(input.closest("form") as HTMLFormElement);
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    const prompt = String(createTask.mock.calls[0][0].prompt);
    expect(prompt).toContain("first@elcanotek.com");
    expect(prompt).toContain("late@elcanotek.com");
  });

  it("does not submit while the typed address is invalid, and keeps focus on it", async () => {
    createTask.mockResolvedValue({ id: "t1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    const input = screen.getByLabelText(/Email results/);
    fireEvent.change(input, { target: { value: "nope@" } });
    fireEvent.submit(input.closest("form") as HTMLFormElement);
    expect(await screen.findByTestId("error-email")).toBeInTheDocument();
    expect(input).toHaveFocus();
    expect(createTask).not.toHaveBeenCalled();
  });
});

describe("TaskCreateModal — dirty-close guard", () => {
  it("closes a clean form instantly, guards a dirty one, and resets on Discard", () => {
    const { onClose, rerender } = renderModal();
    // Clean: Cancel closes with no guard.
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("Discard this task?")).not.toBeInTheDocument();

    // Dirty: the guard names what would be lost; Keep editing stays open.
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByText("Discard this task?")).toBeInTheDocument();
    expect(screen.getByText(/the prompt will be lost if you close/)).toBeInTheDocument();
    expect(onClose).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Keep editing" }));
    expect(screen.queryByText("Discard this task?")).not.toBeInTheDocument();

    // Discard closes AND resets — reopening shows a fresh form.
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Discard" }));
    expect(onClose).toHaveBeenCalledTimes(2);
    rerender(
      <TaskCreateModal open={false} servers={SERVERS} onClose={onClose} onCreated={() => {}} />,
    );
    rerender(<TaskCreateModal open servers={SERVERS} onClose={onClose} onCreated={() => {}} />);
    expect((screen.getByLabelText("Prompt") as HTMLTextAreaElement).value).toBe("");
  });

  it("Escape runs the same guard", () => {
    const { onClose } = renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.getByText("Discard this task?")).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });
});

// QA #2102 follow-up: the guard glued what would be lost with ", " and a
// translated ", and", so two things read "the prompt, and the advanced
// settings" in English; each language writes its own list now.
describe("TaskCreateModal — what the dirty-close guard names, in each language", () => {
  for (const [lang, lost] of [
    ["en", "You have unsaved changes — the prompt and the advanced settings will be lost if you close."],
    ["es", "Tienes cambios sin guardar: perderás la instrucción y la configuración avanzada si cierras."],
    ["pt", "Você tem alterações não salvas: perderá a instrução e as configurações avançadas se fechar."],
  ] as const) {
    it(lang, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      try {
        const { TaskCreateModal: Localized } = await import("./TaskCreateModal");
        const { translate } = await import("@/app/lib/i18n");
        taskTemplates.mockResolvedValue([]);
        render(<Localized open servers={SERVERS} onClose={vi.fn()} onCreated={vi.fn()} />);
        fireEvent.change(screen.getByLabelText(translate(lang, "Prompt")), { target: { value: "Do the thing" } });
        fireEvent.click(screen.getByRole("button", { name: new RegExp(translate(lang, "Advanced")) }));
        fireEvent.change(screen.getByLabelText(translate(lang, "Thinking budget")), { target: { value: "8192" } });
        fireEvent.click(screen.getByRole("button", { name: translate(lang, "Cancel") }));
        expect(screen.getByText(lost)).toBeInTheDocument();
      } finally {
        window.history.replaceState(null, "", "/");
        vi.resetModules();
      }
    });
  }
});

describe("TaskCreateModal — create path", () => {
  it("starts operator-default connectors on and submits the visible selection", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal({ servers: DEFAULT_ON_SERVERS });

    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    expect(screen.getByTestId("mcp-toggle-email")).toBeChecked();
    expect(screen.getByTestId("mcp-toggle-xandr")).not.toBeChecked();

    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Read the inbox" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0].mcp_selection).toEqual([{ server: "email" }]);
  });

  it("adopts operator defaults that arrive after the modal mounts", () => {
    const { rerender, onClose, onCreated } = renderModal({ servers: [] });
    rerender(
      <TaskCreateModal
        open
        servers={DEFAULT_ON_SERVERS}
        onClose={onClose}
        onCreated={onCreated}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    expect(screen.getByTestId("mcp-toggle-email")).toBeChecked();
  });

  it("lets the operator replace a default-on connector with an explicit selection", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal({ servers: DEFAULT_ON_SERVERS });

    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    fireEvent.click(screen.getByTestId("mcp-toggle-email"));
    fireEvent.click(screen.getByTestId("mcp-toggle-xandr"));
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Run Xandr only" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0].mcp_selection).toEqual([{ server: "xandr" }]);
  });

  it("shows always-on status but persists only optional additions", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal({ servers: ALWAYS_ON_SERVERS });

    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    expect(screen.getByTestId("mcp-always-on-email")).toBeChecked();
    expect(screen.getByTestId("mcp-always-on-email")).toBeDisabled();
    fireEvent.click(screen.getByTestId("mcp-toggle-xandr"));
    expect(screen.getByTestId("mcp-always-on-email")).toBeChecked();

    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Read email and Xandr" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0].mcp_selection).toEqual([{ server: "xandr" }]);
  });

  it("surfaces an unavailable always-on connector in the picker and summary", () => {
    renderModal({
      servers: [{ name: "email", always_on: true, enabled: false, description: "Inbound reports" }],
    });
    expect(screen.getByText("1 unavailable")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    expect(screen.getByTestId("mcp-always-on-email")).not.toBeChecked();
    expect(screen.getByTestId("mcp-always-on-status-email")).toHaveTextContent("Unavailable");
  });

  it("submits the typed prompt with mode-scoped schedule fields and resets after success", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    const { onClose, onCreated } = renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.click(screen.getByRole("button", { name: "Start schedule" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    const body = createTask.mock.calls[0][0] as Record<string, unknown>;
    expect(body.prompt).toBe("Do the thing");
    expect(body.recurrence).toBe("0 9 * * 1-5");
    expect(body.scheduled_for).toBeUndefined();
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    expect(onCreated).toHaveBeenCalled();
  });

  it("surfaces the server's reason when the cost estimate is rejected", async () => {
    estimateTask.mockRejectedValue(new Error("prompt cannot exceed 250000 bytes"));
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "A very big protocol" } });
    fireEvent.click(screen.getByRole("button", { name: "Estimate cost" }));

    expect(
      await screen.findByText("Estimate failed: prompt cannot exceed 250000 bytes"),
    ).toBeInTheDocument();
  });

  it("updates the Tools & files summary as servers are enabled", () => {
    renderModal();
    expect(screen.getByText("Sandbox only — no tools")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    fireEvent.click(screen.getByTestId("mcp-toggle-xandr"));
    expect(screen.getByText("1 selected")).toBeInTheDocument();
  });
});

// ── edit mode ─────────────────────────────────────────────────────────────────

const EDIT_ID = "aaaabbbb-cccc-dddd-eeee-ffff00001111";
const baseEdit: Task = {
  id: EDIT_ID,
  prompt: "Weekly latency report",
  description: "sums p95s",
  tags: ["reports"],
  status: "scheduled",
  model: "z-ai/glm-5.2",
};

describe("TaskCreateModal — edit mode recipients", () => {
  // The regression: recipients are stored inside the prompt as a CRITICAL
  // ACTION block, and the form used to open with an empty recipient list. So
  // the routine the user guides recommend — fix the library prompt, re-select
  // it on the task, save — replaced the whole prompt, block included, and the
  // task went on running and emailing its report to nobody.
  const withRecipients: Task = {
    ...baseEdit,
    prompt: buildPromptWithRecipients("Weekly latency report", ["ops@example.com"]),
  };

  it("shows the author's prompt without the machinery, and the recipients as chips", () => {
    renderModal({ editTask: withRecipients, onUpdated: vi.fn() });

    const promptBox = screen.getByLabelText("Prompt") as HTMLTextAreaElement;
    expect(promptBox.value).toBe("Weekly latency report");
    expect(promptBox.value).not.toContain("CRITICAL ACTION");
    expect(screen.getByText("ops@example.com")).toBeInTheDocument();
  });

  it("keeps the recipients when the prompt is replaced wholesale", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    renderModal({ editTask: withRecipients, onUpdated: vi.fn() });

    // What inserting a library prompt does: setPrompt over the whole textarea.
    fireEvent.change(screen.getByLabelText("Prompt"), {
      target: { value: "The corrected library prompt" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(updateTask).toHaveBeenCalled());
    const saved = updateTask.mock.calls[0][1] as { prompt: string };
    expect(saved.prompt).toContain("The corrected library prompt");
    expect(saved.prompt).toContain("    - ops@example.com");
    expect(saved.prompt).not.toContain("Weekly latency report");
  });

  it("does not re-append the block on an edit that changes nothing else", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    renderModal({ editTask: withRecipients, onUpdated: vi.fn() });

    fireEvent.change(screen.getByLabelText("Title"), { target: { value: "Renamed" } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(updateTask).toHaveBeenCalled());
    const saved = updateTask.mock.calls[0][1] as { prompt: string };
    expect(saved.prompt).toBe(withRecipients.prompt);
  });
});

describe("TaskCreateModal — edit mode", () => {
  it("keeps a task's saved connector selection instead of applying new defaults", () => {
    renderModal({
      servers: DEFAULT_ON_SERVERS,
      editTask: { ...baseEdit, mcp_selection: [] },
      onUpdated: vi.fn(),
    });

    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    expect(screen.getByTestId("mcp-toggle-email")).not.toBeChecked();
  });

  it("prefills the form from the task and saves a non-recurring edit via PUT", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    const onUpdated = vi.fn();
    renderModal({ editTask: baseEdit, onUpdated });

    const promptBox = screen.getByLabelText("Prompt") as HTMLTextAreaElement;
    expect(promptBox.value).toBe("Weekly latency report");
    expect(screen.getByRole("heading", { name: "Edit Task" })).toBeTruthy();

    fireEvent.change(promptBox, { target: { value: "Weekly latency report v2" } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    const [id, body] = updateTask.mock.calls[0];
    expect(id).toBe(EDIT_ID);
    expect(body.prompt).toBe("Weekly latency report v2");
    // cleared-able collections are always present on an edit (empty = clear)
    expect(Array.isArray(body.mcp_selection)).toBe(true);
    expect(body.tags).toEqual(["reports"]);
    expect(onUpdated).toHaveBeenCalled();
    expect(rerunTask).not.toHaveBeenCalled();
  });

  it("echoes a gate's exit_code_is on edit even though the form has no field for it", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    renderModal({
      editTask: {
        ...baseEdit,
        run_if: { command: "test -f /tmp/ready", exit_code_is: 2, timeout_seconds: 30 },
      },
      onUpdated: vi.fn(),
    });

    fireEvent.change(screen.getByLabelText("Prompt"), {
      target: { value: "Weekly latency report v2" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    const [, body] = updateTask.mock.calls[0];
    // A lossy echo (dropping exit_code_is) reads server-side as an attempt to
    // CHANGE the run_if gate and 403s non-admin edits of unrelated fields.
    expect(body.run_if).toEqual({
      command: "test -f /tmp/ready",
      exit_code_is: 2,
      on_error: "run",
      timeout_seconds: 30,
    });
  });

  it("echoes SLA multipliers on edit even though the form has no fields for them", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    renderModal({
      editTask: {
        ...baseEdit,
        expected_duration_minutes: 30,
        sla_warn_multiplier: 1.2,
        sla_fail_multiplier: 3,
      },
      onUpdated: vi.fn(),
    });

    fireEvent.change(screen.getByLabelText("Prompt"), {
      target: { value: "Weekly latency report v2" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    const [, body] = updateTask.mock.calls[0];
    // PUT is full-replace server-side: a lossy echo would silently reset
    // API-set thresholds to the defaults.
    expect(body.expected_duration_minutes).toBe(30);
    expect(body.sla_warn_multiplier).toBe(1.2);
    expect(body.sla_fail_multiplier).toBe(3);
  });

  it("saves an unchanged edit form without sending priority or max_total_tokens so the server preserves them", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    renderModal({
      editTask: {
        ...baseEdit,
        priority: 75,
        max_total_tokens: 500_000,
      },
      onUpdated: vi.fn(),
    });

    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    const [, body] = updateTask.mock.calls[0];
    // Both fields are omitted by the browser form so UpdateTask / UpdateEditableTask
    // preserve the stored values server-side without re-submitting admin-only ceilings.
    expect(body).not.toHaveProperty("priority");
    expect(body).not.toHaveProperty("max_total_tokens");
  });

  it("asks all-future-runs vs run-once for a recurring task; PUT for the definition", async () => {
    updateTask.mockResolvedValue({ id: EDIT_ID });
    renderModal({
      editTask: { ...baseEdit, recurrence: "0 9 * * 1" },
      onUpdated: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    // no network call yet — the scope chooser interposes
    expect(updateTask).not.toHaveBeenCalled();
    const chooser = await screen.findByTestId("edit-scope-chooser");
    expect(chooser).toHaveTextContent(/every\s+future run/i);
    fireEvent.click(screen.getByTestId("edit-scope-definition"));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    expect(updateTask.mock.calls[0][1].recurrence).toBe("0 9 * * 1");
    expect(rerunTask).not.toHaveBeenCalled();
  });

  // QA #2102 follow-up: the assistant schedules tasks as "0 9 * * MON-FRI"
  // (its tool's own example), and the server keeps @daily, @every and a
  // CRON_TZ= prefix as sent. The form refused each as "invalid characters",
  // so such a task could not be saved from the form at all, not even to
  // change its prompt.
  it.each(["0 9 * * MON-FRI", "@daily", "@every 30m", "CRON_TZ=America/New_York 0 9 * * 1-5"])(
    "saves an edit to a task the server scheduled as %s",
    async (recurrence) => {
      updateTask.mockResolvedValue({ id: EDIT_ID });
      renderModal({ editTask: { ...baseEdit, recurrence }, onUpdated: vi.fn() });
      fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Weekly latency report v2" } });
      fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
      fireEvent.click(await screen.findByTestId("edit-scope-definition"));
      await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
      expect(updateTask.mock.calls[0][1].recurrence).toBe(recurrence);
      expect(screen.queryByTestId("error-recurrence")).not.toBeInTheDocument();
    },
  );

  it("run-once on a recurring task resubmits with overrides and leaves the definition alone", async () => {
    rerunTask.mockResolvedValue({ id: "99990000-9999-0000-9999-000000000000" });
    renderModal({
      editTask: { ...baseEdit, recurrence: "0 9 * * 1" },
      onUpdated: vi.fn(),
    });
    const promptBox = screen.getByLabelText("Prompt");
    fireEvent.change(promptBox, { target: { value: "One-off variant" } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    fireEvent.click(await screen.findByTestId("edit-scope-once"));
    await waitFor(() => expect(rerunTask).toHaveBeenCalledTimes(1));
    const [id, overrides] = rerunTask.mock.calls[0];
    expect(id).toBe(EDIT_ID);
    expect(overrides.prompt).toBe("One-off variant");
    expect(updateTask).not.toHaveBeenCalled();
  });

  it("a terminal task resubmits directly (with the resubmit notice, no chooser)", async () => {
    rerunTask.mockResolvedValue({ id: "99990000-9999-0000-9999-000000000000" });
    renderModal({
      editTask: { ...baseEdit, status: "success", recurrence: "" },
      onUpdated: vi.fn(),
    });
    expect(screen.getByText(/already ran — saving resubmits/i)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    await waitFor(() => expect(rerunTask).toHaveBeenCalledTimes(1));
    expect(updateTask).not.toHaveBeenCalled();
    expect(screen.queryByTestId("edit-scope-chooser")).toBeNull();
  });

  it("resubmits a terminal task with the connector selection shown in the editor", async () => {
    rerunTask.mockResolvedValue({ id: "99990000-9999-0000-9999-000000000000" });
    renderModal({
      servers: DEFAULT_ON_SERVERS,
      editTask: { ...baseEdit, status: "success", mcp_selection: [] },
      onUpdated: vi.fn(),
    });

    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    fireEvent.click(screen.getByTestId("mcp-toggle-email"));
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(rerunTask).toHaveBeenCalledTimes(1));
    expect(rerunTask.mock.calls[0][1].mcp_selection).toEqual([{ server: "email" }]);
  });

  it("resubmits with uploaded replacement attachments and the thinking budget", async () => {
    rerunTask.mockResolvedValue({ id: "99990000-9999-0000-9999-000000000000" });
    uploadFile.mockResolvedValue({ filename: "new-report.csv" });
    const { container } = renderModal({
      editTask: { ...baseEdit, status: "success", files: ["old-report.csv"], thinking_budget_tokens: 4096 },
      onUpdated: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    expect(screen.getByText(/Attach new files to replace it/)).toBeInTheDocument();
    const file = new File(["new report"], "report.csv", { type: "text/csv" });
    fireEvent.change(container.querySelector('input[type="file"]')!, { target: { files: [file] } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    await waitFor(() => expect(rerunTask).toHaveBeenCalledTimes(1));
    expect(uploadFile).toHaveBeenCalledWith(file);
    expect(rerunTask.mock.calls[0][1]).toMatchObject({
      files: ["new-report.csv"], thinking_budget_tokens: 4096,
    });
    expect(rerunTask.mock.calls[0][1]).not.toHaveProperty("thinking_budget");
  });

  it("closing an untouched edit form does not raise the discard guard", () => {
    const { onClose } = renderModal({ editTask: baseEdit, onUpdated: vi.fn() });
    fireEvent.click(screen.getByRole("button", { name: /^cancel$/i }));
    expect(screen.queryByText(/unsaved changes/i)).toBeNull();
    expect(onClose).toHaveBeenCalled();
  });

  it("sends a per-task cost ceiling and restores a stored one (#1533)", async () => {
    createTask.mockResolvedValue({ id: "t-cost" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Expensive scan" } });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    fireEvent.change(screen.getByLabelText("Max cost (credits)"), { target: { value: "12.50" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0]).toMatchObject({ max_cost_usd: 12.5 });
    // A blank field never sends the key: the task inherits the deployment ceiling.
    expect(createTask.mock.calls[0][0]).not.toHaveProperty("max_total_tokens");
  });

  it("rejects a zero cost ceiling inline (it would read as unlimited)", () => {
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    fireEvent.change(screen.getByLabelText("Max cost (credits)"), { target: { value: "0" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    expect(screen.getByTestId("error-max-cost-usd")).toHaveTextContent(/above 0/);
    expect(createTask).not.toHaveBeenCalled();
  });

  it("restores a stored per-task cost ceiling into the editor", () => {
    renderModal({ editTask: { ...baseEdit, max_cost_usd: 8 }, onUpdated: vi.fn() });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    expect(screen.getByLabelText("Max cost (credits)")).toHaveValue(8);
  });

  it("restores a stored thinking budget and guards unsaved changes to it", () => {
    const { onClose } = renderModal({
      editTask: { ...baseEdit, thinking_budget_tokens: 4096 }, onUpdated: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    expect(screen.getByLabelText("Thinking budget")).toHaveValue(4096);
    fireEvent.change(screen.getByLabelText("Thinking budget"), { target: { value: "8192" } });
    fireEvent.click(screen.getByRole("button", { name: /^cancel$/i }));
    expect(screen.getByText(/unsaved changes/i)).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("guards an edit whose only unsaved change is a new attachment", () => {
    const { container, onClose } = renderModal({ editTask: baseEdit, onUpdated: vi.fn() });
    fireEvent.click(screen.getByRole("button", { name: /Tools & files/ }));
    fireEvent.change(container.querySelector('input[type="file"]')!, {
      target: { files: [new File(["report"], "report.csv")] },
    });
    fireEvent.click(screen.getByRole("button", { name: /^cancel$/i }));
    expect(screen.getByText(/unsaved changes/i)).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("clears the source thinking override when a resubmission selects inherit", async () => {
    rerunTask.mockResolvedValue({ id: "99990000-9999-0000-9999-000000000000" });
    renderModal({
      editTask: { ...baseEdit, status: "success", thinking_budget_tokens: 4096 }, onUpdated: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    fireEvent.change(screen.getByLabelText("Thinking budget"), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    await waitFor(() => expect(rerunTask).toHaveBeenCalledTimes(1));
    expect(rerunTask.mock.calls[0][1].thinking_budget_tokens).toBe(-1);
    expect(rerunTask.mock.calls[0][1]).not.toHaveProperty("files");
  });
});

describe("TaskCreateModal — task templates", () => {
  const TEMPLATES: TaskTemplate[] = [
    {
      name: "Site Watch",
      description: "Drive a browser to a page on a schedule.",
      icon: "👁️",
      variables: ["url", "what"],
      task: {
        prompt: "Open {url}, extract {what}, compare to last run. Today is {date}.",
        model: "anthropic/claude-sonnet-4.5",
        allow_network: true,
        tags: ["monitoring"],
        expected_duration_minutes: 10,
      },
    },
    {
      name: "Plain Summary",
      description: "No custom variables.",
      variables: [],
      task: { prompt: "Summarize today's inbox. Today is {date}." },
    },
  ];
  const TODAY = new Date().toISOString().slice(0, 10);

  it("renders the template cards with name and description", async () => {
    renderModal({}, TEMPLATES);
    await screen.findByTestId("task-template-section");
    expect(screen.getByText("Site Watch")).toBeInTheDocument();
    expect(screen.getByText("Drive a browser to a page on a schedule.")).toBeInTheDocument();
    expect(screen.getByText("Plain Summary")).toBeInTheDocument();
  });

  it("opens the inline variable fill (no native prompt), humanizing the labels", async () => {
    const promptSpy = vi.spyOn(window, "prompt").mockImplementation(() => null);
    renderModal({}, TEMPLATES);
    await screen.findByTestId("task-template-section");
    fireEvent.click(screen.getByText("Site Watch"));

    expect(await screen.findByTestId("template-var-fill")).toBeInTheDocument();
    expect(screen.getByText("Fill in: Site Watch")).toBeInTheDocument();
    expect(screen.getByLabelText("Url")).toBeInTheDocument();
    expect(screen.getByLabelText("What")).toBeInTheDocument();
    // The card grid swaps out while the fill is open.
    expect(screen.queryByTestId("task-template-section")).not.toBeInTheDocument();
    expect(promptSpy).not.toHaveBeenCalled();
    promptSpy.mockRestore();
  });

  it("applies filled values, keeps blank placeholders visible, and seeds the form", async () => {
    renderModal({}, TEMPLATES);
    await screen.findByTestId("task-template-section");
    fireEvent.click(screen.getByText("Site Watch"));

    fireEvent.change(await screen.findByLabelText("Url"), {
      target: { value: "https://example.com" },
    });
    // "What" is deliberately left blank — its {what} placeholder must survive.
    fireEvent.keyDown(screen.getByLabelText("What"), { key: "Enter" });

    const promptBox = screen.getByLabelText("Prompt") as HTMLTextAreaElement;
    expect(promptBox.value).toContain("Open https://example.com");
    expect(promptBox.value).toContain("{what}");
    expect(promptBox.value).toContain(`Today is ${TODAY}.`);
    // Non-prompt fields seed too, and the cards return for further editing.
    expect((screen.getByLabelText("Tags") as HTMLInputElement).value).toBe("monitoring");
    expect(screen.getByTestId("task-template-section")).toBeInTheDocument();
  });

  it("Back returns to the cards without seeding the form", async () => {
    renderModal({}, TEMPLATES);
    await screen.findByTestId("task-template-section");
    fireEvent.click(screen.getByText("Site Watch"));
    fireEvent.click(await screen.findByTestId("template-var-back"));

    expect(screen.getByTestId("task-template-section")).toBeInTheDocument();
    expect((screen.getByLabelText("Prompt") as HTMLTextAreaElement).value).toBe("");
  });

  it("a template with no custom variables applies immediately", async () => {
    renderModal({}, TEMPLATES);
    await screen.findByTestId("task-template-section");
    fireEvent.click(screen.getByText("Plain Summary"));

    expect(screen.queryByTestId("template-var-fill")).not.toBeInTheDocument();
    const promptBox = screen.getByLabelText("Prompt") as HTMLTextAreaElement;
    expect(promptBox.value).toBe(`Summarize today's inbox. Today is ${TODAY}.`);
  });
});

// ── private emails ────────────────────────────────────────────────────────────

// A task set to send privately: every email its runs send stays out of the
// team Outbox. Off by default; the switch reaches the create payload.
describe("TaskCreateModal — private emails", () => {
  it("sends private_emails only when the switch is on", async () => {
    createTask.mockReset();
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Send the weekly digest" } });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    const toggle = screen.getByLabelText("Private emails");
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(toggle);
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect((createTask.mock.calls[0][0] as Record<string, unknown>).private_emails).toBe(true);
  });

  it("leaves private_emails out of a task created with the switch off", async () => {
    createTask.mockReset();
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Send the weekly digest" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect((createTask.mock.calls[0][0] as Record<string, unknown>).private_emails).toBeUndefined();
  });
});

// ── title ─────────────────────────────────────────────────────────────────────

describe("TaskCreateModal — title", () => {
  it("sends the trimmed title with the create payload", async () => {
    createTask.mockReset();
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Title"), {
      target: { value: "  Daily pacing summary  " },
    });
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    const body = createTask.mock.calls[0][0] as Record<string, unknown>;
    expect(body.title).toBe("Daily pacing summary");
  });

  it("omits title entirely when left blank, so the task stays untitled", async () => {
    createTask.mockReset();
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    const body = createTask.mock.calls[0][0] as Record<string, unknown>;
    expect(body.title).toBeUndefined();
  });

  it("rejects an over-long title in the form instead of round-tripping a 400", async () => {
    createTask.mockReset();
    renderModal();
    fireEvent.change(screen.getByLabelText("Title"), { target: { value: "a".repeat(121) } });
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));

    expect(await screen.findByTestId("error-title")).toBeInTheDocument();
    expect(createTask).not.toHaveBeenCalled();
  });

  it("prefills the title when editing a titled task", () => {
    renderModal({ editTask: { ...baseEdit, title: "Weekly latency" } });
    expect(screen.getByLabelText("Title")).toHaveValue("Weekly latency");
  });

  it("seeds the title from the template's name", async () => {
    renderModal({}, [
      {
        name: "Plain Summary",
        description: "No custom variables.",
        variables: [],
        task: { prompt: "Summarize today's inbox." },
      },
    ]);
    await screen.findByTestId("task-template-section");
    fireEvent.click(screen.getByText("Plain Summary"));
    expect(screen.getByLabelText("Title")).toHaveValue("Plain Summary");
  });
});

describe("TaskCreateModal — title from the prompt library", () => {
  const LIBRARY_ENTRY = {
    id: "git:Reklaim_Daily_DoD_Health_Scan.yaml",
    name: "Reklaim daily day-over-day campaign health scan",
    description: "The daily half of the DoD/WoW pair.",
    content: "name: Reklaim daily day-over-day campaign health scan\ngoal: produce the scan",
    source: "git",
    visibility: "workspace",
    read_only: true,
    path: "prompts/Reklaim_Daily_DoD_Health_Scan.yaml",
  };

  const openLibraryAndUse = async () => {
    fireEvent.click(screen.getByRole("button", { name: "Open prompt library" }));
    await screen.findByRole("button", { name: "Use prompt" });
    fireEvent.click(screen.getByRole("button", { name: "Use prompt" }));
  };

  it("names the task after the library entry it inserted", async () => {
    prompts.mockResolvedValue([LIBRARY_ENTRY]);
    renderModal();
    await openLibraryAndUse();

    await waitFor(() =>
      expect(screen.getByLabelText("Title")).toHaveValue(LIBRARY_ENTRY.name),
    );
    // The prompt still receives the entry's exact content.
    expect(screen.getByLabelText("Prompt")).toHaveValue(LIBRARY_ENTRY.content);
  });

  it("does not overwrite a title the operator already typed", async () => {
    prompts.mockResolvedValue([LIBRARY_ENTRY]);
    renderModal();
    fireEvent.change(screen.getByLabelText("Title"), { target: { value: "My own name" } });
    await openLibraryAndUse();

    await waitFor(() =>
      expect(screen.getByLabelText("Prompt")).toHaveValue(LIBRARY_ENTRY.content),
    );
    expect(screen.getByLabelText("Title")).toHaveValue("My own name");
  });
});

describe("TaskCreateModal — prompt editor sizing", () => {
  const LONG_PROMPT = Array.from({ length: 60 }, (_, i) => `line ${i + 1}`).join("\n");

  afterEach(() => {
    try {
      window.localStorage.clear();
    } catch {
      /* ignore */
    }
  });

  it("grows a prefilled prompt instead of leaving it in a three-row box", () => {
    renderModal({ editTask: { ...baseEdit, prompt: LONG_PROMPT } });
    const el = screen.getByLabelText("Prompt") as HTMLTextAreaElement;
    // jsdom reports scrollHeight 0, so the exact px cannot be asserted — what
    // matters is that the prefill was measured at all (an inline height set),
    // which is precisely what never happened before: edit mode only ever ran
    // auto-grow from onChange, so an untouched prefill kept rows={3}.
    expect(el.style.height).not.toBe("");
  });

  it("toggles the tall editing pane and remembers the choice", () => {
    const { unmount } = renderModal();
    const toggle = screen.getByTestId("prompt-expand-toggle");
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(screen.getByLabelText("Prompt").className).not.toContain("is-expanded");

    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    const expanded = screen.getByLabelText("Prompt");
    expect(expanded.className).toContain("is-expanded");
    // The class rule owns the height while expanded, so no inline value may
    // shadow it.
    expect((expanded as HTMLTextAreaElement).style.height).toBe("");

    // A fresh mount restores the preference.
    unmount();
    renderModal();
    expect(screen.getByTestId("prompt-expand-toggle")).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByLabelText("Prompt").className).toContain("is-expanded");
  });

  it("collapsing hands sizing back to auto-grow", () => {
    renderModal();
    const toggle = screen.getByTestId("prompt-expand-toggle");
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(screen.getByLabelText("Prompt").className).not.toContain("is-expanded");
  });
});

// ── Accessibility of the dialog shell ────────────────────────────────────────
// These pin the behavior that the jsx-a11y pass moved around, so a later
// "silence the linter" edit can't quietly take it away again: the scrim is
// presentational but still closes on click, the drop zone is still the dialog
// PANEL (its handlers now live on the scrim and are scoped by containment),
// every switch is named by its title line rather than by title+paragraph, and
// the cost figure is a real focusable control with the breakdown attached.

function dropFiles(node: Element, files: File[]) {
  fireEvent.drop(node, {
    dataTransfer: { files, types: ["Files"], items: [] },
  });
}

describe("TaskCreateModal — dialog shell a11y", () => {
  it("closes a clean form on Escape and on a backdrop click", () => {
    const { onClose } = renderModal();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);

    const overlay = screen.getByRole("dialog").parentElement as HTMLElement;
    // The scrim carries no semantics of its own — the panel is the dialog.
    expect(overlay).toHaveAttribute("role", "presentation");
    fireEvent.mouseDown(overlay);
    fireEvent.click(overlay);
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("keeps the dialog panel as the attachment drop zone, not the whole scrim", () => {
    renderModal();
    const tools = () => screen.getByRole("button", { name: /Tools & files/ });
    const panel = screen.getByRole("dialog");
    const overlay = panel.parentElement as HTMLElement;
    expect(tools()).toHaveAttribute("aria-expanded", "false");

    // Dropping on the backdrop is outside the panel: nothing happens.
    dropFiles(overlay, [new File(["x"], "ignored.txt", { type: "text/plain" })]);
    expect(tools()).toHaveAttribute("aria-expanded", "false");

    // Dropping on the panel reveals Tools & files, exactly as before.
    dropFiles(panel, [new File(["x"], "notes.txt", { type: "text/plain" })]);
    expect(tools()).toHaveAttribute("aria-expanded", "true");
  });

  it("names each Advanced switch by its title, with the paragraph as a description", () => {
    renderModal();
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    // Exact-name lookups: before the fix the accessible name was the title AND
    // the whole explanatory paragraph run together.
    const network = screen.getByRole("checkbox", { name: "Allow network egress" });
    expect(network).toHaveAccessibleName("Allow network egress");
    expect(network).toHaveAccessibleDescription(
      "Off = sealed — the sandbox has no internet access.",
    );
    expect(
      screen.getByRole("checkbox", { name: "Carry context across runs" }),
    ).toHaveAccessibleName("Carry context across runs");
  });

  it("exposes the cost figure as a focusable button describing the full forecast", async () => {
    estimateTask.mockResolvedValue({
      model: "test/model",
      estimated_prompt_tokens: 1200,
      system_prompt_tokens: 800,
      tool_definitions_tokens: 400,
      avg_output_tokens: 500,
      max_iterations: 12,
      pricing_known: true,
      per_iteration_cost_usd: 0.01,
      estimated_total_cost_usd: 0.12,
      estimated_total_cost_range: { min: 0.08, max: 0.2 },
      max_cost_ceiling_usd: 5,
      would_hit_ceiling: false,
      note: "",
    });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Do the thing" } });
    fireEvent.click(screen.getByRole("button", { name: "Estimate cost" }));

    const figure = await screen.findByRole("button", { name: /per run/ });
    expect(figure).toHaveAttribute("type", "button");
    // Focusable as a real control rather than via a tabIndex on a <span>…
    figure.focus();
    expect(figure).toHaveFocus();
    // …and the hover-only breakdown is reachable without hovering.
    expect(figure).toHaveAccessibleDescription(/Estimated prompt/);
  });
});

// A terminal edit is a RESUBMIT (POST /rerun with overrides), and the button
// says "Run again with changes" — so every field the form shows editable must
// reach the copy. The SLA, sandbox-limit, pre-run-gate and switch fields used
// to be dropped from the override payload and silently inherited from the
// source task; unset fields now send the explicit clear value (0/null/false)
// so the resubmit reflects the form, the way mcp_selection/tags already did.
describe("TaskCreateModal — resubmit override payload", () => {
  it("carries SLA, sandbox limits, gate and switches from the edited form", async () => {
    rerunTask.mockResolvedValue({ id: "99990000-9999-0000-9999-000000000000" });
    renderModal({
      editTask: { ...baseEdit, status: "success" },
      onUpdated: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    fireEvent.change(screen.getByLabelText("Expected duration"), { target: { value: "45" } });
    fireEvent.change(screen.getByLabelText("Sandbox memory"), { target: { value: "512" } });
    fireEvent.click(screen.getByLabelText("Carry context across runs"));
    fireEvent.change(screen.getByLabelText("Pre-run shell command"), {
      target: { value: "test -f /workspace/ready" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(rerunTask).toHaveBeenCalledTimes(1));
    expect(rerunTask.mock.calls[0][1]).toMatchObject({
      expected_duration_minutes: 45,
      sandbox_limits: { memory_mb: 512 },
      run_if: { command: "test -f /workspace/ready", on_error: "run", timeout_seconds: 30 },
      carry_context: true,
      private_emails: false,
    });
  });

  it("sends the explicit clear value for every unset override field", async () => {
    rerunTask.mockResolvedValue({ id: "99990000-9999-0000-9999-000000000000" });
    renderModal({
      // The source carried an SLA and a gate; the operator clears both.
      editTask: {
        ...baseEdit,
        status: "error",
        expected_duration_minutes: 20,
        sla_warn_multiplier: 1.5,
        run_if: { command: "true", on_error: "run", timeout_seconds: 10 },
        carry_context: true,
      },
      onUpdated: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    fireEvent.change(screen.getByLabelText("Expected duration"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Pre-run shell command"), { target: { value: "" } });
    fireEvent.click(screen.getByLabelText("Carry context across runs"));
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));

    await waitFor(() => expect(rerunTask).toHaveBeenCalledTimes(1));
    const overrides = rerunTask.mock.calls[0][1];
    expect(overrides.expected_duration_minutes).toBe(0);
    // Multipliers are not form-editable; the stored one is echoed faithfully.
    expect(overrides.sla_warn_multiplier).toBe(1.5);
    expect(overrides.sla_fail_multiplier).toBe(0);
    expect(overrides.sandbox_limits).toBeNull();
    expect(overrides.run_if).toBeNull();
    expect(overrides.carry_context).toBe(false);
  });
});

// The create instance is keyed "create" for its whole life, so what resetForm
// leaves behind is what the next New Task opens with. Title and the repeat-end
// fields were not reset — an untouched reopened form
// then carried the previous task's title and raised "Discard this task?".
describe("TaskCreateModal — resetForm covers every dirty-tracked field", () => {
  it("clears title and repeat end so a reopened form is clean", () => {
    const { onClose, rerender } = renderModal();
    fireEvent.change(screen.getByLabelText("Title"), { target: { value: "Pacing summary" } });
    fireEvent.click(screen.getByRole("radio", { name: "Repeat" }));
    fireEvent.change(screen.getByLabelText("End repeat"), { target: { value: "count" } });
    fireEvent.change(screen.getByLabelText("Total runs before the repeat ends"), {
      target: { value: "4" },
    });

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Discard" }));
    expect(onClose).toHaveBeenCalledTimes(1);

    rerender(
      <TaskCreateModal open={false} servers={SERVERS} onClose={onClose} onCreated={() => {}} />,
    );
    rerender(<TaskCreateModal open servers={SERVERS} onClose={onClose} onCreated={() => {}} />);
    expect((screen.getByLabelText("Title") as HTMLInputElement).value).toBe("");
    expect(screen.getByRole("radio", { name: "Run now" })).toHaveAttribute("aria-checked", "true");
    // The proof: closing the untouched reopened form raises no guard.
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByText("Discard this task?")).not.toBeInTheDocument();
    expect(onClose).toHaveBeenCalledTimes(2);
  });
});

// Edit mode compares the form against its mount-time snapshot; recipients
// were missing from it, so adding an address and closing discarded it silently.
describe("TaskCreateModal — edit-mode dirty check includes recipients", () => {
  it("guards a close after a recipient chip is added", () => {
    const { onClose } = renderModal({ editTask: baseEdit, onUpdated: vi.fn() });
    const input = screen.getByLabelText(/Email results/);
    fireEvent.change(input, { target: { value: "sam@elcanotek.com" } });
    fireEvent.keyDown(input, { key: "Enter" });
    fireEvent.click(screen.getByRole("button", { name: /^cancel$/i }));
    expect(screen.getByText(/unsaved changes/i)).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("guards a close with an address still typed in the field", () => {
    const { onClose } = renderModal({ editTask: baseEdit, onUpdated: vi.fn() });
    fireEvent.change(screen.getByLabelText(/Email results/), {
      target: { value: "sam@elcanotek" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^cancel$/i }));
    expect(screen.getByText(/unsaved changes/i)).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });
});

// The gate timeout is a number input whose state used to be a number: the
// NaN a cleared field reports was dropped, so backspacing to blank snapped
// straight back to the old value. The raw string now stands until blur.
describe("TaskCreateModal — pre-run gate timeout is clearable", () => {
  it("lets the field go blank while typing and clamps on blur", () => {
    renderModal();
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    const timeout = screen.getByLabelText("Pre-run gate timeout seconds") as HTMLInputElement;
    expect(timeout.value).toBe("30");
    fireEvent.change(timeout, { target: { value: "" } });
    expect(timeout.value).toBe("");
    fireEvent.change(timeout, { target: { value: "7" } });
    expect(timeout.value).toBe("7");
    // Blank falls back to the default; out-of-range clamps to the bounds.
    fireEvent.change(timeout, { target: { value: "" } });
    fireEvent.blur(timeout);
    expect(timeout.value).toBe("30");
    fireEvent.change(timeout, { target: { value: "900" } });
    fireEvent.blur(timeout);
    expect(timeout.value).toBe("300");
  });

  it("treats a stored zero timeout as the default, not as one second", async () => {
    // The API spells "use the default 30" as timeout_seconds 0 (omitempty), so
    // a task created without one arrives as 0. Clamping that to the minimum
    // turned a 30s gate into a 1s gate on any unrelated edit.
    expect(normalizeRunIfTimeout("0")).toBe(30);
    expect(normalizeRunIfTimeout("-5")).toBe(30);

    updateTask.mockResolvedValue({ ...baseEdit });
    renderModal({
      editTask: { ...baseEdit, run_if: { command: "true", timeout_seconds: 0 } },
      onUpdated: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    const timeout = screen.getByLabelText("Pre-run gate timeout seconds") as HTMLInputElement;
    expect(timeout.value).toBe("30");
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Weekly latency report v2" } });
    fireEvent.click(screen.getByRole("button", { name: /^(save changes|run again with changes)$/i }));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    expect(updateTask.mock.calls[0][1].run_if.timeout_seconds).toBe(30);
  });

  it("submits the normalized integer, never the raw string", async () => {
    createTask.mockResolvedValue({ id: "t-1" });
    renderModal();
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Gate me" } });
    fireEvent.click(screen.getByRole("button", { name: /Advanced/ }));
    fireEvent.change(screen.getByLabelText("Pre-run shell command"), { target: { value: "true" } });
    // Submit straight from a blank field — no blur in between.
    fireEvent.change(screen.getByLabelText("Pre-run gate timeout seconds"), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "Run task now" }));
    await waitFor(() => expect(createTask).toHaveBeenCalledTimes(1));
    expect(createTask.mock.calls[0][0].run_if.timeout_seconds).toBe(30);
  });
});
