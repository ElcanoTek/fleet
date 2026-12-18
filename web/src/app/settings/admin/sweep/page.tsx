import { responseErrorText } from "@/app/lib/responseError";
import { useCallback, useEffect, useMemo, useState } from "react";
import { t as tr } from "@/app/lib/i18n";
import { useRouter } from "@/app/lib/navigation";
import { formatCredits } from "@/app/shared/lib/credits";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { NoticeBanner } from "@/app/shared/ui/NoticeBanner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { cn } from "@/lib/utils";

import { AdminGateFallback } from "../../AdminGateFallback";
import { SETTINGS_INPUT } from "../../ui/atoms";
import { AdminStats, SetSection, type AdminStat } from "../../ui/panels";
import { useIsAdmin } from "../../useIsAdmin";
import { sendJSON } from "../chats/api";
import { formatAgo } from "../lib";

export type SweepSignal = {
  code: string;
  severity: "high" | "medium" | "low";
  detail: string;
};

export type SweepCandidate = {
  kind: "patrol" | "task";
  id: string;
  conversation_id?: string;
  title: string;
  owner_email: string;
  schedule: string;
  status: string;
  runs_window: number;
  bad_runs_window: number;
  pending_approvals: number;
  spend_usd: number;
  last_run_at: number;
  last_human_at: number;
  severity: "high" | "medium" | "low" | "ok";
  signals: SweepSignal[];
  suggested_reason?: string;
  suggested_note?: string;
};

export type SweepReport = {
  generated_at: number;
  lookback_days: number;
  total_active_patrols: number;
  total_active_tasks: number;
  flagged_count: number;
  flagged_spend_usd: number;
  candidates: SweepCandidate[];
};

type SweepPauseItemResult = {
  kind: string;
  id: string;
  title?: string;
  owner_email?: string;
  paused: boolean;
  already_paused?: boolean;
  note_pinned?: boolean;
  cancelled_runs?: number;
  error?: string;
};

type SweepPauseResult = {
  paused_count: number;
  failed_count: number;
  results: SweepPauseItemResult[];
};

const DEFAULT_PAUSE_REASON =
  "Paused during dead-task sweep to stop unused or failing runs from burning credits";

const DEFAULT_PAUSE_NOTE =
  "We politely paused this scheduled patrol to protect your workspace usage. " +
  "Inactive, duplicate, or repeatedly failing patrols still consume your credits and usage limits, " +
  "and exceeding your limit may result in overage charges. " +
  "You can resume it anytime from the Patrol bar if you still need it, or reach out if you would like help updating its instructions or schedule.";

function itemKey(c: Pick<SweepCandidate, "kind" | "id">): string {
  return `${c.kind}:${c.id}`;
}

function severityBadgeVariant(sev: SweepCandidate["severity"]): "destructive" | "secondary" | "outline" {
  switch (sev) {
    case "high":
      return "destructive";
    case "medium":
      return "secondary";
    default:
      return "outline";
  }
}

