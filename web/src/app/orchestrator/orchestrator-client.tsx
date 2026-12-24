import { t as tr, tCount } from "@/app/lib/i18n";
import { signOutAfter } from "@/app/shared/signOut";
import { useEffect, useRef, useState } from "react";
import { orchestratorApi, type Task } from "@/app/shared/lib/orchestratorApi";
import { useOrchestratorSession } from "@/app/shared/hooks/useOrchestratorSession";
import { useDashboardData } from "@/app/shared/hooks/useDashboardData";
import { PageMemoryProvider } from "@/app/shared/hooks/usePageMemory";
import { useMcpServers } from "@/app/shared/hooks/useMcpServers";
import { refreshClientConfig } from "@/app/lib/useClientConfig";
import { ToastProvider, useToast } from "@/app/shared/ui/Toast";
import { ConfirmDialog } from "@/app/shared/ui/ConfirmDialog";
import { ThemeToggle } from "@/app/shared/ui/ThemeToggle";
import { NavToChat } from "@/app/shared/ui/CrossViewNav";
import { useRailCollapse } from "@/app/shared/ui/NavRail";
import { AppSidebar } from "@/app/shared/sidebar/AppSidebar";
import { PageTopBar, TopBarButton } from "@/app/shared/ui/PageTopBar";
import { OrchestratorLogin } from "./OrchestratorLogin";
import { StatsGrid, type StatFilter } from "./StatsGrid";
import { statFilterSelection } from "./statFilters";
import { ServerClock } from "./ServerClock";
import { TasksTable } from "./TasksTable";
import { SleepingTasks } from "./SleepingTasks";
import { TaskCreateModal } from "./TaskCreateModal";
import { LogViewer } from "./LogViewer";
import { SLAReportPanel } from "./SLAReportPanel";
import { UpcomingPanel } from "./UpcomingPanel";
import { isLive, taskRunLabel } from "./taskDisplay";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { useRouter } from "@/app/lib/navigation";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";

// OrchestratorClient — the top-level orchestrator (Operations Center) view. It
// now renders inside the shared unified rail (#169): when signed in, the
// dashboard sits in a two-column shell beside the NavRail, with New Task in the
// rail and Settings / Theme / Sign out relocated into the rail's account menu
// (the standalone header buttons are gone). The signed-out login keeps a slim
// top bar with the theme switch + a cross-link to Chat. Routing, data-fetching,
// SSE, and the dashboard body are unchanged — this is a shell change.

// OrchestratorSlimHeader — the railless top bar (theme switch + cross-link to
// Chat) shown above the pre-dashboard cards. Shared by the signed-out login
// state and the #458 no-access state so the two read identically.
function OrchestratorSlimHeader() {
  return (
    <header className="header page-header" role="banner">
      <div className="ds-app-header">
        <div className="ds-app-header__brand">
          <div className="ds-app-header__text">
            {/* Neutral, not a company name: this bar renders pre-auth on
                white-labeled deployments (BRANDING.md — nothing here may
                hardcode a brand). */}
            <p className="ds-app-header__eyebrow">{tr("Internal")}</p>
            <h1 className="ds-app-header__title">{tr("Background tasks")}</h1>
          </div>
        </div>
        <div className="ds-app-header__actions">
          <ThemeToggle />
          <NavToChat className="btn btn-ghost" />
        </div>
      </div>
    </header>
  );
}

// Top-level dashboard tabs. "tasks" is the legacy Recent Tasks view; the
// admin-only entry (sla) is render-guarded below. Usage and Adoption moved to
// the top-level /analytics view under the account menu.
const DASH_TABS = [
  "tasks",
  "upcoming",
  "sla",
] as const;
type DashTab = (typeof DASH_TABS)[number];

