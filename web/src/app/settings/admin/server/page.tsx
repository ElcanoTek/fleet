import { formatCredits } from "@/app/shared/lib/credits";
import { formatFixed, tCount } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
import { t as tr } from "@/app/lib/i18n";
import { getLanguage } from "@/app/lib/i18n";
import { localizeServerMessage } from "@/app/lib/i18n/errors";
import { useEffect, useRef, useState } from "react";
import { useRouter } from "@/app/lib/navigation";

import { useIsAdmin } from "../../useIsAdmin";
import { AdminGateFallback } from "../../AdminGateFallback";
import { AdminStats, ConnGroup, SetSection, type AdminStat } from "../../ui/panels";
import { StoragePanel } from "./StoragePanel";
import { ConnBadge } from "../../ui/atoms";
import { NoticeBanner } from "@/app/shared/ui/NoticeBanner";
import { Icon } from "@/app/shared/ui/Icon";
import { Button } from "@/components/ui/button";
import { Progress } from "@/components/ui/progress";
import { formatBytes, formatUptime } from "../lib";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { useVisibleInterval } from "@/app/shared/hooks/useVisibleInterval";
import { cn } from "@/lib/utils";

export type ServerAgentStats = {
  active_agents_total: number;
  active_chat_turns: number;
  running_tasks: number;
  queued_tasks: number;
  completed_tasks_today: number;
  failed_tasks_today: number;
  tool_calls_24h: number;
  tool_calls_total: number;
  active_conversations_24h: number;
  llm_calls_today: number;
  llm_cost_today_usd: number;
  sandbox_pool_size: number;
  sandbox_pool_available: number;
  db_pool_in_use: number;
  db_pool_idle: number;
  db_pool_size: number;
  mcp_servers_enabled: number;
  mcp_servers_total: number;
  goroutines: number;
  process_memory_mb: number;
  fleet_version: string;
};

type ServerStats = {
  available: boolean;
  sampled_at: string;
  hostname?: string;
  platform: string;
  uptime_seconds: number;
  cpu: {
    available: boolean;
    cores: number;
    usage_percent: number | null;
    load_1: number;
    load_5: number;
    load_15: number;
  };
  memory: {
    available: boolean;
    total_bytes: number;
    used_bytes: number;
    available_bytes: number;
    swap_total_bytes: number;
    swap_used_bytes: number;
  };
  disk: {
    available: boolean;
    path: string;
    total_bytes: number;
    used_bytes: number;
    available_bytes: number;
    usage_percent: number;
  };
  network: {
    available: boolean;
    interfaces: number;
    received_bytes: number;
    transmitted_bytes: number;
    receive_bytes_per_second: number | null;
    transmit_bytes_per_second: number | null;
  };
  agents?: ServerAgentStats;
  warnings?: string[];
};

const REFRESH_MS = 10_000;
const plain = new Intl.NumberFormat(getLanguage());

function percent(used: number, total: number): number {
  if (total <= 0) return 0;
  return Math.max(0, Math.min(100, (100 * used) / total));
}

function UsageBar({ label, used, total }: { label: string; used: number; total: number }) {
  const value = percent(used, total);
  return (
    <div className="mt-3">
      <div className="mb-1.5 flex justify-between gap-3 text-xs text-[var(--color-text-muted)]">
        <span>
        {tCount(used, "1 B used", "{0} used", [formatBytes(used)])}
      </span>
        <span>
        {rich("{0} total", formatBytes(total))}
      </span>
      </div>
      <Progress
        value={value}
        aria-label={tr("{0}: {1}% used", [label, formatFixed(value, 1)])}
      />
    </div>
  );
}