export default function AdminSweepPage() {
  const router = useRouter();
  const admin = useIsAdmin();

  const [days, setDays] = useState(14);
  const [kindFilter, setKindFilter] = useState<"" | "patrol" | "task">("");
  const [includeHealthy, setIncludeHealthy] = useState(false);
  const [refreshTick, setRefreshTick] = useState(0);

  const [report, setReport] = useState<SweepReport | null>(null);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState<string | null>(null);

  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  const [reason, setReason] = useState(DEFAULT_PAUSE_REASON);
  const [pinNote, setPinNote] = useState(true);
  const [noteText, setNoteText] = useState(DEFAULT_PAUSE_NOTE);
  const [pausing, setPausing] = useState(false);
  const [pauseFeedback, setPauseFeedback] = useState<{ text: string; error: boolean } | null>(null);

  useEffect(() => {
    if (admin === "member") router.replace("/settings");
  }, [admin, router]);

  const reloadSweep = useCallback(() => {
    setLoading(true);
    setErr(null);
    setRefreshTick((t) => t + 1);
  }, []);

  useEffect(() => {
    if (admin !== "admin") return;
    let cancelled = false;
    const qs = new URLSearchParams({ days: String(days) });
    if (kindFilter) qs.set("kind", kindFilter);
    if (includeHealthy) qs.set("include_healthy", "1");
    void fetch(`/api/admin/sweep?${qs.toString()}`)
      .then(async (res) => {
        if (!res.ok) {
          throw new Error(await responseErrorText(res, tr("Could not load dead-task sweep")));
        }
        return (await res.json()) as SweepReport;
      })
      .then((data) => {
        if (cancelled) return;
        setReport(data);
        setErr(null);
        const valid = new Set(data.candidates.map(itemKey));
        setSelected((prev) => {
          const next = new Set<string>();
          for (const k of prev) {
            if (valid.has(k)) next.add(k);
          }
          return next;
        });
      })
      .catch((e) => {
        if (cancelled) return;
        setErr(errorMessage(e, tr("Could not load dead-task sweep")));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [admin, days, kindFilter, includeHealthy, refreshTick]);

  const candidates = useMemo(() => report?.candidates ?? [], [report]);
  const selectedCandidates = useMemo(
    () => candidates.filter((c) => selected.has(itemKey(c))),
    [candidates, selected],
  );
  const hasSelectedPatrol = selectedCandidates.some((c) => c.kind === "patrol");

  const stats: AdminStat[] = useMemo(() => {
    if (!report) return [];
    return [
      { title: tr("Active patrols"), value: String(report.total_active_patrols) },
      { title: tr("Active recurring tasks"), value: String(report.total_active_tasks) },
      {
        title: tr("Flagged items"),
        value: String(report.flagged_count),
        sub: tr("{0}-day window", [report.lookback_days]),
      },
      {
        title: tr("Flagged spend"),
        value: formatCredits(report.flagged_spend_usd, 2),
        sub: tr("across flagged patrols"),
      },
    ];
  }, [report]);

  if (admin !== "admin") {
    return <AdminGateFallback state={admin} />;
  }

  const toggleOne = (c: SweepCandidate) => {
    const k = itemKey(c);
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(k)) next.delete(k);
      else next.add(k);
      return next;
    });
  };

  const selectAllFlagged = () => {
    const flagged = candidates.filter((c) => (c.signals?.length ?? 0) > 0).map(itemKey);
    setSelected(new Set(flagged));
  };

  const clearSelection = () => setSelected(new Set());

  const runPause = async (items: SweepCandidate[], customReason?: string, customNote?: string) => {
    if (items.length === 0) return;
    const useReason = (customReason ?? reason).trim();
    if (!useReason) {
      setPauseFeedback({ text: tr("Enter a reason before pausing."), error: true });
      return;
    }
    setPausing(true);
    setPauseFeedback(null);
    try {
      const BATCH_SIZE = 100;
      let totalPaused = 0;
      let totalFailed = 0;
      let totalPinned = 0;
      for (let i = 0; i < items.length; i += BATCH_SIZE) {
        const chunk = items.slice(i, i + BATCH_SIZE);
        const res = await sendJSON<SweepPauseResult>("/api/admin/sweep/pause", "POST", {
          items: chunk.map((c) => ({ kind: c.kind, id: c.id })),
          reason: useReason,
          pin_note: pinNote,
          note_text: pinNote ? (customNote ?? noteText).trim() : "",
        });
        if (res) {
          totalPaused += res.paused_count;
          totalFailed += res.failed_count;
          totalPinned += res.results.filter((r) => r.note_pinned).length;
        }
      }
      // A sentence per count, each agreeing with its own.
      const msg = [
        totalPaused === 1 ? tr("Paused 1 item.") : tr("Paused {0} items.", [totalPaused]),
        totalFailed === 0 ? "" : totalFailed === 1 ? tr("1 could not be paused.") : tr("{0} could not be paused.", [totalFailed]),
        totalPinned === 0 ? "" : totalPinned === 1 ? tr("Pinned 1 note.") : tr("Pinned {0} notes.", [totalPinned]),
      ].filter(Boolean).join(" ");
      setPauseFeedback({ text: msg, error: totalFailed > 0 });
      setSelected(new Set());
      reloadSweep();
    } catch (e) {
      setPauseFeedback({
        text: errorMessage(e, tr("Failed to pause selected items.")),
        error: true,
      });
    } finally {
      setPausing(false);
    }
  };

  return (
    <div className="grid gap-6" data-testid="admin-sweep-page">
      <SetSection
        title={tr("Task & patrol sweep")}
        intro={tr(
          "Detect failing, approval-blocked, duplicate, or high-burn unattended patrols and recurring tasks, then pause them politely with a usage-limit note.",
        )}
      >
        {stats.length > 0 ? <AdminStats items={stats} /> : null}

        <div className="mt-4 flex flex-col gap-3 sm:flex-row sm:flex-wrap sm:items-center">
          <div className="flex flex-wrap items-center gap-3">
            <label className="flex items-center gap-1.5 text-[0.8rem] text-[var(--color-text-secondary)]">
              <span>{tr("Lookback")}</span>
              <select
                aria-label={tr("Lookback window")}
                className={cn(SETTINGS_INPUT, "w-auto py-1")}
                value={days}
                onChange={(e) => setDays(Number(e.target.value))}
              >
                <option value={7}>{tr("7 days")}</option>
                <option value={14}>{tr("14 days")}</option>
                <option value={30}>{tr("30 days")}</option>
              </select>
            </label>

            <label className="flex items-center gap-1.5 text-[0.8rem] text-[var(--color-text-secondary)]">
              <span>{tr("Type")}</span>
              <select
                aria-label={tr("Item type")}
                className={cn(SETTINGS_INPUT, "w-auto py-1")}
                value={kindFilter}
                onChange={(e) => setKindFilter(e.target.value as "" | "patrol" | "task")}
              >
                <option value="">{tr("All\u0004types")}</option>
                <option value="patrol">{tr("Patrols")}</option>
                <option value="task">{tr("Recurring tasks")}</option>
              </select>
            </label>

            <label className="flex cursor-pointer items-center gap-2 text-[0.8rem] text-[var(--color-text-secondary)]">
              <Checkbox
                checked={includeHealthy}
                onCheckedChange={(v) => setIncludeHealthy(Boolean(v))}
              />
              <span>{tr("Show healthy")}</span>
            </label>
          </div>

          <div className="flex flex-wrap items-center gap-2 sm:ml-auto">
            {candidates.some((c) => (c.signals?.length ?? 0) > 0) ? (
              <Button type="button" variant="outline" size="sm" onClick={selectAllFlagged}>
                {tr("Select all flagged")}
              </Button>
            ) : null}
            {selected.size > 0 ? (
              <Button type="button" variant="ghost" size="sm" onClick={clearSelection}>
                {tr("Clear ({0})", [selected.size])}
              </Button>
            ) : null}
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={loading}
              onClick={reloadSweep}
            >
              {loading ? tr("Scanning…") : tr("Run sweep")}
            </Button>
          </div>
        </div>

        {err ? (
          <NoticeBanner tone="danger" className="mt-4">
            {err}
          </NoticeBanner>
        ) : null}

        {pauseFeedback ? (
          <NoticeBanner tone={pauseFeedback.error ? "danger" : "success"} className="mt-4">
            {pauseFeedback.text}
          </NoticeBanner>
        ) : null}

        <div className="mt-4">
          {loading && !report ? (
            <div className="rounded-md border border-[var(--color-border)] bg-[var(--color-surface-1)] p-4">
              <p className="m-0 text-sm text-[var(--color-text-muted)]">
                {tr("Scanning patrols and recurring tasks…")}
              </p>
            </div>
          ) : candidates.length === 0 ? (
            <div className="rounded-md border border-[var(--color-border)] bg-[var(--color-surface-1)] p-4">
              <p className="m-0 text-sm text-[var(--color-text-muted)]">
                {/* never-one: the window is 7, 14 or 30 days. */}
                {tr(
                  "No dead, failing, or high-burn patrols or recurring tasks found in the last {0} days.",
                  [days],
                )}
              </p>
            </div>
          ) : (
            <>
              {/* Mobile card layout: stacks signals cleanly above action buttons so nothing overlaps on narrow viewports. */}
              <div className="grid gap-3 md:hidden" data-testid="admin-sweep-cards">
                {candidates.map((c) => {
                  const k = itemKey(c);
                  const isChecked = selected.has(k);
                  return (
                    <div
                      key={k}
                      data-testid="admin-sweep-card"
                      className="rounded-md border border-[var(--color-border)] bg-[var(--color-surface-1)] p-3.5"
                    >
                      <div className="flex items-start justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <Checkbox
                            aria-label={tr("Select {0}", [c.title])}
                            checked={isChecked}
                            onCheckedChange={() => toggleOne(c)}
                          />
                          <Badge variant={severityBadgeVariant(c.severity)}>
                            {c.severity.toUpperCase()}
                          </Badge>
                          <Badge variant="outline" className="text-[0.65rem]">
                            {c.kind === "patrol" ? tr("Patrol") : tr("Task")}
                          </Badge>
                        </div>
                        {c.kind === "patrol" ? (
                          <span className="shrink-0 font-mono text-[0.8rem] font-medium text-[var(--color-text-primary)]">
                            {formatCredits(c.spend_usd, 2)}
                          </span>
                        ) : null}
                      </div>

                      <div className="mt-2.5 min-w-0 space-y-1">
                        <div className="break-words text-[0.9rem] font-medium leading-snug text-[var(--color-text-primary)]">
                          {c.title}
                        </div>
                        <div className="break-all text-[0.78rem] text-[var(--color-text-secondary)]">
                          {c.owner_email || "—"}
                        </div>
                        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[0.72rem] text-[var(--color-text-muted)]">
                          <span className="break-words">{c.schedule}</span>
                          {c.last_run_at ? (
                            <span>· {tr("last {0}", [formatAgo(c.last_run_at)])}</span>
                          ) : null}
                          <span>
                            · {tr("Runs / bad")}: {c.runs_window} / {c.bad_runs_window}
                          </span>
                        </div>
                      </div>

                      <div className="mt-2.5 rounded bg-[var(--color-overlay-soft)] p-2.5 text-[0.75rem] text-[var(--color-text-secondary)]">
                        {c.signals && c.signals.length > 0 ? (
                          <ul className="m-0 list-none space-y-1 p-0">
                            {c.signals.map((sig, idx) => (
                              <li key={`${sig.code}-${idx}`} className="break-words">
                                <span className="font-medium text-[var(--color-text-primary)]">
                                  {sig.code}:
                                </span>{" "}
                                {sig.detail}
                              </li>
                            ))}
                          </ul>
                        ) : (
                          <span className="text-[var(--color-text-muted)]">{tr("Healthy")}</span>
                        )}
                      </div>

                      <div className="mt-3 flex flex-wrap items-center justify-end gap-2 border-t border-[var(--color-border)] pt-2.5">
                        {c.kind === "patrol" && c.conversation_id ? (
                          <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            onClick={() =>
                              router.push(
                                `/settings/admin/chats?chat=${encodeURIComponent(c.conversation_id ?? "")}`,
                              )
                            }
                          >
                            {tr("Inspect")}
                          </Button>
                        ) : null}
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          disabled={pausing}
                          onClick={() =>
                            void runPause(
                              [c],
                              c.suggested_reason || reason,
                              c.suggested_note || noteText,
                            )
                          }
                        >
                          {tr("Pause")}
                        </Button>
                      </div>
                    </div>
                  );
                })}
              </div>

              {/* Desktop table layout: Signals and Item cells wrap cleanly (overriding TableCell's whitespace-nowrap). */}
              <div className="hidden md:block">
                <Table
                  data-testid="admin-sweep-table"
                  scrollLabel={tr("Task & patrol sweep")}
                  containerClassName="bg-[var(--color-surface-1)]"
                >
                  <TableHeader>
                    <TableRow>
                      <TableHead className="w-8" />
                      <TableHead>{tr("Severity")}</TableHead>
                      <TableHead>{tr("Item")}</TableHead>
                      <TableHead>{tr("Owner")}</TableHead>
                      <TableHead>{tr("Runs / bad")}</TableHead>
                      <TableHead>{tr("Spend")}</TableHead>
                      <TableHead>{tr("Signals")}</TableHead>
                      <TableHead className="text-right">{tr("Actions")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {candidates.map((c) => {
                      const k = itemKey(c);
                      const isChecked = selected.has(k);
                      return (
                        <TableRow key={k} data-testid="admin-sweep-row">
                          <TableCell className="align-top">
                            <Checkbox
                              aria-label={tr("Select {0}", [c.title])}
                              checked={isChecked}
                              onCheckedChange={() => toggleOne(c)}
                            />
                          </TableCell>
                          <TableCell className="align-top">
                            <Badge variant={severityBadgeVariant(c.severity)}>
                              {c.severity.toUpperCase()}
                            </Badge>
                          </TableCell>
                          <TableCell className="min-w-[180px] max-w-[260px] align-top whitespace-normal">
                            <div className="flex items-start gap-1.5">
                              <Badge variant="outline" className="mt-0.5 shrink-0 text-[0.65rem]">
                                {c.kind === "patrol" ? tr("Patrol") : tr("Task")}
                              </Badge>
                              <span className="line-clamp-2 break-words font-medium text-[var(--color-text-primary)]">
                                {c.title}
                              </span>
                            </div>
                            <div className="mt-0.5 break-words font-mono text-[0.7rem] text-[var(--color-text-muted)]">
                              {c.schedule}
                              {c.last_run_at ? ` · ${tr("last {0}", [formatAgo(c.last_run_at)])}` : ""}
                            </div>
                          </TableCell>
                          {/* The whole address, wrapped: a tooltip never
                              shows on a touch screen (#2102 QA, FU-38). */}
                          <TableCell className="max-w-[180px] align-top whitespace-normal text-[0.8rem] text-[var(--color-text-secondary)] [overflow-wrap:anywhere]">
                            {c.owner_email || "—"}
                          </TableCell>
                          <TableCell className="align-top font-mono text-[0.8rem]">
                            {c.runs_window} / {c.bad_runs_window}
                          </TableCell>
                          <TableCell className="align-top font-mono text-[0.8rem]">
                            {c.kind === "patrol" ? formatCredits(c.spend_usd, 2) : "—"}
                          </TableCell>
                          <TableCell
                            className="min-w-[220px] max-w-[340px] align-top whitespace-normal break-words"
                            data-testid="admin-sweep-signals-cell"
                          >
                            {c.signals && c.signals.length > 0 ? (
                              <ul className="m-0 list-none space-y-1 p-0 text-[0.75rem] text-[var(--color-text-secondary)]">
                                {c.signals.map((sig, idx) => (
                                  <li key={`${sig.code}-${idx}`} className="break-words">
                                    <span className="font-medium text-[var(--color-text-primary)]">
                                      {sig.code}:
                                    </span>{" "}
                                    {sig.detail}
                                  </li>
                                ))}
                              </ul>
                            ) : (
                              <span className="text-[0.75rem] text-[var(--color-text-muted)]">
                                {tr("Healthy")}
                              </span>
                            )}
                          </TableCell>
                          <TableCell className="align-top text-right whitespace-nowrap">
                            <div className="flex shrink-0 justify-end gap-1.5">
                              {c.kind === "patrol" && c.conversation_id ? (
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="sm"
                                  onClick={() =>
                                    router.push(
                                      `/settings/admin/chats?chat=${encodeURIComponent(c.conversation_id ?? "")}`,
                                    )
                                  }
                                >
                                  {tr("Inspect")}
                                </Button>
                              ) : null}
                              <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                disabled={pausing}
                                onClick={() =>
                                  void runPause(
                                    [c],
                                    c.suggested_reason || reason,
                                    c.suggested_note || noteText,
                                  )
                                }
                              >
                                {tr("Pause")}
                              </Button>
                            </div>
                          </TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </div>
            </>
          )}
        </div>
      </SetSection>

      {selectedCandidates.length > 0 ? (
        <SetSection
          title={selectedCandidates.length === 1 ? tr("Pause 1 selected item") : tr("Pause {0} selected items", [selectedCandidates.length])}
          intro={tr(
            "Every pause is recorded in the admin audit log. For patrols, you can pin a polite note above the user's chat explaining the pause and reminding them about credits and usage limits.",
          )}
        >
          <div className="grid gap-3 rounded-md border border-[var(--color-border)] bg-[var(--color-surface-1)] p-4">
            <label className="grid gap-1 text-[0.8rem]">
              <span className="font-medium text-[var(--color-text-primary)]">
                {tr("Audit reason (shown in chat notice & audit log)")}
              </span>
              <input
                type="text"
                className={SETTINGS_INPUT}
                value={reason}
                onChange={(e) => setReason(e.target.value)}
                data-testid="admin-sweep-reason"
              />
            </label>

            {hasSelectedPatrol ? (
              <>
                <label className="flex cursor-pointer items-center gap-2 text-[0.8rem] text-[var(--color-text-secondary)]">
                  <Checkbox
                    checked={pinNote}
                    onCheckedChange={(v) => setPinNote(Boolean(v))}
                  />
                  <span>{tr("Pin a polite credits/usage-limits note on each paused patrol's chat")}</span>
                </label>

                {pinNote ? (
                  <label className="grid gap-1 text-[0.8rem]">
                    <span className="font-medium text-[var(--color-text-primary)]">
                      {tr("Pinned note text")}
                    </span>
                    <textarea
                      rows={4}
                      className={cn(SETTINGS_INPUT, "min-h-[5.5rem]")}
                      value={noteText}
                      onChange={(e) => setNoteText(e.target.value)}
                      data-testid="admin-sweep-note"
                    />
                  </label>
                ) : null}
              </>
            ) : null}

            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="default"
                size="sm"
                disabled={pausing || !reason.trim()}
                onClick={() => void runPause(selectedCandidates)}
                data-testid="admin-sweep-pause-selected"
              >
                {pausing
                  ? tr("Pausing…")
                  : selectedCandidates.length === 1 ? tr("Pause 1 selected") : tr("Pause {0} selected", [selectedCandidates.length])}
              </Button>
              <Button type="button" variant="ghost" size="sm" onClick={clearSelection}>
                {tr("Cancel")}
              </Button>
            </div>
          </div>
        </SetSection>
      ) : null}
    </div>
  );
}
