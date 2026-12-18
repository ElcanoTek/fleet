import { t as tr, tCount } from "@/app/lib/i18n";
// Settings → Admin → Approval alerts (docs/APPROVAL-ALERTS.md): configure
// deterministic, direct-MCP alerts fired whenever a chat pauses for a blocking
// approval card. Overrides the bundle manifest's approval_alerts[] live in
// workspace_settings without editing manifest.yaml or restarting Fleet.

import { useEffect, useId, useMemo, useState } from "react";
import { useRouter } from "@/app/lib/navigation";
import { NoticeBanner } from "@/app/shared/ui/NoticeBanner";
import { Icon } from "@/app/shared/ui/Icon";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { NativeSelect } from "@/components/ui/native-select";
import { copyText } from "@/app/shared/lib/clipboard";
import { responseErrorText } from "@/app/lib/responseError";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { getGatedJson } from "@/app/settings/lib/getGated";
import { formatDate } from "@/app/shared/lib/format";
import { CodeChip, ConnBadge, SetSwitch } from "../../ui/atoms";
import { ConnEmpty, ConnPanel, SetSection } from "../../ui/panels";
import { useIsAdmin } from "../../useIsAdmin";
import { AdminGateFallback } from "../../AdminGateFallback";
import {
  argValueKind,
  cloneRules,
  createCustomPreset,
  createEmailPreset,
  createSlackPreset,
  defaultValueForKind,
  effectiveAudience,
  effectiveCooldown,
  effectiveSource,
  hasStructuredEditor,
  isRuleEnabled,
  normalizeRuleForSave,
  rulesEqual,
  TEMPLATE_VARS,
  uniqueRuleName,
  type AlertAudience,
  type AlertSource,
  type ApprovalAlertRule,
  type ApprovalAlertsPayload,
  type ApprovalAlertTestResult,
  type ArgValueKind,
  type AvailableAlertServer,
} from "./model";

type ArgRow = {
  id: string;
  key: string;
  value: unknown;
};

type DraftRuleItem = {
  id: string;
  rule: ApprovalAlertRule;
  argRows: ArgRow[];
  savedEnvKey?: string;
  savedEnvOk?: boolean;
};

type EnvGateState = "clear" | "blocked" | "pending";

let nextClientId = 1;
function makeClientId(prefix: string): string {
  nextClientId += 1;
  return `${prefix}-${nextClientId}`;
}

function toArgRows(args: Record<string, unknown> | undefined): ArgRow[] {
  return Object.entries(args ?? {}).map(([key, value]) => ({
    id: makeClientId("arg"),
    key,
    value,
  }));
}

function argRowsToRecord(rows: ArgRow[]): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const row of rows) {
    out[row.key] = row.value;
  }
  return out;
}

function wrapRules(rules: ApprovalAlertRule[], envGates?: Record<string, boolean>): DraftRuleItem[] {
  return cloneRules(rules).map((rule) => {
    const envs = rule.enabled_env ?? [];
    const savedEnvKey = envs.join(",");
    const savedEnvOk = envs.length === 0 ? true : envGates?.[rule.name];
    return {
      id: makeClientId("rule"),
      rule,
      argRows: toArgRows(rule.args),
      savedEnvKey,
      savedEnvOk,
    };
  });
}

function parseEnvGateText(raw: string): string[] {
  return raw
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean);
}

const SOURCE_LABELS = {
  auto: tr("Auto (bundle if declared, else remote)"),
  bundle: tr("Bundle MCP server"),
  remote: tr("Remote MCP server"),
} satisfies Record<AlertSource, string>;

const AUDIENCE_LABELS = {
  actor: tr("Acting user"),
  owner: tr("Conversation owner"),
  participants: tr("All participants"),
  once: tr("Once per conversation"),
} satisfies Record<AlertAudience, string>;

const AUDIENCE_HELP = {
  actor: tr("Alerts only the person whose turn staged the approval card."),
  owner: tr("Alerts only the conversation owner."),
  participants: tr("Alerts the conversation owner and every active Multiplayer participant."),
  once: tr("Sends one alert per conversation cooldown window, ideal for a shared Slack channel."),
} satisfies Record<AlertAudience, string>;

const ARG_KIND_LABELS = {
  string: tr("Text / template"),
  boolean: tr("Boolean"),
  number: tr("Number"),
  json: tr("JSON"),
} satisfies Record<ArgValueKind, string>;

const FIELD_LABEL = "block text-[0.76rem] font-semibold text-[var(--color-text-secondary)] mb-1";
const FIELD_HELP = "mt-1 text-[0.72rem] leading-[1.45] text-[var(--color-text-muted)]";

export default function AdminApprovalAlertsPage() {
  const admin = useIsAdmin();
  const router = useRouter();
  useEffect(() => {
    if (admin === "member") router.replace("/settings");
  }, [admin, router]);
  if (admin !== "admin") return <AdminGateFallback state={admin} />;
  return <ApprovalAlertsAdmin />;
}

