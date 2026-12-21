import { rich } from "@/app/lib/i18n/rich";
import { t as tr } from "@/app/lib/i18n";
import { useEffect, useRef, useState } from "react";
import type { Task } from "@/app/shared/lib/orchestratorApi";
import type { TaskFilters } from "@/app/shared/hooks/useDashboardData";
import { formatTimeFirst, truncate } from "@/app/shared/lib/format";
import { Icon } from "@/app/shared/ui/Icon";
import { ZoneName } from "@/app/shared/ui/ZoneName";
import { StatusChip, runStateLabel } from "@/app/shared/ui/StatusChip";
import { labelChipStyle } from "@/app/shared/lib/labelColors";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { clickRowPrimary } from "@/lib/clickRowPrimary";
import {
  createdByLabel,
  scheduleParts,
  scheduleTitle,
  slaBadge,
  promptName,
  taskRunLabel,
  TaskSlaBadge,
  TaskStatusBadge,
  isDeletable,
  isRunnable,
  isStoppable,
} from "./taskDisplay";

// taskControlLabel is the accessible name for a per-row task control. The
// human-readable part comes from taskRunLabel — the shared title →
// prompt-first-line helper, which is the web's documented display precedence
// (the server-side `name` is deliberately never rendered as a display label:
// it is empty on every recurrence and clone, orchestratorApi.ts). The short
// id is appended because titles are non-unique by design and the id is what
// disambiguates two identically-titled jobs — knowing WHICH task a Stop or
// Delete will hit is the whole point of the name.
// Each control's name is one whole message, so Spanish and Portuguese word
// the verb and the task their own way.
type TaskControl = "run" | "edit" | "stop" | "stop-schedule" | "delete";

function taskControlLabel(task: Task, control: TaskControl): string {
  const idPart = task.id.slice(0, 8);
  const label = taskRunLabel(task, 60);
  // taskRunLabel's last resort is the short id itself; don't print it twice.
  if (label === idPart) {
    switch (control) {
      case "run":
        return tr("Run task {0} now", [idPart]);
      case "edit":
        return tr("Edit task {0}", [idPart]);
      case "stop":
        return tr("Stop task {0}", [idPart]);
      case "stop-schedule":
        return tr("Stop the schedule for task {0}", [idPart]);
      case "delete":
        return tr("Delete task {0}", [idPart]);
    }
  }
  switch (control) {
    case "run":
      return tr("Run task {0} ({1}) now", [label, idPart]);
    case "edit":
      return tr("Edit task {0} ({1})", [label, idPart]);
    case "stop":
      return tr("Stop task {0} ({1})", [label, idPart]);
    case "stop-schedule":
      return tr("Stop the schedule for task {0} ({1})", [label, idPart]);
    case "delete":
      return tr("Delete task {0} ({1})", [label, idPart]);
  }
}

// openTaskLabel names the control that opens a task: the text it shows,
// whole and first, then the short id that tells two same-titled tasks apart.
// A speech-input user says the words they see, so the name holds them, and
// starts with them, as WCAG's Understanding 2.5.3 recommends: "View task …"
// before them did not, and the 60-character cut the icon controls use lost
// the end of a longer title or of a prompt shown to 80. A task with neither
// title nor prompt shows its short id alone, and is named that.
function openTaskLabel(task: Task, shown: string): string {
  const idPart = task.id.slice(0, 8);
  const text = shown.replace(/\s+/g, " ").trim();
  return text === idPart ? idPart : `${text} (${idPart})`;
}

// taskName is what a row and a card lead with: the task's title, or else the
// name a workflow prompt gives itself; "" when it has neither.
function taskName(task: Task): string {
  return task.title?.trim() || promptName(task.prompt ?? "");
}

// TaskOpenButton is the one control a task's row and its card open the
// task from: the task's name, as the row shows it. Neither the row nor the
// card is itself a control (TableRow in components/ui/table.tsx says why); a
// pointer click elsewhere on them is handed to this button (clickRowPrimary).
function TaskOpenButton({
  task,
  shown,
  className,
  onOpen,
  children,
}: {
  task: Task;
  shown: string;
  className: string;
  onOpen: (task: Task) => void;
  children: React.ReactNode;
}) {
  return (
    <button
      type="button"
      className={className}
      data-row-primary
      data-testid="task-open"
      aria-label={openTaskLabel(task, shown)}
      onClick={() => onOpen(task)}
    >
      {children}
    </button>
  );
}

