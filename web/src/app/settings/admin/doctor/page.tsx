import { formatFixed } from "@/app/lib/i18n";
import { localizeServerMessage } from "@/app/lib/i18n/errors";
import { rich } from "@/app/lib/i18n/rich";
import { t as tr } from "@/app/lib/i18n";
import { getLanguage } from "@/app/lib/i18n";
// Settings → Admin → Doctor — the box-health report. Renders the read-only
// /api/admin/doctor checks (DBs, disk headroom, rootless-podman prerequisites,
// sandbox image, systemd units) with the on-box repair command next to every
// warn/fail. The deep run (launches a throwaway sandbox container — the
// definitive smoke, but slow) sits behind an explicit button; page load only
// runs the quick checks. Repairs never happen from the browser: the fix is
// always a command the operator runs on the box (`sudo fleet doctor`).

import { useCallback, useEffect, useRef, useState } from "react";
import { useRouter } from "@/app/lib/navigation";

import { useIsAdmin } from "../../useIsAdmin";
import { AdminGateFallback } from "../../AdminGateFallback";
import { ConnGroup, SetSection } from "../../ui/panels";
import { ConnBadge } from "../../ui/atoms";
import { NoticeBanner } from "@/app/shared/ui/NoticeBanner";
import { Icon } from "@/app/shared/ui/Icon";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { cn } from "@/lib/utils";

type DoctorStatus = "ok" | "warn" | "fail" | "skip";

type DoctorCheck = {
  name: string;
  status: DoctorStatus;
  detail: string;
  fix?: string;
};

type DoctorReport = {
  generated_at: string;
  duration_ms: number;
  deep: boolean;
  healthy: boolean;
  summary: { ok: number; warn: number; fail: number; skip: number };
  checks: DoctorCheck[];
};

/** "1 failing" / "3 failing": the noun agrees with the count ("1 fallo"). */
function failingText(n: number): string {
  return n === 1 ? tr("1 failing") : tr("{0} failing", [n]);
}

// formatGeneratedAt renders the report's timestamp in the operator's locale so
// a report kept on screen after a failed re-run is visibly the OLD one.
function formatGeneratedAt(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(getLanguage(), { dateStyle: "medium", timeStyle: "short" });
}

const STATUS_META: Record<DoctorStatus, { icon: string; className: string; label: string }> = {
  ok: { icon: "check", className: "text-[var(--color-success)]", label: tr("ok\u0004check") },
  warn: { icon: "alert-triangle", className: "text-[var(--color-warning)]", label: tr("warning") },
  fail: { icon: "alert-triangle", className: "text-[var(--color-danger)]", label: tr("failing") },
  skip: { icon: "info", className: "text-[var(--color-text-muted)]", label: tr("skipped\u0004check") },
};