function ApprovalAlertsAdmin() {
  const [payload, setPayload] = useState<ApprovalAlertsPayload | null>(null);
  const [draft, setDraft] = useState<DraftRuleItem[]>([]);
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [rawArgsMode, setRawArgsMode] = useState<Record<string, boolean>>({});
  const [envGateDrafts, setEnvGateDrafts] = useState<Record<string, string>>({});
  const [numDrafts, setNumDrafts] = useState<Record<string, string>>({});
  const [jsonDrafts, setJsonDrafts] = useState<Record<string, string>>({});
  const [jsonErrors, setJsonErrors] = useState<Record<string, string>>({});
  const [testResults, setTestResults] = useState<Record<string, ApprovalAlertTestResult>>({});
  const [testingRuleId, setTestingRuleId] = useState<string | null>(null);
  const [copiedVar, setCopiedVar] = useState<string | null>(null);

  const [loadFailed, setLoadFailed] = useState(false);
  const [loadNonce, setLoadNonce] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const applyPayload = (data: ApprovalAlertsPayload) => {
    setPayload(data);
    setDraft(wrapRules(data.rules ?? [], data.env_gates));
    setExpanded({});
    setRawArgsMode({});
    setEnvGateDrafts({});
    setNumDrafts({});
    setJsonDrafts({});
    setJsonErrors({});
    setTestResults({});
  };

  useEffect(() => {
    let live = true;
    getGatedJson<ApprovalAlertsPayload>("/api/admin/approval-alerts", {
      label: tr("Approval alerts"),
    })
      .then((data) => {
        if (live && data) {
          applyPayload(data);
          setLoadFailed(false);
          setError(null);
        }
      })
      .catch((e: unknown) => {
        if (live) {
          setLoadFailed(true);
          setError(errorMessage(e, tr("Couldn't load approval alerts.")));
        }
      });
    return () => {
      live = false;
    };
  }, [loadNonce]);

  const materializeRule = (item: DraftRuleItem): ApprovalAlertRule => {
    const rawEnv = envGateDrafts[item.id];
    return {
      ...item.rule,
      enabled_env: rawEnv !== undefined ? parseEnvGateText(rawEnv) : item.rule.enabled_env,
      args: argRowsToRecord(item.argRows),
    };
  };

  const materializedDraft = useMemo(
    () => draft.map(materializeRule),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [draft, envGateDrafts],
  );

  const loaded = payload !== null && !loadFailed;
  const dirty = loaded && !rulesEqual(materializedDraft, payload.rules ?? []);
  const hasJsonError = Object.keys(jsonErrors).length > 0;

  const serversByName = useMemo(() => {
    const map = new Map<string, AvailableAlertServer>();
    for (const s of payload?.available_servers ?? []) {
      const existing = map.get(s.name);
      if (!existing || (s.active && !existing.active)) {
        map.set(s.name, s);
      }
    }
    return map;
  }, [payload]);

  const updateRule = (ruleId: string, patch: Partial<ApprovalAlertRule>) => {
    setDraft((prev) =>
      prev.map((item) =>
        item.id === ruleId ? { ...item, rule: { ...item.rule, ...patch } } : item,
      ),
    );
    if (patch.enabled_env !== undefined) {
      setEnvGateDrafts((prev) => {
        const next = { ...prev };
        delete next[ruleId];
        return next;
      });
    }
    setNotice(null);
  };

  const updateGuidedArg = (ruleId: string, key: string, value: unknown) => {
    setDraft((prev) =>
      prev.map((item) => {
        if (item.id !== ruleId) return item;
        const exists = item.argRows.some((r) => r.key === key);
        const nextRows = exists
          ? item.argRows.map((r) => (r.key === key ? { ...r, value } : r))
          : [...item.argRows, { id: makeClientId("arg"), key, value }];
        return {
          ...item,
          argRows: nextRows,
          rule: { ...item.rule, args: argRowsToRecord(nextRows) },
        };
      }),
    );
    setNotice(null);
  };

  const updateArgRow = (ruleId: string, argId: string, patch: Partial<Pick<ArgRow, "key" | "value">>) => {
    setDraft((prev) =>
      prev.map((item) => {
        if (item.id !== ruleId) return item;
        const nextRows = item.argRows.map((r) => (r.id === argId ? { ...r, ...patch } : r));
        return {
          ...item,
          argRows: nextRows,
          rule: { ...item.rule, args: argRowsToRecord(nextRows) },
        };
      }),
    );
    setNotice(null);
  };

  const changeArgKind = (ruleId: string, argId: string, kind: ArgValueKind) => {
    const fieldKey = `${ruleId}:${argId}`;
    setNumDrafts((prev) => {
      if (!(fieldKey in prev)) return prev;
      const next = { ...prev };
      delete next[fieldKey];
      return next;
    });
    setJsonDrafts((prev) => {
      if (!(fieldKey in prev)) return prev;
      const next = { ...prev };
      delete next[fieldKey];
      return next;
    });
    setJsonErrors((prev) => {
      if (!(fieldKey in prev)) return prev;
      const next = { ...prev };
      delete next[fieldKey];
      return next;
    });
    updateArgRow(ruleId, argId, { value: defaultValueForKind(kind) });
  };

  const removeArgRow = (ruleId: string, argId: string) => {
    const fieldKey = `${ruleId}:${argId}`;
    setDraft((prev) =>
      prev.map((item) => {
        if (item.id !== ruleId) return item;
        const nextRows = item.argRows.filter((r) => r.id !== argId);
        return {
          ...item,
          argRows: nextRows,
          rule: { ...item.rule, args: argRowsToRecord(nextRows) },
        };
      }),
    );
    setNumDrafts((prev) => {
      const next = { ...prev };
      delete next[fieldKey];
      return next;
    });
    setJsonDrafts((prev) => {
      const next = { ...prev };
      delete next[fieldKey];
      return next;
    });
    setJsonErrors((prev) => {
      const next = { ...prev };
      delete next[fieldKey];
      return next;
    });
    setNotice(null);
  };

  const addArgRow = (ruleId: string) => {
    setDraft((prev) =>
      prev.map((item) => {
        if (item.id !== ruleId) return item;
        const existingKeys = new Set(item.argRows.map((r) => r.key));
        let k = "arg";
        let n = 1;
        while (existingKeys.has(k)) {
          n += 1;
          k = `arg_${n}`;
        }
        const nextRows = [...item.argRows, { id: makeClientId("arg"), key: k, value: "" }];
        return {
          ...item,
          argRows: nextRows,
          rule: { ...item.rule, args: argRowsToRecord(nextRows) },
        };
      }),
    );
    setNotice(null);
  };

  const addPreset = (kind: "email" | "slack" | "custom") => {
    setDraft((prev) => {
      const existing = prev.map((i) => i.rule);
      const nextRule =
        kind === "email"
          ? createEmailPreset(existing)
          : kind === "slack"
            ? createSlackPreset(existing)
            : createCustomPreset(existing);
      const item: DraftRuleItem = {
        id: makeClientId("rule"),
        rule: nextRule,
        argRows: toArgRows(nextRule.args),
      };
      setExpanded((exp) => ({ ...exp, [item.id]: true }));
      return [...prev, item];
    });
    setNotice(null);
  };

  const moveRule = (idx: number, delta: -1 | 1) => {
    const target = idx + delta;
    if (target < 0 || target >= draft.length) return;
    setDraft((prev) => {
      const next = [...prev];
      const [item] = next.splice(idx, 1);
      next.splice(target, 0, item);
      return next;
    });
    setNotice(null);
  };

  const duplicateRule = (idx: number) => {
    const src = draft[idx];
    if (!src) return;
    const materialized = materializeRule(src);
    const copy = cloneRules([materialized])[0];
    copy.name = uniqueRuleName(copy.name || "alert-rule", draft.map((i) => i.rule));
    const item: DraftRuleItem = {
      id: makeClientId("rule"),
      rule: copy,
      argRows: toArgRows(copy.args),
    };
    setDraft((prev) => {
      const next = [...prev];
      next.splice(idx + 1, 0, item);
      return next;
    });
    setExpanded((prev) => ({ ...prev, [item.id]: true }));
    setNotice(null);
  };

  const removeRule = (ruleId: string) => {
    setDraft((prev) => prev.filter((item) => item.id !== ruleId));
    setExpanded((prev) => {
      const next = { ...prev };
      delete next[ruleId];
      return next;
    });
    setRawArgsMode((prev) => {
      const next = { ...prev };
      delete next[ruleId];
      return next;
    });
    setEnvGateDrafts((prev) => {
      const next = { ...prev };
      delete next[ruleId];
      return next;
    });
    setTestResults((prev) => {
      const next = { ...prev };
      delete next[ruleId];
      return next;
    });
    const prefix = `${ruleId}:`;
    setNumDrafts((prev) => {
      const next: Record<string, string> = {};
      for (const [k, v] of Object.entries(prev)) {
        if (!k.startsWith(prefix)) next[k] = v;
      }
      return next;
    });
    setJsonDrafts((prev) => {
      const next: Record<string, string> = {};
      for (const [k, v] of Object.entries(prev)) {
        if (!k.startsWith(prefix)) next[k] = v;
      }
      return next;
    });
    setJsonErrors((prev) => {
      const next: Record<string, string> = {};
      for (const [k, v] of Object.entries(prev)) {
        if (!k.startsWith(prefix)) next[k] = v;
      }
      return next;
    });
    setNotice(null);
  };

  const saveRules = async () => {
    if (hasJsonError) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const res = await fetch("/api/admin/approval-alerts", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ rules: materializedDraft.map(normalizeRuleForSave) }),
      });
      if (!res.ok) {
        throw new Error(await responseErrorText(res, tr("Couldn't save approval alerts.")));
      }
      applyPayload((await res.json()) as ApprovalAlertsPayload);
      setNotice(tr("Saved. New approval cards will use these rules right away."));
    } catch (e: unknown) {
      setError(errorMessage(e, tr("Couldn't save approval alerts.")));
    } finally {
      setBusy(false);
    }
  };

  const resetToBundleDefaults = async () => {
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const res = await fetch("/api/admin/approval-alerts", { method: "DELETE" });
      if (!res.ok) {
        throw new Error(await responseErrorText(res, tr("Couldn't reset approval alerts.")));
      }
      applyPayload((await res.json()) as ApprovalAlertsPayload);
      setNotice(tr("Reverted to the bundle manifest defaults."));
    } catch (e: unknown) {
      setError(errorMessage(e, tr("Couldn't reset approval alerts.")));
    } finally {
      setBusy(false);
    }
  };

  const testRule = async (item: DraftRuleItem) => {
    setTestingRuleId(item.id);
    setError(null);
    try {
      const res = await fetch("/api/admin/approval-alerts/test", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ rule: normalizeRuleForSave(materializeRule(item)) }),
      });
      if (!res.ok) {
        const msg = await responseErrorText(res, tr("Couldn't test this rule."));
        setTestResults((prev) => ({
          ...prev,
          [item.id]: { ok: false, latency_ms: 0, code: "call_failed", detail: msg },
        }));
        return;
      }
      const result = (await res.json()) as ApprovalAlertTestResult;
      setTestResults((prev) => ({ ...prev, [item.id]: result }));
    } catch (e: unknown) {
      setTestResults((prev) => ({
        ...prev,
        [item.id]: {
          ok: false,
          latency_ms: 0,
          code: "call_failed",
          detail: errorMessage(e, tr("Couldn't test this rule.")),
        },
      }));
    } finally {
      setTestingRuleId(null);
    }
  };

  const handleCopyVar = async (token: string) => {
    await copyText(token);
    setCopiedVar(token);
    window.setTimeout(() => {
      setCopiedVar((cur) => (cur === token ? null : cur));
    }, 1500);
  };

  const provenance = loadFailed
    ? tr("Couldn't load approval alerts.")
    : !loaded
      ? tr("Loading…")
      : payload.source === "manifest"
        ? tr("Using bundle defaults")
        : payload.updated_by && payload.updated_at
          ? tr("Customized by {0} · {1}", [
              payload.updated_by,
              formatDate(new Date(payload.updated_at * 1000).toISOString()),
            ])
          : tr("Customized");

  return (
    <SetSection
      title={tr("Approval alerts")}
      intro={tr(
        "Send out-of-band alerts through any configured MCP connector (such as Slack or outbound email) whenever a chat pauses for a blocking approval. Rules run in order from top to bottom without invoking an AI model; changes apply live without editing the client bundle.",
      )}
    >
      {error ? <NoticeBanner tone="danger">{error}</NoticeBanner> : null}
      {notice ? <NoticeBanner tone="success">{notice}</NoticeBanner> : null}

      <div
        className="mb-4 flex flex-wrap items-center gap-2"
        data-testid="admin-alerts-actions"
      >
        <Button
          size="sm"
          disabled={!dirty || busy || hasJsonError}
          onClick={() => void saveRules()}
          data-testid="admin-alerts-save"
        >
          {tr("Save changes")}
        </Button>
        <Button
          size="sm"
          variant="outline"
          disabled={!dirty || busy}
          onClick={() => {
            if (payload) applyPayload(payload);
            setError(null);
            setNotice(null);
          }}
          data-testid="admin-alerts-discard"
        >
          {tr("Discard changes")}
        </Button>
        {loadFailed ? (
          <Button
            size="sm"
            variant="outline"
            onClick={() => setLoadNonce((n) => n + 1)}
            data-testid="admin-alerts-retry"
          >
            {tr("Try again")}
          </Button>
        ) : null}
        <Button
          size="sm"
          variant="ghost"
          disabled={busy || !loaded || payload.source !== "admin"}
          onClick={() => void resetToBundleDefaults()}
          data-testid="admin-alerts-reset"
        >
          {tr("Reset to bundle defaults")}
        </Button>
        <span
          className="ml-auto text-[0.75rem] text-[var(--color-text-muted)]"
          data-testid="admin-alerts-provenance"
        >
          {provenance}
        </span>
      </div>

      {loaded ? (
        <>
          <div className="mb-4 flex flex-wrap items-center gap-2" data-testid="admin-alerts-presets">
            <Button
              size="sm"
              variant="outline"
              disabled={busy}
              onClick={() => addPreset("email")}
              data-testid="admin-alerts-add-email"
            >
              <Icon name="plus" className="size-3.5" />
              {tr("Add email alert")}
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={busy}
              onClick={() => addPreset("slack")}
              data-testid="admin-alerts-add-slack"
            >
              <Icon name="plus" className="size-3.5" />
              {tr("Add Slack alert")}
            </Button>
            <Button
              size="sm"
              variant="ghost"
              disabled={busy}
              onClick={() => addPreset("custom")}
              data-testid="admin-alerts-add-custom"
            >
              <Icon name="plus" className="size-3.5" />
              {tr("Add custom MCP rule")}
            </Button>
            <span className="ml-auto text-[0.75rem] text-[var(--color-text-muted)]">
              {tCount(draft.length, "1 rule", "{0} rules")}
            </span>
          </div>

          {draft.length === 0 ? (
            <ConnEmpty>
              {tr(
                "No approval alert rules are configured. Add an email, Slack, or custom MCP rule above, or reset to the bundle manifest defaults.",
              )}
            </ConnEmpty>
          ) : (
            <div className="grid gap-3" data-testid="admin-alerts-list">
              {draft.map((item, idx) => {
                const effectiveEnvList =
                  envGateDrafts[item.id] !== undefined
                    ? parseEnvGateText(envGateDrafts[item.id])
                    : (item.rule.enabled_env ?? []);
                const currentEnvKey = effectiveEnvList.join(",");
                const envGateState: EnvGateState =
                  effectiveEnvList.length === 0
                    ? "clear"
                    : item.savedEnvKey === currentEnvKey && item.savedEnvOk !== undefined
                      ? item.savedEnvOk
                        ? "clear"
                        : "blocked"
                      : "pending";
                return (
                  <RuleCard
                    key={item.id}
                    item={item}
                    index={idx}
                    total={draft.length}
                    busy={busy}
                    testing={testingRuleId === item.id}
                    testResult={testResults[item.id]}
                    envGateDraft={envGateDrafts[item.id]}
                    effectiveEnvList={effectiveEnvList}
                    envGateState={envGateState}
                    expanded={Boolean(expanded[item.id])}
                    rawArgs={Boolean(rawArgsMode[item.id])}
                    availableServers={payload.available_servers ?? []}
                    selectedServerMeta={serversByName.get(item.rule.server.trim())}
                    numDrafts={numDrafts}
                    jsonDrafts={jsonDrafts}
                    jsonErrors={jsonErrors}
                    copiedVar={copiedVar}
                    onToggleExpanded={() =>
                      setExpanded((prev) => ({ ...prev, [item.id]: !prev[item.id] }))
                    }
                    onToggleRawArgs={() =>
                      setRawArgsMode((prev) => ({ ...prev, [item.id]: !prev[item.id] }))
                    }
                    onUpdate={(patch) => updateRule(item.id, patch)}
                    onEnvGateChange={(raw) => {
                      setEnvGateDrafts((prev) => ({ ...prev, [item.id]: raw }));
                      setNotice(null);
                    }}
                    onEnvGateBlur={() => {
                      const raw = envGateDrafts[item.id];
                      if (raw === undefined) return;
                      updateRule(item.id, { enabled_env: parseEnvGateText(raw) });
                    }}
                    onUpdateGuidedArg={(key, val) => updateGuidedArg(item.id, key, val)}
                    onUpdateArgRow={(argId, patch) => updateArgRow(item.id, argId, patch)}
                    onChangeArgKind={(argId, kind) => changeArgKind(item.id, argId, kind)}
                    onRemoveArgRow={(argId) => removeArgRow(item.id, argId)}
                    onAddArg={() => addArgRow(item.id)}
                    onNumDraft={(argId, raw, commit) => {
                      const fieldKey = `${item.id}:${argId}`;
                      if (commit) {
                        setNumDrafts((prev) => {
                          const next = { ...prev };
                          delete next[fieldKey];
                          return next;
                        });
                        const parsed = Number(raw.trim());
                        if (raw.trim() !== "" && Number.isFinite(parsed)) {
                          updateArgRow(item.id, argId, { value: parsed });
                        }
                        return;
                      }
                      setNumDrafts((prev) => ({ ...prev, [fieldKey]: raw }));
                      const trimmed = raw.trim();
                      if (trimmed !== "" && trimmed !== "-" && !trimmed.endsWith(".")) {
                        const parsed = Number(trimmed);
                        if (Number.isFinite(parsed)) {
                          updateArgRow(item.id, argId, { value: parsed });
                        }
                      }
                    }}
                    onJsonDraft={(argId, raw, parsedOk, parsedVal) => {
                      const fieldKey = `${item.id}:${argId}`;
                      setJsonDrafts((prev) => ({ ...prev, [fieldKey]: raw }));
                      if (parsedOk) {
                        setJsonErrors((prev) => {
                          const next = { ...prev };
                          delete next[fieldKey];
                          return next;
                        });
                        updateArgRow(item.id, argId, { value: parsedVal });
                      } else {
                        setJsonErrors((prev) => ({
                          ...prev,
                          [fieldKey]: tr("Enter valid JSON."),
                        }));
                      }
                    }}
                    onMove={(delta) => moveRule(idx, delta)}
                    onDuplicate={() => duplicateRule(idx)}
                    onRemove={() => removeRule(item.id)}
                    onTest={() => void testRule(item)}
                    onCopyVar={(token) => void handleCopyVar(token)}
                  />
                );
              })}
            </div>
          )}
        </>
      ) : null}
    </SetSection>
  );
}