// Stopping a recurring task ends its schedule for good, so its control names
// the schedule rather than reading like a pause.
function stopControl(task: Task): TaskControl {
  return task.recurrence ? "stop-schedule" : "stop";
}

function stopTitle(task: Task): string {
  return task.recurrence
    ? tr("Stop the schedule for good. It won't run again, and a run in progress stops too.")
    : tr("Stop this task");
}

// TasksTable — the Recent Tasks table + filter bar + pagination. React port of
// moc dashboard.js renderTasks()/buildTaskQueryString()/pagination controls.
// Clicking a row opens the log viewer (parent's onOpenLogs).

export type TasksTableProps = {
  tasks: Task[];
  total: number;
  page: number;
  pageSize: number;
  filters: TaskFilters;
  // Tags the filter offers (useDashboardData.tagOptions). Empty is a valid
  // state — a deployment where nobody tags anything — and hides the control
  // rather than showing an empty dropdown.
  tagOptions?: string[];
  onFilters: (next: Partial<TaskFilters>) => void;
  // Reset every filter at once (useDashboardData.clearFilters). The button
  // only renders while some filter is set, and only when the parent wires it.
  onClearFilters?: () => void;
  onPage: (page: number) => void;
  onPageSize: (size: number) => void;
  onOpenLogs: (task: Task) => void;
  // First-load and failure state (from useDashboardData). With neither, an
  // empty list rendered "No tasks created yet" during the first fetch AND on a
  // backend outage — an outage looked like an empty account. Both only matter
  // when there are no rows to show; a refresh of a populated list is silent.
  loading?: boolean;
  error?: string | null;
  onRetry?: () => void;
  onEdit?: (task: Task) => void;
  // Kick this task off now. The parent owns the confirm + API call so the
  // table stays presentational (same contract as onEdit/onOpenLogs).
  onRunNow?: (task: Task) => void;
  // Stop/cancel this task. Same presentational contract: the parent owns the
  // confirm and the API call.
  onStop?: (task: Task) => void;
  // Permanently delete this task. Offered on every status EXCEPT a live run,
  // which the server refuses anyway (the worker still holds the lease).
  onDelete?: (task: Task) => void;
};

// Every status a task can be listed in, named as its badge names it.
const STATUS_OPTIONS = [
  "",
  "pending",
  "leased",
  "running",
  "success",
  "error",
  "dead_lettered",
  "cancelled",
  "scheduled",
  "paused_awaiting_input",
  "paused_awaiting_wake",
];