export function ServerStatsView({ allowCleanup = true }: { allowCleanup?: boolean } = {}) {
  const [stats, setStats] = useState<ServerStats | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);

  const load = (isStale: () => boolean) =>
    fetch("/api/admin/server-stats", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("server stats request failed: {0}", [res.status]));
        const parsed = (await res.json()) as ServerStats;
        if (!parsed || typeof parsed !== "object" || !parsed.cpu || !parsed.memory || !parsed.disk || !parsed.network) {
          throw new Error(tr("server stats unavailable on this server"));
        }
        return parsed;
      })
      .then((next) => {
        if (isStale()) return;
        setStats(next);
        setError(null);
      })
      .catch((err: unknown) => {
        if (!isStale()) setError(errorMessage(err, tr("server stats unavailable")));
      });

  // The poll's staleness check: the current load effect's, so a poll that
  // resolves after an unmount is dropped like the first load.
  const pollStale = useRef<() => boolean>(() => true);
  useEffect(() => {
    let stale = false;
    const isStale = () => stale;
    pollStale.current = isStale;
    void load(isStale);
    return () => {
      stale = true;
    };
  }, []);
  // Re-polls while the tab is visible, and once when it comes back (#2004).
  useVisibleInterval(() => void load(pollStale.current), REFRESH_MS, true);

  const refresh = () => {
    setRefreshing(true);
    void load(() => false).finally(() => setRefreshing(false));
  };

  const ag: ServerAgentStats = stats?.agents ?? {
    active_agents_total: 0,
    active_chat_turns: 0,
    running_tasks: 0,
    queued_tasks: 0,
    completed_tasks_today: 0,
    failed_tasks_today: 0,
    tool_calls_24h: 0,
    tool_calls_total: 0,
    active_conversations_24h: 0,
    llm_calls_today: 0,
    llm_cost_today_usd: 0,
    sandbox_pool_size: 0,
    sandbox_pool_available: 0,
    db_pool_in_use: 0,
    db_pool_idle: 0,
    db_pool_size: 0,
    mcp_servers_enabled: 0,
    mcp_servers_total: 0,
    goroutines: 0,
    process_memory_mb: 0,
    fleet_version: "",
  };

  const agentPrimaryItems: AdminStat[] = stats
    ? [
        {
          title: tr("Total active agents"),
          value: plain.format(ag.active_agents_total),
          sub: tCount(ag.running_tasks, "{0} chat · 1 task bot", "{0} chat · {1} task bots", [ag.active_chat_turns, ag.running_tasks]),
        },
        {
          title: tr("Live chat agents"),
          value: plain.format(ag.active_chat_turns),
          sub: tCount(
            ag.active_conversations_24h,
            "1 active chat in 24h",
            "{0} active chats in 24h",
            [plain.format(ag.active_conversations_24h)],
          ),
        },
        {
          title: tr("Scheduled task bots"),
          value: plain.format(ag.running_tasks),
          // One label per count, so each participle agrees with its own.
          sub: [
            tr("{0} queued", [ag.queued_tasks]),
            tCount(ag.completed_tasks_today, "1 completed today", "{0} completed today"),
            tCount(ag.failed_tasks_today, "1 failed", "{0} failed"),
          ].join(" · "),
        },
      ]
    : [];

  const agentRuntimeItems: AdminStat[] = stats
    ? [
        {
          title: tr("Tool executions (24h)"),
          value: plain.format(ag.tool_calls_24h),
          sub: tCount(ag.tool_calls_total, "1 tool call logged in total", "{0} total tool calls logged", [plain.format(ag.tool_calls_total)]),
        },
        {
          title: tr("LLM calls today"),
          value: plain.format(ag.llm_calls_today),
          sub: tr("{0} runtime spend today (UTC)", [formatCredits(ag.llm_cost_today_usd, 2)]),
        },
        {
          title: tr("Warm sandbox containers"),
          value: `${ag.sandbox_pool_available} / ${ag.sandbox_pool_size}`,
          sub: tr("ready for isolated code & tool runs"),
        },
        {
          title: tr("DB pool & runtime"),
          value: tr("{0} / {1} DB conns", [ag.db_pool_in_use, ag.db_pool_size]),
          sub: [
            tCount(ag.mcp_servers_total, "{0}/1 MCP connector", "{0}/{1} MCP connectors", [ag.mcp_servers_enabled, ag.mcp_servers_total]),
            // never-one: a running Go server has dozens of goroutines.
            tr("{0} goroutines", [ag.goroutines]),
            tr("{0} MB heap", [formatFixed(ag.process_memory_mb, 1)]),
          ].join(" · "),
        },
      ]
    : [];

  const cpuItems: AdminStat[] = stats
    ? [
        {
          title: "CPU",
          value: stats.cpu.usage_percent === null ? tr("Sampling…") : `${formatFixed(stats.cpu.usage_percent, 1)}%`,
          sub: tCount(stats.cpu.cores, "1 logical core", "{0} logical cores"),
        },
        { title: tr("Load"), value: formatFixed(stats.cpu.load_1, 2), sub: tr("{0} / {1} (5m / 15m)", [formatFixed(stats.cpu.load_5, 2), formatFixed(stats.cpu.load_15, 2)]) },
        { title: tr("Host uptime"), value: formatUptime(stats.uptime_seconds) },
        { title: tr("Platform"), value: stats.platform || "—", sub: stats.hostname || tr("hostname unavailable") },
      ]
    : [];

  const resourceItems: AdminStat[] = stats
    ? [
        {
          title: tr("Memory"),
          value: stats.memory.available ? `${formatFixed(percent(stats.memory.used_bytes, stats.memory.total_bytes), 1)}%` : "—",
          // One label per amount, each agreeing with it ("1 B disponible",
          // "2 GB disponibles"; FU-70).
          sub: stats.memory.available
            ? [
                tCount(stats.memory.available_bytes, "1 B available", "{0} available", [formatBytes(stats.memory.available_bytes)]),
                ...(stats.memory.swap_total_bytes > 0
                  ? [tCount(stats.memory.swap_used_bytes, "1 B swap used", "{0} swap used", [formatBytes(stats.memory.swap_used_bytes)])]
                  : []),
              ].join(" · ")
            : tr("unavailable"),
        },
        {
          title: tr("Root disk"),
          value: stats.disk.available ? `${formatFixed(stats.disk.usage_percent, 1)}%` : "—",
          sub: stats.disk.available ? tCount(stats.disk.available_bytes, "1 B available", "{0} available", [formatBytes(stats.disk.available_bytes)]) : tr("unavailable"),
        },
        {
          title: tr("Network in"),
          value: stats.network.receive_bytes_per_second === null ? tr("Sampling…") : formatBytes(stats.network.receive_bytes_per_second, true),
          sub: tr("{0} since boot", [formatBytes(stats.network.received_bytes)]),
        },
        {
          title: tr("Network out"),
          value: stats.network.transmit_bytes_per_second === null ? tr("Sampling…") : formatBytes(stats.network.transmit_bytes_per_second, true),
          sub: tr("{0} since boot", [formatBytes(stats.network.transmitted_bytes)]),
        },
      ]
    : [];

  return (
    <>
      <ConnGroup>
        <div className="mb-3 flex flex-wrap items-center gap-2">
          <h3 className="m-0 text-[0.98rem] font-semibold text-[var(--color-text-primary)]">
            {tr("Bot & agent activity")}
          </h3>
          {stats ? (
            <ConnBadge variant={ag.active_agents_total > 0 ? "success" : "neutral"}>
              {ag.active_agents_total > 0
                ? tCount(ag.active_agents_total, "1 active now", "{0} active now")
                : tr("idle")}
            </ConnBadge>
          ) : null}
          <span className="text-xs text-[var(--color-text-muted)]">{tr("auto-refreshes every 10s")}</span>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={tr("Refresh server stats")}
            disabled={refreshing}
            onClick={refresh}
            className="ml-auto"
          >
            <Icon name="refresh" className={cn("size-[0.95rem]", refreshing && "animate-spin")} />
          </Button>
        </div>

        {/* A failed poll keeps the last good sample on screen under the
            banner. Replacing the panel with the banner made every transient
            10s-poll failure flicker the whole page out and back. */}
        {error ? (
          <NoticeBanner tone="danger" data-testid="server-stats-error" className={stats ? "mb-3" : undefined}>
            {stats
              ? tr("Server statistics unavailable: {0} — showing the last successful sample.", [error])
              : tr("Server statistics unavailable: {0}", [error])}
          </NoticeBanner>
        ) : null}
        {!stats ? (
          error ? null : (
            <p className="text-sm text-[var(--color-text-muted)]" data-testid="server-stats-loading">
              {tr("Loading server statistics…")}
            </p>
          )
        ) : (
          <div data-testid="server-agent-stats-panel">
            <AdminStats items={agentPrimaryItems} />
            <div className="mt-4 border-t border-[var(--color-border)] pt-4">
              <AdminStats items={agentRuntimeItems} />
            </div>
          </div>
        )}
      </ConnGroup>

      {stats ? (
        <ConnGroup>
          <div className="mb-3 flex flex-wrap items-center gap-2">
            <h3 className="m-0 text-[0.98rem] font-semibold text-[var(--color-text-primary)]">{tr("Host resources")}</h3>
            <ConnBadge variant={stats.available ? "success" : "warn"}>
              {stats.available ? tr("reporting") : tr("limited\u0004resources")}
            </ConnBadge>
            {ag.fleet_version ? (
              <span className="font-[family-name:var(--font-code)] text-xs text-[var(--color-text-muted)]">
                {ag.fleet_version}
              </span>
            ) : null}
          </div>
          <div data-testid="server-stats-panel">
            <AdminStats items={cpuItems} />
            <div className="mt-5 border-t border-[var(--color-border)] pt-4">
              <AdminStats items={resourceItems} />
              {stats.memory.available ? (
                <UsageBar label={tr("Memory")} used={stats.memory.used_bytes} total={stats.memory.total_bytes} />
              ) : null}
              {stats.disk.available ? (
                <UsageBar label={tr("Root disk")} used={stats.disk.used_bytes} total={stats.disk.total_bytes} />
              ) : null}
            </div>
            {stats.warnings && stats.warnings.length > 0 ? (
              <NoticeBanner tone="warning" data-testid="server-stats-warnings">
                {tr("Some host metrics are unavailable:")}{" "}{stats.warnings.map((w) => localizeServerMessage(w)).join("; ")}.
              </NoticeBanner>
            ) : null}
          </div>
        </ConnGroup>
      ) : null}

      <StoragePanel allowCleanup={allowCleanup} />
    </>
  );
}

export default function AdminServerPage() {
  const router = useRouter();
  const admin = useIsAdmin();

  useEffect(() => {
    if (admin === "member") router.replace("/settings");
  }, [admin, router]);

  if (admin !== "admin") return <AdminGateFallback state={admin} />;

  return (
    <SetSection
      title={tr("Server")}
      intro={tr("Live bot concurrency, host resources, and workspace storage for this Fleet node.")}
    >
      <ServerStatsView allowCleanup={true} />
    </SetSection>
  );
}