function RuleCard({
  item,
  index,
  total,
  busy,
  testing,
  testResult,
  envGateDraft,
  effectiveEnvList,
  envGateState,
  expanded,
  rawArgs,
  availableServers,
  selectedServerMeta,
  numDrafts,
  jsonDrafts,
  jsonErrors,
  copiedVar,
  onToggleExpanded,
  onToggleRawArgs,
  onUpdate,
  onEnvGateChange,
  onEnvGateBlur,
  onUpdateGuidedArg,
  onUpdateArgRow,
  onChangeArgKind,
  onRemoveArgRow,
  onAddArg,
  onNumDraft,
  onJsonDraft,
  onMove,
  onDuplicate,
  onRemove,
  onTest,
  onCopyVar,
}: {
  item: DraftRuleItem;
  index: number;
  total: number;
  busy: boolean;
  testing: boolean;
  testResult?: ApprovalAlertTestResult;
  envGateDraft?: string;
  effectiveEnvList: string[];
  envGateState: EnvGateState;
  expanded: boolean;
  rawArgs: boolean;
  availableServers: AvailableAlertServer[];
  selectedServerMeta?: AvailableAlertServer;
  numDrafts: Record<string, string>;
  jsonDrafts: Record<string, string>;
  jsonErrors: Record<string, string>;
  copiedVar: string | null;
  onToggleExpanded: () => void;
  onToggleRawArgs: () => void;
  onUpdate: (patch: Partial<ApprovalAlertRule>) => void;
  onEnvGateChange: (raw: string) => void;
  onEnvGateBlur: () => void;
  onUpdateGuidedArg: (key: string, value: unknown) => void;
  onUpdateArgRow: (argId: string, patch: Partial<Pick<ArgRow, "key" | "value">>) => void;
  onChangeArgKind: (argId: string, kind: ArgValueKind) => void;
  onRemoveArgRow: (argId: string) => void;
  onAddArg: () => void;
  onNumDraft: (argId: string, raw: string, commit: boolean) => void;
  onJsonDraft: (argId: string, raw: string, parsedOk: boolean, parsedVal?: unknown) => void;
  onMove: (delta: -1 | 1) => void;
  onDuplicate: () => void;
  onRemove: () => void;
  onTest: () => void;
  onCopyVar: (token: string) => void;
}) {
  const uid = useId();
  const { rule, argRows } = item;
  const enabled = isRuleEnabled(rule);
  const audience = effectiveAudience(rule);
  const source = effectiveSource(rule);
  const cooldown = effectiveCooldown(rule);
  const envBlocked = enabled && envGateState === "blocked";
  const envPending = enabled && envGateState === "pending";
  const structuredKind = hasStructuredEditor(rule.tool);
  const showStructured = structuredKind !== null && !rawArgs;
  const serverListId = `${uid}-servers`;
  const toolListId = `${uid}-tools`;
  const envInputValue = envGateDraft ?? (rule.enabled_env ?? []).join(", ");

  return (
    <ConnPanel className="mb-0">
      <div
        className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2"
        data-testid={`admin-alert-rule-${index}`}
      >
        <div className="flex flex-1 flex-wrap items-center gap-2">
          <span
            className="text-[0.72rem] font-semibold text-[var(--color-text-muted)]"
            translate="no"
          >
            #{index + 1}
          </span>
          <SetSwitch
            small
            on={enabled}
            disabled={busy}
            label={tr("Enable rule {0}", [rule.name || String(index + 1)])}
            testId={`admin-alert-toggle-${index}`}
            onToggle={() => onUpdate({ enabled: !enabled })}
          />
          <h3 className="m-0 max-w-full text-[0.94rem] font-semibold text-[var(--color-text-primary)]">
            {rule.name ? (
              <span translate="no">{rule.name}</span>
            ) : (
              tr("Untitled rule")
            )}
          </h3>
          {!enabled ? (
            <ConnBadge variant="neutral">{tr("Disabled\u0004alert rule")}</ConnBadge>
          ) : envBlocked ? (
            <ConnBadge variant="warn">{tr("Env gate blocked")}</ConnBadge>
          ) : envPending ? (
            <ConnBadge variant="neutral">{tr("Env gate (save to check)")}</ConnBadge>
          ) : (
            <ConnBadge variant="success">{tr("Active\u0004alert rule")}</ConnBadge>
          )}
          <ConnBadge variant="neutral">{AUDIENCE_LABELS[audience]}</ConnBadge>
          {rule.stop_on_success ? (
            <ConnBadge variant="overridden">{tr("Stops fallback")}</ConnBadge>
          ) : null}
        </div>

        <div className="flex flex-wrap items-center gap-1">
          <Button
            size="sm"
            variant="ghost"
            disabled={busy || index === 0}
            aria-label={tr("Move rule up")}
            onClick={() => onMove(-1)}
          >
            <Icon name="chevron-down" className="size-3.5 rotate-180" />
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={busy || index === total - 1}
            aria-label={tr("Move rule down")}
            onClick={() => onMove(1)}
          >
            <Icon name="chevron-down" className="size-3.5" />
          </Button>
          <Button
            size="sm"
            variant="outline"
            disabled={busy || testing}
            onClick={onTest}
            data-testid={`admin-alert-test-${index}`}
          >
            {testing ? tr("Testing…") : tr("Test")}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={busy}
            onClick={onDuplicate}
          >
            {tr("Duplicate")}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            aria-expanded={expanded}
            onClick={onToggleExpanded}
            data-testid={`admin-alert-expand-${index}`}
          >
            {expanded ? tr("Collapse") : tr("Edit")}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={busy}
            onClick={onRemove}
            data-testid={`admin-alert-remove-${index}`}
          >
            {tr("Remove")}
          </Button>
        </div>
      </div>

      <div className="mt-1.5 flex flex-wrap items-center gap-2 text-[0.75rem] text-[var(--color-text-muted)]">
        <CodeChip>{rule.server || "—"}</CodeChip>
        <span aria-hidden="true">·</span>
        <CodeChip>{rule.tool || "—"}</CodeChip>
        <span aria-hidden="true">·</span>
        <span>
          {cooldown === 0
            ? tr("No cooldown")
            : tr("{0}s cooldown", [cooldown])}
        </span>
      </div>

      {envBlocked ? (
        <div className="mt-3">
          <NoticeBanner tone="warning">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span>
                {tCount(
                  effectiveEnvList.length,
                  "This rule is gated off by an unset host environment variable: {1}. Clear the env gate to control it from this page.",
                  "This rule is gated off by unset host environment variables: {1}. Clear the env gate to control it from this page.",
                  [effectiveEnvList.length, effectiveEnvList.join(", ")],
                )}
              </span>
              <Button
                size="sm"
                variant="outline"
                disabled={busy}
                onClick={() => onUpdate({ enabled_env: [] })}
                data-testid={`admin-alert-clear-env-${index}`}
              >
                {tr("Clear env gate")}
              </Button>
            </div>
          </NoticeBanner>
        </div>
      ) : null}

      {testResult ? (
        <div className="mt-3" data-testid={`admin-alert-test-result-${index}`}>
          <NoticeBanner
            tone={testResult.ok ? "success" : testResult.skipped ? "warning" : "danger"}
          >
            {testResult.ok
              ? tr("Test alert delivered in {0} ms.", [testResult.latency_ms])
              : testResult.code === "env_gate_blocked"
                ? tr("Skipped: host environment variable gate is not set ({0}).", [
                    testResult.detail ?? "",
                  ])
                : testResult.code === "skipped_inactive"
                  ? tr(
                      "Skipped: the target MCP server is not active or connected for your account.",
                    )
                  : testResult.code === "template_error"
                    ? tr("Template rendering failed. Check the variable names and syntax.")
                    : testResult.detail
                      ? tr("Test failed: {0}", [testResult.detail])
                      : tr("The target MCP tool returned an error. Check the server logs for details.")}
          </NoticeBanner>
        </div>
      ) : null}

      {expanded ? (
        <div
          className="mt-4 grid gap-4 border-t border-[var(--color-border-subtle)] pt-4"
          data-testid={`admin-alert-editor-${index}`}
        >
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            <div>
              <label htmlFor={`${uid}-name`} className={FIELD_LABEL}>
                {tr("Rule name")}
              </label>
              <Input
                id={`${uid}-name`}
                value={rule.name}
                readOnly={busy}
                placeholder={tr("e.g. slack-channel or email-owner")}
                onChange={(e) => onUpdate({ name: e.target.value })}
              />
            </div>

            <div>
              <label htmlFor={`${uid}-source`} className={FIELD_LABEL}>
                {tr("MCP source")}
              </label>
              <NativeSelect
                id={`${uid}-source`}
                value={source}
                onChange={(e) => {
                  if (busy) return;
                  onUpdate({ source: e.target.value as AlertSource });
                }}
              >
                {(Object.keys(SOURCE_LABELS) as AlertSource[]).map((k) => (
                  <option key={k} value={k}>
                    {SOURCE_LABELS[k]}
                  </option>
                ))}
              </NativeSelect>
            </div>

            <div>
              <label htmlFor={`${uid}-server`} className={FIELD_LABEL}>
                {tr("MCP server")}
              </label>
              <Input
                id={`${uid}-server`}
                list={serverListId}
                value={rule.server}
                readOnly={busy}
                placeholder={tr("e.g. ses_outbound or slack")}
                onChange={(e) => onUpdate({ server: e.target.value })}
              />
              <datalist id={serverListId}>
                {availableServers.map((s) => (
                  <option key={`${s.source}:${s.name}`} value={s.name}>
                    {s.display_name ? `${s.display_name} (${s.source})` : s.name}
                  </option>
                ))}
              </datalist>
              {availableServers.length > 0 ? (
                <div className="mt-1.5 flex flex-wrap gap-1">
                  {availableServers.slice(0, 6).map((s) => (
                    <Button
                      key={`${s.source}:${s.name}`}
                      size="sm"
                      variant={rule.server === s.name ? "secondary" : "ghost"}
                      className="h-6 px-2 text-[0.7rem]"
                      disabled={busy}
                      onClick={() =>
                        onUpdate({
                          server: s.name,
                          source: s.source,
                          tool:
                            s.tools && s.tools.length === 1 && !rule.tool
                              ? s.tools[0]
                              : rule.tool,
                        })
                      }
                    >
                      <span translate="no">{s.name}</span>
                      {s.active ? (
                        <span className="ml-1 text-[var(--color-status-success-fg)]" aria-hidden="true">
                          ●
                        </span>
                      ) : null}
                    </Button>
                  ))}
                </div>
              ) : null}
            </div>

            <div>
              <label htmlFor={`${uid}-tool`} className={FIELD_LABEL}>
                {tr("MCP tool name")}
              </label>
              <Input
                id={`${uid}-tool`}
                list={toolListId}
                value={rule.tool}
                readOnly={busy}
                placeholder={tr("e.g. send_email or slack_send_message")}
                onChange={(e) => onUpdate({ tool: e.target.value })}
              />
              <datalist id={toolListId}>
                {(selectedServerMeta?.tools ?? []).map((tName) => (
                  <option key={tName} value={tName}>
                    {tName}
                  </option>
                ))}
              </datalist>
            </div>
          </div>

          <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
            <div>
              <label htmlFor={`${uid}-audience`} className={FIELD_LABEL}>
                {tr("Audience")}
              </label>
              <NativeSelect
                id={`${uid}-audience`}
                value={audience}
                onChange={(e) => {
                  if (busy) return;
                  onUpdate({ audience: e.target.value as AlertAudience });
                }}
              >
                {(Object.keys(AUDIENCE_LABELS) as AlertAudience[]).map((k) => (
                  <option key={k} value={k}>
                    {AUDIENCE_LABELS[k]}
                  </option>
                ))}
              </NativeSelect>
              <p className={FIELD_HELP}>{AUDIENCE_HELP[audience]}</p>
            </div>

            <div>
              <label htmlFor={`${uid}-cooldown`} className={FIELD_LABEL}>
                {tr("Cooldown (seconds)")}
              </label>
              <Input
                id={`${uid}-cooldown`}
                type="number"
                min={0}
                value={String(cooldown)}
                readOnly={busy}
                onChange={(e) => {
                  const parsed = Number.parseInt(e.target.value, 10);
                  onUpdate({
                    cooldown_seconds: Number.isFinite(parsed) && parsed >= 0 ? parsed : 0,
                  });
                }}
              />
              <p className={FIELD_HELP}>
                {tr("Suppresses repeat alerts for the same conversation within this window. Set 0 to disable.")}
              </p>
            </div>

            <div>
              <label htmlFor={`${uid}-account`} className={FIELD_LABEL}>
                {tr("Named account (optional)")}
              </label>
              <Input
                id={`${uid}-account`}
                value={rule.account ?? ""}
                readOnly={busy}
                placeholder={tr("Default connected seat")}
                onChange={(e) => onUpdate({ account: e.target.value })}
              />
              <p className={FIELD_HELP}>
                {tr("Leave blank to use the user's default connected seat.")}
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-[var(--color-border-subtle)] bg-[var(--color-surface-1)] px-3 py-2.5">
            <div className="min-w-min flex-1">
              <div className="text-[0.82rem] font-semibold text-[var(--color-text-primary)]">
                {tr("Stop evaluating later rules after delivery")}
              </div>
              <div className="text-[0.74rem] text-[var(--color-text-muted)]">
                {tr(
                  "Enable on a primary channel (such as Slack) so later rules (such as email) only fire as a fallback.",
                )}
              </div>
            </div>
            <SetSwitch
              small
              on={Boolean(rule.stop_on_success)}
              disabled={busy}
              label={tr("Stop evaluating later rules after delivery")}
              onToggle={() => onUpdate({ stop_on_success: !rule.stop_on_success })}
            />
          </div>

          <div className="grid gap-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h4 className="m-0 text-[0.84rem] font-semibold text-[var(--color-text-primary)]">
                {tr("Tool arguments")}
              </h4>
              {structuredKind !== null ? (
                <Button size="sm" variant="ghost" onClick={onToggleRawArgs}>
                  {showStructured ? tr("Edit all arguments") : tr("Use guided fields")}
                </Button>
              ) : null}
            </div>

            {showStructured && structuredKind === "email" ? (
              <div className="grid gap-3">
                <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
                  <div>
                    <label htmlFor={`${uid}-to`} className={FIELD_LABEL}>
                      {tr("Recipient email")}
                    </label>
                    <Input
                      id={`${uid}-to`}
                      translate="no"
                      value={String(rule.args?.to_email ?? "")}
                      readOnly={busy}
                      placeholder="{{.RecipientEmail}}"
                      onChange={(e) => onUpdateGuidedArg("to_email", e.target.value)}
                    />
                  </div>
                  <div>
                    <label htmlFor={`${uid}-subject`} className={FIELD_LABEL}>
                      {tr("Subject")}
                    </label>
                    <Input
                      id={`${uid}-subject`}
                      value={String(rule.args?.subject ?? "")}
                      readOnly={busy}
                      onChange={(e) => onUpdateGuidedArg("subject", e.target.value)}
                    />
                  </div>
                </div>
                <div>
                  <label htmlFor={`${uid}-content`} className={FIELD_LABEL}>
                    {tr("Message body")}
                  </label>
                  <Textarea
                    id={`${uid}-content`}
                    rows={5}
                    value={String(rule.args?.content ?? "")}
                    readOnly={busy}
                    onChange={(e) => onUpdateGuidedArg("content", e.target.value)}
                  />
                </div>
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="w-48">
                    <label htmlFor={`${uid}-ctype`} className={FIELD_LABEL}>
                      {tr("Content type")}
                    </label>
                    <NativeSelect
                      id={`${uid}-ctype`}
                      value={String(rule.args?.content_type ?? "text/plain")}
                      onChange={(e) => {
                        if (busy) return;
                        onUpdateGuidedArg("content_type", e.target.value);
                      }}
                    >
                      <option value="text/plain" translate="no">
                        text/plain
                      </option>
                      <option value="text/html" translate="no">
                        text/html
                      </option>
                    </NativeSelect>
                  </div>
                  <div className="flex items-center gap-2 pt-4">
                    <SetSwitch
                      small
                      on={rule.args?.private !== false}
                      disabled={busy}
                      label={tr("Keep out of shared Outbox")}
                      onToggle={() => onUpdateGuidedArg("private", rule.args?.private === false)}
                    />
                    <span className="text-[0.8rem] text-[var(--color-text-secondary)]">
                      {tr("Keep out of shared Outbox")}
                    </span>
                  </div>
                </div>
              </div>
            ) : showStructured && structuredKind === "slack" ? (
              <div className="grid gap-3">
                <div>
                  <label htmlFor={`${uid}-channel`} className={FIELD_LABEL}>
                    {tr("Slack channel or user ID")}
                  </label>
                  <Input
                    id={`${uid}-channel`}
                    value={String(rule.args?.channel_id ?? "")}
                    readOnly={busy}
                    placeholder={tr("e.g. C0123456789 or U0123456789")}
                    onChange={(e) => onUpdateGuidedArg("channel_id", e.target.value)}
                  />
                  <p className={FIELD_HELP}>
                    {tr("Enter a Slack channel ID (starting with C) or a user ID (starting with U) for a direct message.")}
                  </p>
                </div>
                <div>
                  <label htmlFor={`${uid}-message`} className={FIELD_LABEL}>
                    {tr("Slack message")}
                  </label>
                  <Textarea
                    id={`${uid}-message`}
                    rows={4}
                    value={String(rule.args?.message ?? "")}
                    readOnly={busy}
                    onChange={(e) => onUpdateGuidedArg("message", e.target.value)}
                  />
                </div>
              </div>
            ) : (
              <div className="grid gap-2.5">
                {argRows.map((row) => {
                  const kind = argValueKind(row.value);
                  const fieldKey = `${item.id}:${row.id}`;
                  const jsonErr = jsonErrors[fieldKey];
                  const jsonText =
                    jsonDrafts[fieldKey] ??
                    (kind === "json" ? JSON.stringify(row.value, null, 2) : "");
                  return (
                    <div
                      key={row.id}
                      className="grid grid-cols-1 gap-2 rounded-md border border-[var(--color-border-subtle)] p-2.5 md:grid-cols-[12rem_9rem_1fr_auto]"
                    >
                      <Input
                        aria-label={tr("Argument name")}
                        value={row.key}
                        readOnly={busy}
                        onChange={(e) => onUpdateArgRow(row.id, { key: e.target.value })}
                      />
                      <NativeSelect
                        aria-label={tr("Argument type")}
                        value={kind}
                        onChange={(e) => {
                          if (busy) return;
                          onChangeArgKind(row.id, e.target.value as ArgValueKind);
                        }}
                      >
                        {(Object.keys(ARG_KIND_LABELS) as ArgValueKind[]).map((k) => (
                          <option key={k} value={k}>
                            {ARG_KIND_LABELS[k]}
                          </option>
                        ))}
                      </NativeSelect>
                      <div>
                        {kind === "boolean" ? (
                          <div className="flex h-10 items-center gap-2">
                            <SetSwitch
                              small
                              on={Boolean(row.value)}
                              disabled={busy}
                              label={tr("Toggle {0}", [row.key])}
                              onToggle={() => onUpdateArgRow(row.id, { value: !row.value })}
                            />
                            <span className="text-[0.8rem] text-[var(--color-text-secondary)]">
                              {row.value ? tr("True") : tr("False")}
                            </span>
                          </div>
                        ) : kind === "number" ? (
                          <Input
                            aria-label={tr("Argument value")}
                            type="text"
                            inputMode="decimal"
                            value={numDrafts[fieldKey] ?? String(row.value)}
                            readOnly={busy}
                            onChange={(e) => onNumDraft(row.id, e.target.value, false)}
                            onBlur={(e) => onNumDraft(row.id, e.target.value, true)}
                          />
                        ) : kind === "json" ? (
                          <div>
                            <Textarea
                              aria-label={tr("Argument JSON value")}
                              rows={3}
                              value={jsonText}
                              readOnly={busy}
                              onChange={(e) => {
                                const raw = e.target.value;
                                try {
                                  const parsed = JSON.parse(raw) as unknown;
                                  onJsonDraft(row.id, raw, true, parsed);
                                } catch {
                                  onJsonDraft(row.id, raw, false);
                                }
                              }}
                            />
                            {jsonErr ? (
                              <p className="mt-1 text-[0.72rem] text-[var(--color-status-error-fg)]">
                                {jsonErr}
                              </p>
                            ) : null}
                          </div>
                        ) : (
                          <Textarea
                            aria-label={tr("Argument value")}
                            rows={String(row.value).includes("\n") ? 3 : 1}
                            value={String(row.value)}
                            readOnly={busy}
                            onChange={(e) => onUpdateArgRow(row.id, { value: e.target.value })}
                          />
                        )}
                      </div>
                      <Button
                        size="sm"
                        variant="ghost"
                        disabled={busy}
                        onClick={() => onRemoveArgRow(row.id)}
                      >
                        {tr("Remove")}
                      </Button>
                    </div>
                  );
                })}
                <div>
                  <Button size="sm" variant="outline" disabled={busy} onClick={onAddArg}>
                    <Icon name="plus" className="size-3.5" />
                    {tr("Add argument")}
                  </Button>
                </div>
              </div>
            )}

            <div className="rounded-md border border-[var(--color-border-subtle)] bg-[var(--color-surface-1)] p-2.5">
              <div className="mb-1.5 text-[0.72rem] font-semibold text-[var(--color-text-secondary)]">
                {tr("Template variables (click to copy)")}
              </div>
              <div className="flex flex-wrap gap-1.5">
                {TEMPLATE_VARS.map((token) => (
                  <Button
                    key={token}
                    size="sm"
                    variant="ghost"
                    className="h-6 px-2 font-[family-name:var(--font-code)] text-[0.7rem]"
                    onClick={() => onCopyVar(token)}
                  >
                    <span translate="no">{token}</span>
                    {copiedVar === token ? (
                      <span className="ml-1 text-[var(--color-status-success-fg)]">
                        {tr("Copied")}
                      </span>
                    ) : null}
                  </Button>
                ))}
              </div>
            </div>
          </div>

          <details className="rounded-md border border-[var(--color-border-subtle)] px-3 py-2">
            <summary className="cursor-pointer text-[0.78rem] font-semibold text-[var(--color-text-secondary)]">
              {tr("Advanced: host environment gate")}
            </summary>
            <div className="mt-2.5">
              <label htmlFor={`${uid}-env`} className={FIELD_LABEL}>
                {tr("Required host environment variables (comma-separated)")}
              </label>
              <Input
                id={`${uid}-env`}
                value={envInputValue}
                readOnly={busy}
                placeholder={tr("Leave blank to control this rule only from this page")}
                onChange={(e) => onEnvGateChange(e.target.value)}
                onBlur={onEnvGateBlur}
              />
              <p className={FIELD_HELP}>
                {tr(
                  "Optional. Every listed host environment variable must be non-empty for this rule to fire.",
                )}
              </p>
            </div>
          </details>
        </div>
      ) : null}
    </ConnPanel>
  );
}