export function TasksTable({
  tasks,
  total,
  page,
  pageSize,
  filters,
  tagOptions = [],
  onFilters,
  onClearFilters,
  onPage,
  onPageSize,
  onOpenLogs,
  loading = false,
  error = null,
  onRetry,
  onEdit,
  onRunNow,
  onStop,
  onDelete,
}: TasksTableProps) {
  // Debounce ONLY the search box. The status/createdBy/tag selects and the
  // stat-card quick filters all call onFilters
  // and must stay instant — so the search input is locally controlled and
  // propagates to onFilters ~300ms after typing settles. queryDraft is the
  // live input value; lastPropagated tracks the value we last pushed up so an
  // EXTERNAL reset (Clear button → filters.query="") re-seeds the box without
  // a mid-typing echo clobbering it.
  const [queryDraft, setQueryDraft] = useState(filters.query);

  // Sideways scroll state of the table's own box. On a narrow window the
  // table is wider than its card and scrolls sideways as a whole. While it
  // does, the box is a labelled, focusable region (arrow keys then scroll
  // it) — a table that fits is not a dead tab stop — and `start` / `end` say
  // which side has columns out of view, so that edge of the frame can be
  // shaded (globals.css, .tasks-table-frame).
  const tableRef = useRef<HTMLTableElement | null>(null);
  const [sideScroll, setSideScroll] = useState({ overflows: false, start: false, end: false });
  useEffect(() => {
    const table = tableRef.current;
    const box = table?.parentElement;
    if (!table || !box) return;
    const sync = () => {
      const max = box.scrollWidth - box.clientWidth;
      const next = {
        overflows: max > 1,
        start: max > 1 && box.scrollLeft > 1,
        end: max > 1 && box.scrollLeft < max - 1,
      };
      setSideScroll((prev) =>
        prev.overflows === next.overflows && prev.start === next.start && prev.end === next.end
          ? prev
          : next,
      );
    };
    sync();
    box.addEventListener("scroll", sync, { passive: true });
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(sync);
    observer?.observe(box);
    observer?.observe(table);
    return () => {
      box.removeEventListener("scroll", sync);
      observer?.disconnect();
    };
  }, []);
  const lastPropagated = useRef(filters.query);

  useEffect(() => {
    if (queryDraft === filters.query) return;
    const t = setTimeout(() => {
      lastPropagated.current = queryDraft;
      onFilters({ query: queryDraft });
    }, 300);
    return () => clearTimeout(t);
  }, [queryDraft, filters.query, onFilters]);

  // A search typed less than the debounce before the table unmounts (a switch
  // to another tab of the page unmounts it) is applied at once rather than
  // dropped with the timer, so the box still holds it when the tab opens
  // again: the filters live above the tabs, and the draft is seeded from them.
  const unsent = useRef<{ draft: string; applied: string; onFilters: TasksTableProps["onFilters"] } | null>(null);
  useEffect(() => {
    unsent.current = { draft: queryDraft, applied: filters.query, onFilters };
  }, [queryDraft, filters.query, onFilters]);
  useEffect(
    () => () => {
      const last = unsent.current;
      if (last && last.draft !== last.applied) last.onFilters({ query: last.draft });
    },
    [],
  );

  useEffect(() => {
    // Re-seed the draft only when filters.query changed externally (not from our
    // own debounced push), e.g. clearFilters() — never clobber active typing.
    if (filters.query !== lastPropagated.current) {
      lastPropagated.current = filters.query;
      setQueryDraft(filters.query);
    }
  }, [filters.query]);

  const anyFilter =
    filters.status !== "" ||
    filters.query !== "" ||
    filters.completedToday ||
    filters.createdBy !== "" ||
    filters.tags.length > 0;

  // Tags AND together server-side, so adding one always narrows and removing
  // one always widens. Toggling is the whole interaction: the select adds,
  // the chips (in the bar and on the rows) remove or add.
  const toggleTag = (tag: string) => {
    onFilters({
      tags: filters.tags.includes(tag)
        ? filters.tags.filter((t) => t !== tag)
        : [...filters.tags, tag],
    });
  };
  const unselectedTags = tagOptions.filter((t) => !filters.tags.includes(t));

  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const start = total > 0 ? Math.min((page - 1) * pageSize + 1, total) : 0;
  const end = Math.min(page * pageSize, total);

  return (
    // .recent-tasks is the size container the table/cards switch reads
    // (globals.css, "Recent Tasks column budget").
    <div className="section recent-tasks" role="region" aria-labelledby="tasksHeading">
      <div className="section-header">
        <h2 id="tasksHeading">{tr("Recent Tasks")}</h2>
      </div>

      <div className="tasks-filter-bar" role="search" aria-label={tr("Filter tasks")}>
        <div className="filter-group">
          <label htmlFor="taskStatusFilter" className="filter-label">
            {tr("Status")}
          </label>
          <NativeSelect
            id="taskStatusFilter"
            className="filter-select"
            aria-label={tr("Filter by status")}
            value={filters.status}
            onChange={(e) => onFilters({ status: e.target.value })}
          >
            {STATUS_OPTIONS.map((s) => (
              <NativeSelectOption key={s || "all"} value={s}>
                {s ? runStateLabel(s, "task") : tr("All\u0004statuses")}
              </NativeSelectOption>
            ))}
          </NativeSelect>
        </div>
        <div className="filter-group">
          <label htmlFor="createdByFilter" className="filter-label">
            {tr("Created By")}
          </label>
          <NativeSelect
            id="createdByFilter"
            className="filter-select"
            aria-label={tr("Filter by creator")}
            value={filters.createdBy}
            onChange={(e) => onFilters({ createdBy: e.target.value })}
          >
            <NativeSelectOption value="">{tr("All\u0004creators")}</NativeSelectOption>
            <NativeSelectOption value="me">{tr("My Tasks")}</NativeSelectOption>
          </NativeSelect>
        </div>
        {tagOptions.length > 0 || filters.tags.length > 0 ? (
          <div className="filter-group">
            <label htmlFor="taskTagFilter" className="filter-label">
              {tr("Tags")}
            </label>
            <div className="tag-filter-control">
              <NativeSelect
                id="taskTagFilter"
                className="filter-select w-auto"
                aria-label={tr("Filter by tag")}
                // Always "" — this select is an ADD control, not a
                // selection. Holding the last-added tag would claim the
                // board is filtered by that one tag when it is filtered by
                // every chip beside it.
                value=""
                onChange={(e) => {
                  if (e.target.value) toggleTag(e.target.value);
                }}
              >
                <NativeSelectOption value="">{filters.tags.length > 0 ? tr("Add tag…") : tr("All\u0004tags")}</NativeSelectOption>
                {unselectedTags.map((tag) => (
                  <NativeSelectOption key={tag} value={tag}>
                    {tag}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
              {filters.tags.length > 0 ? (
                // A tag the board is filtered by shows all of itself: this is
                // where a tag cut short on a row's chip is read in full once
                // it is picked, on a phone too, where a tooltip never shows.
                <span className="tag-filter-chips" data-testid="tag-filter-chips">
                  {filters.tags.map((tag) => (
                    <button
                      key={tag}
                      type="button"
                      className="task-tag-chip task-tag-chip-active task-tag-chip-whole"
                      style={labelChipStyle(tag)}
                      aria-label={tr("Stop filtering by tag {0}", [tag])}
                      onClick={() => toggleTag(tag)}
                    >
                      <span className="min-w-0">{tag}</span>
                      <Icon name="close" className="size-3 shrink-0" />
                    </button>
                  ))}
                </span>
              ) : null}
            </div>
          </div>
        ) : null}
        <div className="filter-group filter-group-search">
          <label htmlFor="taskSearchFilter" className="filter-label">
            {tr("Search")}
          </label>
          <Input
            id="taskSearchFilter"
            type="text"
            className="filter-input"
            placeholder={tr("Search title, prompt, tag, creator or ID…")}
            aria-label={tr("Search tasks")}
            value={queryDraft}
            onChange={(e) => setQueryDraft(e.target.value)}
          />
        </div>
        {onClearFilters && anyFilter ? (
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="btn btn-secondary btn-small"
            data-testid="tasks-clear-filters"
            onClick={() => {
              // Drop the search draft too: text typed inside the debounce
              // window has not reached filters.query yet, and the re-seed
              // effect below only fires when THAT changes.
              lastPropagated.current = "";
              setQueryDraft("");
              onClearFilters();
            }}
          >
            {tr("Clear filters")}
          </Button>
        ) : null}
      </div>

      {/* The frame does not scroll; it carries the edge shades over the
          scrolling box inside it. */}
      <div
        className={`tasks-table-frame${sideScroll.start ? " has-more-start" : ""}${sideScroll.end ? " has-more-end" : ""}`}
      >
      <Table
        id="tasksTable"
        ref={tableRef}
        containerClassName="table-wrapper tasks-table-wrapper"
        scrollLabel={sideScroll.overflows ? tr("Recent tasks, scrolls sideways") : undefined}
      >
        <TableHeader>
          <TableRow>
            {/* Six columns, not eight (globals.css, "Recent Tasks column
                budget"): the short ID sits under the task's title and the
                creator under the creation time. As columns of their own they
                left Task its longest word's width and still pushed the row
                actions outside the card on a laptop. Every column can give
                way down to a width set by our own words and the row's
                buttons, never by a value: below that the list is cards. */}
            <TableHead className="task-col-task">{tr("Task")}</TableHead>
            <TableHead>{tr("Status")}</TableHead>
            <TableHead>{tr("SLA")}</TableHead>
            <TableHead>{tr("Schedule")}</TableHead>
            <TableHead>{tr("Created")}</TableHead>
            <TableHead>{tr("Logs")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {tasks.length === 0 ? (
            <TableRow>
              <TableCell colSpan={6} className="table-empty whitespace-normal">
                <TasksEmptyState
                  loading={loading}
                  error={error}
                  onRetry={onRetry}
                  anyFilter={anyFilter}
                  onClearFilters={onClearFilters}
                />
              </TableCell>
            </TableRow>
          ) : (
            tasks.map((task) => {
              const hasLogs = !!task.agent_session_id;
              const badge = slaBadge(task);
              const name = taskName(task);
              const prompt = truncate((task.prompt ?? "").trim(), 80);
              const shown = name || prompt || task.id.slice(0, 8);
              return (
                // Not a button: the task's name is (TaskOpenButton), and a
                // click anywhere else on the row is handed to it (TableRow).
                <TableRow
                  key={task.id}
                  interactive
                  className={`clickable${badge ? ` sla-row-${badge.tone}` : ""}`}
                  data-task-id={task.id}
                  data-sla-breached={task.sla_breached ? "true" : undefined}
                >
                  <TableCell className="task-col-task prompt-cell whitespace-normal" title={task.prompt ?? ""}>
                    <TaskOpenButton task={task} shown={shown} className="task-open" onOpen={onOpenLogs}>
                      {name ? <span className="task-title-line">{name}</span> : shown}
                    </TaskOpenButton>
                    {name ? <span className="task-prompt-line">{prompt}</span> : null}
                    <TaskShortId id={task.id} className="task-id-inline" />
                    <TaskTagChips
                      tags={task.tags}
                      selected={filters.tags}
                      onToggle={toggleTag}
                    />
                  </TableCell>
                  <TableCell>
                    <TaskStatusBadge task={task} />
                  </TableCell>
                  <TableCell>
                    <TaskSlaBadge task={task} />
                  </TableCell>
                  <TableCell className="whitespace-normal" title={scheduleTitle(task)}>
                    <ScheduleStamp {...scheduleParts(task)} />
                  </TableCell>
                  <TableCell className="whitespace-normal">
                    <WhenLabel label={formatTimeFirst(task.created_at)} />
                    {/* A task with no recorded creator adds no second line. */}
                    {createdByLabel(task) !== "—" ? (
                      <span className="task-owner-inline" title={createdByLabel(task)}>
                        {createdByLabel(task)}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    {/* The buttons stay on one line together; in a narrow
                        column the logs badge sits above them. */}
                    <span className="task-row-actions">
                      <StatusChip tone={hasLogs ? "run-assigned" : "neutral"} className={`logs-badge${hasLogs ? "" : " no-logs"}`}>
                        {hasLogs ? tr("View") : tr("None\u0004log")}
                      </StatusChip>
                      <span className="task-row-buttons">
                        {onRunNow && isRunnable(task.status) ? (
                          <button
                            type="button"
                            className="icon-action task-run-now-btn"
                            aria-label={taskControlLabel(task, "run")}
                            title={tr("Run now")}
                            data-testid="task-run-now-button"
                            onClick={(e) => {
                              e.stopPropagation();
                              onRunNow(task);
                            }}
                          >
                            <Icon name="zap" className="size-3.5" />
                          </button>
                        ) : null}
                        {onEdit && isRunnable(task.status) ? (
                          <button
                            type="button"
                            className="icon-action task-edit-btn"
                            aria-label={taskControlLabel(task, "edit")}
                            title={tr("Edit task")}
                            data-testid="task-edit-button"
                            onClick={(e) => {
                              e.stopPropagation();
                              onEdit(task);
                            }}
                          >
                            <Icon name="edit" className="size-3.5" />
                          </button>
                        ) : null}
                        {onStop && isStoppable(task.status) ? (
                          <button
                            type="button"
                            className="icon-action task-stop-btn"
                            aria-label={taskControlLabel(task, stopControl(task))}
                            title={stopTitle(task)}
                            data-testid="task-stop-button"
                            onClick={(e) => {
                              e.stopPropagation();
                              onStop(task);
                            }}
                          >
                            <Icon name="stop" className="size-3.5" />
                          </button>
                        ) : null}
                        {onDelete && isDeletable(task.status) ? (
                          <button
                            type="button"
                            className="icon-action task-delete-btn"
                            aria-label={taskControlLabel(task, "delete")}
                            title={tr("Delete permanently — frees its name for reuse")}
                            data-testid="task-delete-button"
                            onClick={(e) => {
                              e.stopPropagation();
                              onDelete(task);
                            }}
                          >
                            <Icon name="trash" className="size-3.5" />
                          </button>
                        ) : null}
                      </span>
                    </span>
                  </TableCell>
                </TableRow>
              );
            })
          )}
        </TableBody>
      </Table>
      </div>

      {/* Card view: where the list is too narrow for the table to fit (a
          phone, a tablet, a small window or a wide sidebar), each task is a
          stacked card instead, with every button in view. CSS toggles
          .tasks-table-frame/.task-cards on the list's own width; both share
          onOpenLogs.
          Created time + creator are deliberately omitted here — the log
          modal's task summary now carries them, so the card keeps only what
          identifies the task at a glance. */}
      <ul className="task-cards" data-testid="task-cards">
        {tasks.length === 0 ? (
          <li className="table-empty">
            <TasksEmptyState
              loading={loading}
              error={error}
              onRetry={onRetry}
              anyFilter={anyFilter}
              onClearFilters={onClearFilters}
            />
          </li>
        ) : (
          tasks.map((task) => {
            const hasLogs = !!task.agent_session_id;
            const name = taskName(task);
            const prompt = truncate((task.prompt ?? "").trim(), 120);
            const shown = name || prompt || task.id.slice(0, 8);
            return (
              // The card is a pointer target only, like a table row (TableRow):
              // its keyboard stop is the task's name (TaskOpenButton), which a
              // click anywhere else on the card is handed to, and its run,
              // edit, stop, delete and tag buttons are each their own.
              // oxlint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/no-noninteractive-element-interactions
              <li
                key={task.id}
                className="task-card"
                data-task-id={task.id}
                data-sla-breached={task.sla_breached ? "true" : undefined}
                onClick={clickRowPrimary}
              >
                <span className="task-card-top">
                  <TaskStatusBadge task={task} />
                  {/* The table's SLA badge; a task with no SLA adds no dash. */}
                  {task.expected_duration_minutes ? <TaskSlaBadge task={task} /> : null}
                </span>
                <TaskOpenButton task={task} shown={shown} className="task-card-open" onOpen={onOpenLogs}>
                  <span className={name ? "task-card-title" : "task-card-prompt"}>{shown}</span>
                </TaskOpenButton>
                {name ? <span className="task-card-prompt">{prompt}</span> : null}
                <span className="task-card-meta">
                  <TaskShortId id={task.id} />
                  <CardSchedule task={task} />
                  <StatusChip tone={hasLogs ? "run-assigned" : "neutral"} className={`logs-badge${hasLogs ? "" : " no-logs"}`}>
                    {hasLogs ? tr("View logs") : tr("No logs")}
                  </StatusChip>
                  <span className="task-row-buttons">
                    {onRunNow && isRunnable(task.status) ? (
                      <button
                        type="button"
                        className="icon-action task-run-now-btn"
                        aria-label={taskControlLabel(task, "run")}
                        title={tr("Run now")}
                        data-testid="task-run-now-button-card"
                        onClick={(e) => {
                          e.stopPropagation();
                          onRunNow(task);
                        }}
                      >
                        <Icon name="zap" className="size-3.5" />
                      </button>
                    ) : null}
                    {onEdit && isRunnable(task.status) ? (
                      <button
                        type="button"
                        className="icon-action task-edit-btn"
                        aria-label={taskControlLabel(task, "edit")}
                        title={tr("Edit task")}
                        data-testid="task-edit-button-card"
                        onClick={(e) => {
                          e.stopPropagation();
                          onEdit(task);
                        }}
                      >
                        <Icon name="edit" className="size-3.5" />
                      </button>
                    ) : null}
                    {onStop && isStoppable(task.status) ? (
                      <button
                        type="button"
                        className="icon-action task-stop-btn"
                        aria-label={taskControlLabel(task, stopControl(task))}
                        title={stopTitle(task)}
                        data-testid="task-stop-button-card"
                        onClick={(e) => {
                          e.stopPropagation();
                          onStop(task);
                        }}
                      >
                        <Icon name="stop" className="size-3.5" />
                      </button>
                    ) : null}
                    {onDelete && isDeletable(task.status) ? (
                      <button
                        type="button"
                        className="icon-action task-delete-btn"
                        aria-label={taskControlLabel(task, "delete")}
                        title={tr("Delete permanently — frees its name for reuse")}
                        data-testid="task-delete-button-card"
                        onClick={(e) => {
                          e.stopPropagation();
                          onDelete(task);
                        }}
                      >
                        <Icon name="trash" className="size-3.5" />
                      </button>
                    ) : null}
                  </span>
                </span>
                <TaskTagChips tags={task.tags} selected={filters.tags} onToggle={toggleTag} />
              </li>
            );
          })
        )}
      </ul>

      <div className="tasks-pagination" role="navigation" aria-label={tr("Tasks pagination")}>
        <div className="pagination-info">
          <span>
            {total === 0
              ? tr("Showing 0 of 0 tasks")
              : start === end
                ? tr("Showing task {0} of {2}", [start, end, total])
                : tr("Showing {0}-{1} of {2} tasks", [start, end, total]) /* never-one: two positions, so 2 or more tasks */}
          </span>
        </div>
        <div className="pagination-controls">
          <Button
            type="button"
            variant="outline"
            className="btn btn-secondary"
            aria-label={tr("Previous page")}
            data-testid="tasks-page-prev"
            disabled={page <= 1}
            onClick={() => onPage(page - 1)}
          >
            {/* A name must hold the words its button shows (WCAG 2.5.3):
                "Prev" is not a word of "Previous page". The page's own
                word, as the name has it: a language whose "Next" means a
                step does not say it of a page (pt "Próximo", "Próxima
                página"). */}
            {tr("Previous\u0004page")}
          </Button>
          <span className="page-info">
        {rich("Page {0} of {1}", page, totalPages)}
      </span>
          <Button
            type="button"
            variant="outline"
            className="btn btn-secondary"
            aria-label={tr("Next page")}
            data-testid="tasks-page-next"
            disabled={page >= totalPages}
            onClick={() => onPage(page + 1)}
          >
            {tr("Next\u0004page")}
          </Button>
        </div>
        <div className="page-size-selector">
          <label htmlFor="pageSizeSelect">{tr("Show")}</label>
          <NativeSelect
            id="pageSizeSelect"
            className="w-auto"
            aria-label={tr("Items per page")}
            value={pageSize}
            onChange={(e) => onPageSize(Number.parseInt(e.target.value, 10))}
          >
            <NativeSelectOption value="10">10</NativeSelectOption>
            <NativeSelectOption value="20">20</NativeSelectOption>
            <NativeSelectOption value="50">50</NativeSelectOption>
          </NativeSelect>
        </div>
      </div>
    </div>
  );
}

export default TasksTable;

// TaskShortId shows a task's ID the way the table row and the card both
// need it: labelled ("ID"), because eight hex characters on their own do not
// say what they are; cropped to the first eight with a trailing "..." so it
// does not read as the whole ID; and with the full ID in the tooltip.
function TaskShortId({ id, className }: { id: string; className?: string }) {
  return (
    <span className={`task-short-id${className ? ` ${className}` : ""}`} title={tr("Task ID: {0}", [id])}>
      <span className="task-short-id-label">{tr("ID")}</span>
      <code>{id.slice(0, 8)}...</code>
    </span>
  );
}

// WhenLabel renders a "time · rest" label ("⏰ 11:00 AM · 12/1/2026",
// "🔄 9:00 AM · Sat, Sun", a creation time "7:40 PM · 12/9/2026") with its two
// halves in separate spans, so the compact table can stack them (see "Recent
// Tasks column budget" in globals.css) instead of holding one long nowrap
// line that pushes the row actions out of view. The time stays on one line;
// the rest, and a label with no " · " ("🔄 Every 15 minutes", a cron's
// longer description, "⏹ Schedule stopped"), wraps between words in a narrow
// column, its leading symbol kept with the word after it.
function WhenLabel({ label }: { label: string }) {
  const cut = label.indexOf(" · ");
  if (cut < 0) {
    const lead = /^\S+ \S+/.exec(label)?.[0] ?? label;
    return (
      <>
        <span className="task-when-time">{lead}</span>
        {label.slice(lead.length)}
      </>
    );
  }
  return (
    <>
      <span className="task-when-time">{label.slice(0, cut)}</span>
      <span className="task-when-sep"> · </span>
      <span className="task-when-rest">{label.slice(cut + 3)}</span>
    </>
  );
}

// ScheduleStamp is the Schedule cell: the label (WhenLabel), then the zone a
// repeat names (scheduleParts) on a line of its own under it, as the creator
// sits under the creation time, and a long one
// ("America/Argentina/Buenos_Aires") breaks after a slash rather than widen
// the column. Read aloud, a " · " joins it to the schedule; the separator is
// left out of a copy, which gets the zone on a line of its own, as it is.
function ScheduleStamp({ label, zone }: { label: string; zone: string }) {
  return (
    <>
      <WhenLabel label={label} />
      {zone ? (
        <span className="task-when-zone" data-testid="task-schedule-zone">
          <span className="sr-only select-none"> · </span>
          <ZoneName zone={zone} />
        </span>
      ) : null}
    </>
  );
}

// CardSchedule is a card's schedule: the one-line label, its zone free
// to break after a slash on a narrow card.
function CardSchedule({ task }: { task: Task }) {
  const { label, zone } = scheduleParts(task);
  if (label === "-") return null;
  return (
    <span title={scheduleTitle(task)} data-testid="task-card-schedule">
      {label}
      {zone ? (
        <>
          {" · "}
          <ZoneName zone={zone} />
        </>
      ) : null}
    </span>
  );
}

// TaskTagChips renders a task's tags (#212) as chips that filter the board.
//
// Tags were write-only before this: the create form accepted them, the API
// stored them, and no surface ever showed one again — so the one thing a tag
// is for, finding the rest of its group, could not be done. Clicking a chip
// toggles that tag into the board's filter, which ANDs them server-side.
//
// Every chip is a real <button>, and neither the table row nor the card
// around it is a button: a control nested inside a button has invalid
// accessibility semantics however it is marked up, and dressing a span as
// role="button" to dodge the HTML rule leaves the same problem — assistive
// technology can expose only the outer control. Siblings, not children: the
// row's one control that opens the task is its name (TaskOpenButton).
function TaskTagChips({
  tags,
  selected,
  onToggle,
}: {
  tags?: string[];
  selected: string[];
  onToggle: (tag: string) => void;
}) {
  if (!tags || tags.length === 0) return null;
  return (
    <span className="task-tag-row">
      {tags.map((tag) => {
        const active = selected.includes(tag);
        const label = active ? tr("Stop filtering by tag {0}", [tag]) : tr("Filter by tag {0}", [tag]);
        const className = `task-tag-chip${active ? " task-tag-chip-active" : ""}`;
        // The row (and the card) opens the log viewer, so every chip has to
        // stop the event before it gets there.
        const toggle = (e: React.SyntheticEvent) => {
          e.stopPropagation();
          onToggle(tag);
        };
        return (
          // A chip shows at most 12rem of its tag, cut short with an ellipsis
          // (on the span: the chip is a flex box, where text-overflow does
          // not reach its text); the title holds all of it for a pointer.
          // A touch screen shows no tooltip: there the task's summary (the
          // task's name opens it) lists every tag whole, and so does the
          // filter bar's chip once this one is pressed.
          <button
            key={tag}
            type="button"
            className={className}
            style={labelChipStyle(tag)}
            aria-pressed={active}
            aria-label={label}
            title={tag}
            onClick={toggle}
          >
            <span className="truncate">{tag}</span>
          </button>
        );
      })}
    </span>
  );
}

// TasksEmptyState is the zero-row body of both the table and the cards.
// Four cases, in this order:
//  1. a failed load (with Retry when the parent offers one),
//  2. a load in flight,
//  3. filters set with nothing matching,
//  4. the genuine empty account.
// The ordering is the whole point: an outage must never read as "nothing
// here" (1 and 2 precede everything), and a filter that matched nothing must
// never read as "the account has no tasks" — case 3 precedes case 4 because
// the moment an operator deletes or narrows down to zero rows is the exact
// moment "No tasks created yet" is a false and alarming statement.
function TasksEmptyState({
  loading,
  error,
  onRetry,
  anyFilter,
  onClearFilters,
}: {
  loading: boolean;
  error: string | null;
  onRetry?: () => void;
  // A filter is set but the loaded list is empty — say "no match", not
  // "no tasks" (see the comment above), and offer the same Clear filters
  // affordance the parent wires rather than inventing a second one.
  anyFilter: boolean;
  onClearFilters?: () => void;
}) {
  if (error) {
    return (
      <span role="alert" data-testid="tasks-load-error">
        {rich("Couldn't load tasks: {0}{1}", error, onRetry ? (
          <>
            {" "}
            <Button type="button" variant="outline" size="sm" className="btn btn-small" onClick={onRetry}>
              {tr("Retry")}
            </Button>
          </>
        ) : null)}
      </span>
    );
  }
  if (loading) {
    return <span data-testid="tasks-loading">{tr("Loading tasks…")}</span>;
  }
  if (anyFilter) {
    return (
      <span data-testid="tasks-no-match">
        {rich("No tasks match the current filters.{0}", onClearFilters ? (
          <>
            {" "}
            <Button type="button" variant="outline" size="sm" className="btn btn-small" onClick={onClearFilters}>
              {tr("Clear filters")}
            </Button>
          </>
        ) : null)}
      </span>
    );
  }
  return <>{tr("No tasks created yet")}</>;
}