export default function AdminDoctorPage() {
  const router = useRouter();
  const admin = useIsAdmin();
  const [report, setReport] = useState<DoctorReport | null>(null);
  const [error, setError] = useState<string | null>(null);
  // "quick" initially: the mount effect starts the first quick run, and
  // seeding the state here (instead of setState inside the effect) keeps the
  // buttons disabled from the first paint.
  const [running, setRunning] = useState<"quick" | "deep" | null>("quick");
  const staleRef = useRef(false);

  useEffect(() => {
    if (admin === "member") router.replace("/settings");
  }, [admin, router]);

  const runFetch = useCallback((mode: "quick" | "deep") => {
    fetch(mode === "deep" ? "/api/admin/doctor?deep=1" : "/api/admin/doctor", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("doctor request failed: {0}", [res.status]));
        return (await res.json()) as DoctorReport;
      })
      .then((next) => {
        if (staleRef.current) return;
        setReport(next);
        setError(null);
      })
      .catch((err: unknown) => {
        if (!staleRef.current) setError(errorMessage(err, tr("doctor report unavailable")));
      })
      .finally(() => {
        if (!staleRef.current) setRunning(null);
      });
  }, []);

  const run = useCallback(
    (mode: "quick" | "deep") => {
      setRunning(mode);
      runFetch(mode);
    },
    [runFetch],
  );

  useEffect(() => {
    if (admin !== "admin") return;
    staleRef.current = false;
    runFetch("quick");
    return () => {
      staleRef.current = true;
    };
  }, [admin, runFetch]);

  if (admin !== "admin") return <AdminGateFallback state={admin} />;

  const attention = report ? report.checks.filter((c) => c.status === "fail" || c.status === "warn") : [];

  return (
    <SetSection
      title={tr("System checks")}
      intro={tr("Checks the health of the server this workspace runs on: database, disk space, and the services Fleet needs. These checks only look; any fix is run on the server itself.")}
    >
      <ConnGroup>
        <div className="mb-3 flex flex-wrap items-center gap-2">
          <h3 className="m-0 text-[0.98rem] font-semibold text-[var(--color-text-primary)]">{tr("Server health")}</h3>
          {report ? (
            <ConnBadge variant={report.healthy ? "success" : "warn"} title={`${failingText(report.summary.fail)} / ${tr(report.summary.warn === 1 ? "{0} warning" : "{0} warnings", [report.summary.warn])}`}>
              {report.healthy ? tr("healthy") : failingText(report.summary.fail)}
            </ConnBadge>
          ) : null}
          {report ? (
            <span className="text-xs text-[var(--color-text-muted)]">
        {rich("{0} · {1}s{2}", report.deep ? tr("deep run") : tr("quick run"), formatFixed((report.duration_ms / 1000), 1), report.generated_at ? (
                <>
                  {" · "}
                  <time dateTime={report.generated_at} data-testid="doctor-generated-at">
                    {formatGeneratedAt(report.generated_at)}
                  </time>
                </>
              ) : null)}
      </span>
          ) : null}
          {/* On a line of its own (a phone, Spanish), the two buttons wrap
              rather than run past the edge (docs/WEB-UI-RULES.md, "Heading
              rows"). */}
          <div className="ml-auto flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={running !== null}
              onClick={() => run("quick")}
              aria-label={tr("Re-run checks")}
              className="inline-flex items-center gap-1.5 rounded-[var(--radius-md)] border border-[var(--color-border)] px-2.5 py-1.5 text-xs font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] disabled:opacity-50"
            >
              <Icon name="refresh" className={cn("size-[0.85rem]", running === "quick" && "animate-spin")} />
              {tr("Re-run checks")}
            </button>
            <button
              type="button"
              disabled={running !== null}
              onClick={() => run("deep")}
              data-testid="doctor-run-deep"
              title={tr("Also launches a throwaway sandbox container — the definitive smoke, but it can take a minute or two.")}
              className="inline-flex items-center gap-1.5 rounded-[var(--radius-md)] border border-[var(--color-border)] px-2.5 py-1.5 text-xs font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] disabled:opacity-50"
            >
              <Icon name="activity" className={cn("size-[0.85rem]", running === "deep" && "animate-pulse")} />
              {running === "deep" ? tr("Running deep checks…") : tr("Run deep checks")}
            </button>
          </div>
        </div>

        {/* A failed re-run keeps the last report on screen under the banner
            (its generated_at timestamp says how old it is) instead of
            replacing the whole panel with the banner. */}
        {error ? (
          <NoticeBanner tone="danger" data-testid="doctor-error" className={report ? "mb-3" : undefined}>
            {report
              ? tr("System checks unavailable: {0} — showing the last completed report.", [error])
              : tr("System checks unavailable: {0}", [error])}
          </NoticeBanner>
        ) : null}
        {!report ? (
          error ? null : (
            <p className="text-sm text-[var(--color-text-muted)]" data-testid="doctor-loading">{tr("Running box checks…")}</p>
          )
        ) : (
          <div data-testid="doctor-panel">
            {attention.length > 0 ? (
              <NoticeBanner tone={report.healthy ? "warning" : "danger"} data-testid="doctor-attention">
                {report.summary.fail > 0
                  ? report.summary.fail === 1
                    ? tr("1 check failing — run “sudo fleet doctor” on the box to repair.")
                    : tr("{0} checks failing — run “sudo fleet doctor” on the box to repair.", [report.summary.fail])
                  : report.summary.warn === 1
                    ? tr("1 warning — review below.")
                    : tr("{0} warnings — review below.", [report.summary.warn])}
              </NoticeBanner>
            ) : null}
            <ul className="m-0 mt-2 grid list-none gap-0 p-0">
              {report.checks.map((c) => {
                const meta = STATUS_META[c.status] ?? STATUS_META.skip;
                return (
                  <li
                    key={c.name}
                    className="flex items-start gap-2.5 border-b border-[var(--color-border)] py-2.5 last:border-b-0"
                  >
                    <Icon name={meta.icon} className={`mt-0.5 size-[0.95rem] shrink-0 ${meta.className}`} />
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-baseline gap-x-2">
                        <span className="min-w-0 text-sm font-medium text-[var(--color-text-primary)] [overflow-wrap:anywhere]">{localizeServerMessage(c.name)}</span>
                        <span className={`text-[0.68rem] font-semibold uppercase tracking-[0.05em] ${meta.className}`}>{meta.label}</span>
                      </div>
                      <p className="m-0 mt-0.5 break-words text-[0.8rem] text-[var(--color-text-secondary)]">{localizeServerMessage(c.detail)}</p>
                      {c.fix ? (
                        <p className="m-0 mt-1 text-[0.75rem] text-[var(--color-text-muted)]">
        {rich("Fix: {0}", <code className="rounded bg-[var(--color-surface-2)] px-1.5 py-0.5 font-mono text-[0.72rem] text-[var(--color-text-primary)]">
                            {localizeServerMessage(c.fix)}
                          </code>)}
      </p>
                      ) : null}
                    </div>
                  </li>
                );
              })}
            </ul>
            <p className="m-0 mt-3 text-xs text-[var(--color-text-muted)]">
        {rich("This report is read-only. To diagnose {0:and repair} box-level drift (packages, unit drift, podman prerequisites), run {1} on the box.", (words) => <em>{words}</em>, <code className="rounded bg-[var(--color-surface-2)] px-1.5 py-0.5 font-mono text-[0.72rem]">sudo fleet doctor</code>)}
      </p>
          </div>
        )}
      </ConnGroup>
    </SetSection>
  );
}