// initialDashboardTab honors a ?tab= deep link (e.g. /orchestrator?tab=adoption,
// linked from the Settings admin pages). Read lazily in the useState
// initializer, the readCallbackBanner pattern — not an effect, which trips
// react-hooks/set-state-in-effect. Safe pre-hydration: the tab row only
// renders after the async session probe, so the seeded value never differs
// from the server-rendered markup; and safe pre-role-probe: the render guard
// falls back to Recent Tasks while (or if) the caller isn't an admin.
function initialDashboardTab(): DashTab {
  if (typeof window === "undefined") return "tasks";
  const want = new URLSearchParams(window.location.search).get("tab");
  return want && (DASH_TABS as readonly string[]).includes(want)
    ? (want as DashTab)
    : "tasks";
}

// initialLinkedTaskId reads a ?task=<id> link: where a task notification (the
// browser push, the email, the webhook's log_url) lands, via the
// /orchestrator/tasks/<id> redirect. Read lazily like initialDashboardTab.
function initialLinkedTaskId(): string | null {
  if (typeof window === "undefined") return null;
  // Lowercased: the server writes a task id in lowercase, so an uppercased
  // link still matches the task that comes back.
  return new URLSearchParams(window.location.search).get("task")?.trim().toLowerCase() || null;
}

// initialNewTask reads the one-shot ?new=1 link and takes it back out of the
// address bar, so a reload shows the board rather than reopening the form.
function initialNewTask(): boolean {
  if (typeof window === "undefined") return false;
  const url = new URL(window.location.href);
  if (url.searchParams.get("new") !== "1") return false;
  url.searchParams.delete("new");
  window.history.replaceState(window.history.state, "", url.pathname + url.search + url.hash);
  return true;
}

// transientLoadError is a failure that says nothing about the task itself: no
// HTTP answer at all (fetch rejects with a TypeError), a rate limit, or a
// server error.
function transientLoadError(err: unknown): boolean {
  if (err instanceof TypeError) return true;
  const status = (err as { status?: unknown } | null)?.status;
  return typeof status === "number" && (status === 429 || status >= 500);
}

// TASK_ID is the shape of a task id (a UUID). A ?task= value of any other
// shape is never fetched: "." or ".." would resolve the request to the task
// list instead of one task.
const TASK_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// dropTaskParam takes ?task= back out of the address bar once the link has
// been handled, so a reload shows the board rather than reopening the task.
// A load that failed only for now (offline, rate-limited, a server error)
// keeps it, so a reload retries the link.
function dropTaskParam() {
  const url = new URL(window.location.href);
  if (!url.searchParams.has("task")) return;
  url.searchParams.delete("task");
  window.history.replaceState(window.history.state, "", url.pathname + url.search + url.hash);
}

function OrchestratorInner({
  magicLinkLoginEnabled,
}: {
  magicLinkLoginEnabled: boolean;
}) {
  const session = useOrchestratorSession();
  const dashboard = useDashboardData(session.signedIn);
  const { servers, loading: serversLoading } = useMcpServers(session.signedIn);
  // The task-create form pre-fills from the live model tiers, and this page is
  // left open for hours. Without a refresh path of its own (the chat shell has
  // one) an admin's tier change would never reach this tab and the next task
  // would be created on the previous default. Same events the chat shell uses;
  // the shared module cache means one fetch serves every consumer on the page.
  useEffect(() => {
    const handle = () => {
      void refreshClientConfig();
    };
    document.addEventListener("visibilitychange", handle);
    window.addEventListener("focus", handle);
    window.addEventListener("online", handle);
    return () => {
      document.removeEventListener("visibilitychange", handle);
      window.removeEventListener("focus", handle);
      window.removeEventListener("online", handle);
    };
  }, []);

  const [statFilter, setStatFilter] = useState<StatFilter | null>(null);
  // ?new=1 (the sidebar's + menu, "New background task", from another page)
  // opens the new-task form with the page.
  const [taskModalOpen, setTaskModalOpen] = useState(initialNewTask);
  const [editTask, setEditTask] = useState<Task | null>(null);
  const [logTask, setLogTask] = useState<Task | null>(null);
  // The viewer gets the dashboard's CURRENT copy of the task, not the snapshot
  // taken on click: nothing else re-synced logTask, so once a run finished the
  // modal stayed in Live activity with no way to the transcript short of
  // closing and reopening. Falls back to the snapshot for a row the current
  // page no longer lists (a filter change, a deleted row), or never listed (a
  // task opened from a link or from History).
  //
  // The one row that does not win is the copy the board still holds from
  // before the open task's run ended (endedRun, set by refreshEndedRun): it
  // reads "running", while logTask is the task fetched after the end. The
  // board replaces its rows only when a list request succeeds, so that row can
  // outlive the run for as long as the list keeps failing. Rows the board
  // loads later were requested after the end (the reload in refreshEndedRun
  // supersedes any older request still in flight), so they win again, and a
  // task that starts running again (a retry, a wake) still goes live.
  const [endedRun, setEndedRun] = useState<{ id: string; board: Task[] } | null>(null);
  const boardRowPredatesEnd =
    !!endedRun && endedRun.id === logTask?.id && endedRun.board === dashboard.tasks;
  const liveLogTask = logTask
    ? ((boardRowPredatesEnd ? undefined : dashboard.tasks.find((t) => t.id === logTask.id)) ??
      logTask)
    : null;
  // A snapshot taken while the run was live still reads "running" after the
  // run ends, so the modal would stay in Live activity for good: the board's
  // poll refreshes only rows on its current page. When the live view reports
  // the end of the run, the task is fetched again by id and replaces the
  // snapshot, unless the modal was closed or moved to another task meanwhile.
  // The board reloads too, so its row and counters catch up now rather than at
  // the next poll. A failed fetch leaves the live view, which already shows how
  // the run ended.
  //
  // The task fetched after the end can be live again: a new run under the same
  // id (a retry, a wake, a recovered lease) is already under way. The live view
  // that watched the old run has stopped listening, so the task's liveRun count
  // moves on and the live view attaches to the new run. Counted per task, so a
  // late answer for a task the modal has left cannot reset another's view.
  const [liveRuns, setLiveRuns] = useState<Record<string, number>>({});
  const refreshEndedRun = (taskId: string) => {
    const boardAtEnd = dashboard.tasks;
    void dashboard.reload();
    orchestratorApi.task(taskId).then(
      (fresh) => {
        setLogTask((current) => (current?.id === taskId ? fresh : current));
        setEndedRun({ id: taskId, board: boardAtEnd });
        if (isLive(fresh.status)) {
          setLiveRuns((runs) => ({ ...runs, [taskId]: (runs[taskId] ?? 0) + 1 }));
        }
      },
      () => {},
    );
  };
  // "Run now" (#1019): the task awaiting the kick-off confirm, and the in-flight
  // guard that keeps a double-click from submitting two runs.
  const [runNowTask, setRunNowTask] = useState<Task | null>(null);
  const [runNowBusy, setRunNowBusy] = useState(false);
  // Stop/cancel from the list (#1152). Stopping was reachable only from inside
  // the Live-activity modal, so a RECURRING job that had not yet fired could
  // not be stopped from anywhere in this UI — even though DELETE /tasks/{id}
  // has always supported it. "Also you can not delete a job in the operation
  // center", 2026-08-13.
  const [stopTask, setStopTask] = useState<Task | null>(null);
  const [stopBusy, setStopBusy] = useState(false);
  // Permanent delete. Distinct from stopping, and the one that was actually
  // missing: cancelling keeps the row, and a kept row keeps its NAME — which is
  // uniquely indexed — so a broken job blocked its own replacement and could
  // not even be renamed (editing is pending/scheduled only). "I can't make new
  // ones if the old ones that don't work are still there."
  const [deleteTask, setDeleteTask] = useState<Task | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const { showToast } = useToast();
  const [sidebarOpen, setSidebarOpen] = useState(false);

  // A task link opens that task's log once the session is known. The task is
  // fetched by id rather than looked up on the board, because the board's
  // current page need not list it. A task that cannot be loaded (deleted, not
  // visible to this account, or not a task id at all) says so instead of
  // opening nothing, and a row the user opened meanwhile is left open.
  const [linkedTaskId, setLinkedTaskId] = useState<string | null>(initialLinkedTaskId);
  useEffect(() => {
    if (!session.signedIn || !linkedTaskId) return;
    let stale = false;
    const load = TASK_ID.test(linkedTaskId)
      ? orchestratorApi.task(linkedTaskId)
      : Promise.reject(new Error(tr("not a task id")));
    load
      .then((task) => {
        if (task.id.toLowerCase() !== linkedTaskId) throw new Error(tr("a different task came back"));
        if (!stale) setLogTask((current) => current ?? task);
      })
      .then(
        () => true,
        (err: unknown) => {
          if (stale) return true;
          if (transientLoadError(err)) {
            showToast(tr("That task could not be loaded just now. Reload the page to try again."), "error");
            return false;
          }
          showToast(
            tr("That task could not be opened. It may have been deleted, or it is not visible to you."),
            "error",
          );
          return true;
        },
      )
      .then((handled) => {
        if (stale) return;
        if (handled) dropTaskParam();
        setLinkedTaskId(null);
      });
    return () => {
      stale = true;
    };
  }, [session.signedIn, linkedTaskId, showToast]);

  // runNow resubmits the task as a fresh one-off run that starts immediately
  // (POST /tasks/{id}/rerun). The source is untouched — a recurring job keeps
  // its cron and still fires on its next tick — so this is "kick it off now",
  // not "reschedule it".
  const runNow = async (task: Task) => {
    if (runNowBusy) return;
    setRunNowBusy(true);
    try {
      const created = await orchestratorApi.rerunTask(task.id);
      showToast(
        tr("Started run {0}… from this task", [created.id.slice(0, 8)]),
        "success",
      );
      setRunNowTask(null);
      void dashboard.reload();
    } catch (err) {
      showToast(
        tr("Run now failed: {0}", [errorMessage(err, tr("unknown error"))]),
        "error",
      );
    } finally {
      setRunNowBusy(false);
    }
  };
  // stop cancels the task: a live run halts at the governed loop's next
  // checkpoint, and a recurring job that has not fired stops recurring. The
  // server records who stopped it (#508), so this stays auditable.
  const stop = async (task: Task) => {
    if (stopBusy) return;
    setStopBusy(true);
    try {
      await orchestratorApi.cancelTask(task.id);
      showToast(tr("Stopped {0}", [taskRunLabel(task)]), "success");
      setStopTask(null);
      void dashboard.reload();
    } catch (err) {
      showToast(
        tr("Stop failed: {0}", [errorMessage(err, tr("unknown error"))]),
        "error",
      );
    } finally {
      setStopBusy(false);
    }
  };
  const remove = async (task: Task) => {
    if (deleteBusy) return;
    setDeleteBusy(true);
    try {
      await orchestratorApi.deleteTask(task.id);
      showToast(tr("Deleted {0}", [taskRunLabel(task)]), "success");
      setDeleteTask(null);
      // The modal may be showing the row that just stopped existing.
      setLogTask((current) => (current?.id === task.id ? null : current));
      void dashboard.reload();
    } catch (err) {
      showToast(
        tr("Delete failed: {0}", [errorMessage(err, tr("unknown error"))]),
        "error",
      );
    } finally {
      setDeleteBusy(false);
    }
  };
  // Desktop rail collapse + ≤900px auto-collapse/overlay (shared shell).
  const railCollapse = useRailCollapse();
  const router = useRouter();
  useEffect(() => {
    if (typeof window === "undefined" || session.role !== "admin") return;
    const want = new URLSearchParams(window.location.search).get("tab");
    if (want === "usage" || want === "adoption") {
      router.replace(`/analytics?tab=${want}`);
    }
  }, [router, session.role]);
  // Top-level dashboard tab (#274): defaults to Recent Tasks (the existing
  // dashboard shape) unless a ?tab= deep link picks another view.
  const [tab, setTab] = useState<DashTab>(initialDashboardTab);
  // The admin-only tab (sla) clamps to Recent Tasks for a non-admin.
  const effectiveTab: DashTab =
    session.role !== "admin" && tab === "sla" ? "tasks" : tab;
  const tabsRef = useRef<HTMLDivElement | null>(null);
  // switchTab pins the tab row to the top of the scroll container when the
  // user had scrolled: the new tab then starts at its beginning instead of
  // the scroller clamping to the page top when the outgoing (taller) content
  // unmounts — the "jumps to the top" bug on phones.
  const switchTab = (next: typeof tab) => {
    setTab(next);
    // Mirror the tab into the URL (?tab=), the same key initialDashboardTab
    // reads, so a reload or a shared link lands on the view the user was on.
    // replaceState, not a router push: switching tabs is not navigation the
    // back button should retrace.
    if (typeof window !== "undefined") {
      const url = new URL(window.location.href);
      if (next === "tasks") url.searchParams.delete("tab");
      else url.searchParams.set("tab", next);
      window.history.replaceState(window.history.state, "", url);
    }
    // Pin after React commits the swapped panel (rAF): pinning against the
    // OLD layout would be undone when the taller outgoing content unmounts
    // and the scroller clamps.
    requestAnimationFrame(() => {
      const bar = tabsRef.current;
      const scroller = bar?.closest(".overflow-y-auto");
      if (!bar || !(scroller instanceof HTMLElement)) return;
      if (scroller.scrollTop <= 1) return; // already at the top — don't move
      const delta =
        bar.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
      scroller.scrollTop = Math.max(0, scroller.scrollTop + delta - 8);
    });
  };

  // #458 symptom 2: the SLA tab + panel are admin-only. role may be absent (an
  // admin-API-key principal carries no role) — treat absent as non-admin for
  // gating, so a non-admin can never reach the SLA report even via stale state.
  const isAdmin = session.role === "admin";
  // A readonly Operations Center user may look but not touch: the orchestrator
  // refuses every mutating request from that role with 403 ("insufficient
  // role: a readonly user cannot modify resources"), so every control that
  // would only earn that 403 — New task, edit, run now, stop, delete,
  // resubmit, wake — is hidden rather than left to fail. Only an explicit
  // "readonly" hides them: an admin-API-key principal carries no role and
  // keeps its controls. The server stays the real gate; this is the
  // affordance.
  const readOnly = session.role === "readonly";

  const applyStatFilter = (filter: StatFilter) => {
    if (statFilter === filter) {
      setStatFilter(null);
      dashboard.clearFilters();
      return;
    }
    setStatFilter(filter);
    // The mapping lives in statFilters.ts so it can be tested: a counter and its
    // own filter disagreeing is exactly the defect that shipped here once.
    dashboard.setFilters(statFilterSelection(filter));
  };

  // Initial probe pending — keep the bare loading card (no rail yet).
  if (!session.ready) {
    return (
      <div className="container">
        <div className="loading" data-testid="orchestrator-loading">
          <p>{tr("Loading…")}</p>
        </div>
      </div>
    );
  }

  // Probe failed with a non-auth verdict (5xx/network): the backend — or the
  // chat DB behind its fail-closed session-epoch check — is down, and the
  // visitor's session may be perfectly valid. Rendering the login card here
  // would invite credentials mid-incident, so show a retry notice instead —
  // the orchestrator's analogue of chat's backendUnreachable card
  // (chat-experience.tsx / bootstrapFailure.ts).
  if (session.unreachable) {
    return (
      <div className="container">
        <OrchestratorSlimHeader />
        <Card
          className="auth-section"
          role="region"
          aria-label={tr("Server unreachable")}
        >
          <div className="auth-fields stack-form">
            <h2>{tr("Can't reach the server")}</h2>
            <p className="caption" data-testid="orchestrator-unreachable">
              {tr("The background-tasks server didn't answer — it may be restarting. Your sign-in state is untouched; try again in a moment.")}
            </p>
            <Button
              type="button"
              className="btn btn-primary"
              onClick={() => window.location.reload()}
            >
              {tr("Retry")}
            </Button>
          </div>
        </Card>
      </div>
    );
  }

  // Signed out — slim top bar (theme + cross-link) above the login card; no rail.
  // #458: a chat-signed-in visitor whose identity isn't provisioned here
  // (/me → 403 not_a_member, session.noAccess) gets a dead-end card. The moc
  // username/password form that used to sit under that notice is gone — cookie
  // / OIDC is the only operator path. A genuinely signed-out visitor (401)
  // gets the Elcano-email (or Chat) handoff.
  if (!session.signedIn) {
    return (
      <div className="container">
        <OrchestratorSlimHeader />
        {session.noAccess ? (
          <Card className="auth-section" role="region" aria-label={tr("No access")}>
            <div className="auth-fields stack-form">
              <h2>{tr("No access")}</h2>
              <p className="caption" data-testid="orchestrator-no-access">
                {tr("You're signed in, but that identity isn't provisioned for background tasks. Ask an administrator to provision your account.")}
              </p>
              <Button
                type="button"
                variant="ghost"
                className="btn btn-ghost"
                data-testid="orchestrator-no-access-signout"
                onClick={() => void signOutAfter(session.logout())}
              >
                {tr("Sign out")}
              </Button>
            </div>
          </Card>
        ) : (
          <OrchestratorLogin magicLinkLoginEnabled={magicLinkLoginEnabled} />
        )}
      </div>
    );
  }

  // Signed in — the unified two-column shell: rail + main dashboard.
  return (
    <div
      // Transparent shell: the app-wide --gradient-bg on <body> (globals.css)
      // is the one page background shared with the chat view.
      className="grid h-[100dvh] grid-cols-[minmax(0,1fr)] overflow-hidden text-[var(--color-text-primary)] sm:grid-cols-[auto_minmax(0,1fr)]"
    >
      <AppSidebar
        activeView="orchestrator"
        opsCount={dashboard.stats?.running_tasks}
        sidebarOpen={sidebarOpen}
        setSidebarOpen={setSidebarOpen}
        collapse={railCollapse}
        // Clear the orchestrator's own state best-effort, then sign out
        // the same way every other surface does: a top-level POST that
        // ends Fleet's session and, for central-Auth sessions, Auth's too.
        onSignOut={() => void signOutAfter(session.logout())}
        // The + menu's "New background task" opens this page's own form
        // (not offered to a read-only account, as the button was not).
        onNewTask={readOnly ? null : () => setTaskModalOpen(true)}
      />

      <main className="flex min-h-0 flex-col overflow-hidden">
        <PageTopBar
          title={tr("Background tasks")}
          onMenu={() => setSidebarOpen(true)}
          actions={
            /* The page's one primary action, in its header at every width.
               It used to sit in the sidebar on this page; the sidebar is now
               the same on every page (its + menu offers "New background
               task" too), so the button lives with the page it belongs to. */
            readOnly ? undefined : (
              <TopBarButton
                icon="plus"
                label={tr("New task")}
                data-testid="new-task-btn"
                onClick={() => setTaskModalOpen(true)}
              />
            )
          }
        />

        <div className="min-h-0 flex-1 overflow-y-auto">
          <div className="container">
            <div
              className="dashboard-content visible"
              data-testid="orchestrator-dashboard"
            >
              <div className="dashboard-status-row">
                <ServerClock />
              </div>
              <StatsGrid
                stats={dashboard.stats}
                error={dashboard.statsError}
                activeFilter={statFilter}
                onFilter={applyStatFilter}
              />

              <Tabs
                value={effectiveTab}
                onValueChange={(v) => switchTab(v as DashTab)}
                className="gap-0"
              >
                <TabsList
                  ref={tabsRef}
                  variant="line"
                  className="dashboard-tabs w-full justify-start"
                  aria-label={tr("Background tasks view")}
                >
                  <TabsTrigger
                    value="tasks"
                    className={`tab-btn${effectiveTab === "tasks" ? " tab-btn-active" : ""}`}
                  >
                    {tr("Recent Tasks")}
                  </TabsTrigger>
                  <TabsTrigger
                    value="upcoming"
                    className={`tab-btn${effectiveTab === "upcoming" ? " tab-btn-active" : ""}`}
                  >
                    {tr("Upcoming")}
                  </TabsTrigger>
                  {/* #458 symptom 2: only admins see the SLA tab. The render guard
                      below mirrors this — a non-admin holding a stale tab === "sla"
                      still falls back to the tasks view. */}
                  {isAdmin ? (
                    <TabsTrigger
                      value="sla"
                      className={`tab-btn${effectiveTab === "sla" ? " tab-btn-active" : ""}`}
                    >
                      {tr("SLA")}
                    </TabsTrigger>
                  ) : null}
                  {/* Usage/spend analytics (#601) is admin-only like SLA: the
                      report is global across all principals. */}
                </TabsList>

                {/* The tab-panel wrapper keeps a floor under the content: when a
                    tab switches, the incoming panel briefly renders a tiny
                    loading state, and without the floor the page's height
                    collapses under the scroll position — the browser clamps to
                    the top, which reads as a jarring jump on phones. */}
                <div className="dashboard-tab-panel">
                  <TabsContent value="upcoming">
                    <UpcomingPanel />
                  </TabsContent>
                  {isAdmin ? (
                    <TabsContent value="sla">
                      <SLAReportPanel />
                    </TabsContent>
                  ) : null}
                  <TabsContent value="tasks">
                    <SleepingTasks
                      onOpen={setLogTask}
                      refreshKey={dashboard.refreshNonce}
                    />
                    <TasksTable
                      tasks={dashboard.tasks}
                      total={dashboard.total}
                      page={dashboard.page}
                      pageSize={dashboard.pageSize}
                      filters={dashboard.filters}
                      tagOptions={dashboard.tagOptions}
                      onFilters={dashboard.setFilters}
                      onClearFilters={dashboard.clearFilters}
                      onPage={dashboard.setPage}
                      onPageSize={dashboard.setPageSize}
                      onOpenLogs={setLogTask}
                      loading={dashboard.loading}
                      error={dashboard.error}
                      onRetry={() => void dashboard.reload()}
                      onEdit={readOnly ? undefined : setEditTask}
                      onRunNow={readOnly ? undefined : setRunNowTask}
                      onStop={readOnly ? undefined : setStopTask}
                      onDelete={readOnly ? undefined : setDeleteTask}
                    />
                    {/* Only the task list auto-refreshes (useDashboardData); the
                    other tabs fetch once and carry their own Refresh button,
                    so the note is true only here. */}
                    <p className="refresh-note">
                      {tCount(dashboard.refreshSeconds, "Auto-refresh every second", "Auto-refresh every {0} seconds")}
                    </p>
                  </TabsContent>
                </div>
              </Tabs>
            </div>
          </div>
        </div>
      </main>

      <TaskCreateModal
        key={editTask ? `edit-${editTask.id}` : "create"}
        // A read-only account that followed a ?new=1 link gets no form.
        open={(taskModalOpen && !readOnly) || !!editTask}
        servers={servers}
        serversLoading={serversLoading}
        onClose={() => {
          setTaskModalOpen(false);
          setEditTask(null);
        }}
        onCreated={() => void dashboard.reload()}
        editTask={editTask}
        onUpdated={() => void dashboard.reload()}
      />
      {/* Run-now confirm: the row action sits next to a click target that
          opens the log viewer, and a run costs real model spend — so the
          kick-off is confirmed, and the copy states plainly that the source's
          own schedule is left alone. */}
      <ConfirmDialog
        open={!!runNowTask}
        title={tr("Run now")}
        message={
          runNowTask
            ? tr("Start a run of \"{0}\" right now?{1}", [taskRunLabel(runNowTask), runNowTask.recurrence
                  ? tr(" This is a one-off copy — the task keeps its schedule and still runs at its next scheduled time.")
                  : runNowTask.scheduled_for
                    ? tr(" This is a one-off copy — the task stays scheduled and will still run at its scheduled time.")
                    : ""])
            : ""
        }
        confirmLabel={runNowBusy ? tr("Starting…") : tr("Run now")}
        busy={runNowBusy}
        onConfirm={() => {
          if (runNowTask) void runNow(runNowTask);
        }}
        onCancel={() => {
          if (!runNowBusy) setRunNowTask(null);
        }}
      />
      {/* Stopping is not undoable and, for a recurring job, ends the schedule —
          so the copy says which of those two things is about to happen rather
          than asking "are you sure". */}
      <ConfirmDialog
        open={!!stopTask}
        title={stopTask?.recurrence ? tr("Stop this schedule for good?") : tr("Stop this task?")}
        message={
          stopTask
            ? stopTask.recurrence
              ? tr("\"{0}\" won't run again. If it is running now, that run stops at its next checkpoint too. To bring it back later, create a new task.", [taskRunLabel(stopTask)])
              : stopTask.status === "pending" || stopTask.status === "scheduled"
                ? tr("\"{0}\" hasn't started yet, so it is cancelled and won't run.", [taskRunLabel(stopTask)])
                : tr("\"{0}\" stops at its next checkpoint. Anything it has done so far is kept.", [taskRunLabel(stopTask)])
            : ""
        }
        confirmLabel={
          stopBusy ? tr("Stopping…") : stopTask?.recurrence ? tr("Stop schedule") : tr("Stop task")
        }
        busy={stopBusy}
        onConfirm={() => {
          if (stopTask) void stop(stopTask);
        }}
        onCancel={() => {
          if (!stopBusy) setStopTask(null);
        }}
      />
      {/* Permanent and not undoable, so the copy says what is destroyed AND
          what it buys — freeing the name is the whole reason someone is here. */}
      <ConfirmDialog
        open={!!deleteTask}
        title={tr("Delete task")}
        message={
          deleteTask
            ? tr("Permanently delete \"{0}\" and its run history? This cannot be undone.{1}", [taskRunLabel(deleteTask), deleteTask.name
                  ? tr(" The name \"{0}\" becomes available again.", [deleteTask.name])
                  : ""])
            : ""
        }
        confirmLabel={deleteBusy ? tr("Deleting…") : tr("Delete")}
        busy={deleteBusy}
        onConfirm={() => {
          if (deleteTask) void remove(deleteTask);
        }}
        onCancel={() => {
          if (!deleteBusy) setDeleteTask(null);
        }}
      />
      <LogViewer
        task={liveLogTask}
        onClose={() => setLogTask(null)}
        canStop={
          !readOnly &&
          (isAdmin ||
            (!!session.username &&
              logTask?.created_by_username === session.username))
        }
        readOnly={readOnly}
        onResubmitted={() => void dashboard.reload()}
        onEdit={
          readOnly
            ? undefined
            : (t) => {
                setLogTask(null);
                setEditTask(t);
              }
        }
        onSelectTask={setLogTask}
        onDelete={readOnly ? undefined : setDeleteTask}
        onRunEnded={refreshEndedRun}
        liveRun={liveLogTask ? (liveRuns[liveLogTask.id] ?? 0) : 0}
      />
    </div>
  );
}

export function OrchestratorClient({
  magicLinkLoginEnabled,
}: {
  magicLinkLoginEnabled: boolean;
}) {
  // Only the open tab's panel is mounted, so a choice made on a tab (the SLA
  // window, the Upcoming week paged to) lives in the page's memory instead
  // (usePageMemory): it is still there when the tab opens again, and a reload
  // or leaving the page starts from the defaults. The task list's filters
  // live in useDashboardData, above the tabs, and need none.
  return (
    <ToastProvider>
      <PageMemoryProvider>
        <OrchestratorInner magicLinkLoginEnabled={magicLinkLoginEnabled} />
      </PageMemoryProvider>
    </ToastProvider>
  );
}

export default OrchestratorClient;
