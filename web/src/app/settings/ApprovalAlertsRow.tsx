// Settings → General → Approval alerts: per-user opt-out and per-rule mute
// switches so anyone can turn off email, Slack, or other workspace approval
// alerts for themselves without affecting teammates.

import { useEffect, useState } from "react";
import { t as tr } from "@/app/lib/i18n";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { responseErrorText } from "@/app/lib/responseError";
import { CodeChip, SetRow, SetSwitch } from "./ui/atoms";

type UserAlertRuleSummary = {
  name: string;
  server: string;
  source: string;
  audience: string;
};

type UserAlertPrefsPayload = {
  muted: boolean;
  muted_rules: string[];
  rules: UserAlertRuleSummary[];
};

export function ApprovalAlertsRow() {
  const [data, setData] = useState<UserAlertPrefsPayload | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    fetch("/api/approval-alert-prefs", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) return null;
        return (await res.json()) as UserAlertPrefsPayload;
      })
      .then((payload) => {
        if (
          live &&
          payload &&
          typeof payload === "object" &&
          Array.isArray(payload.rules)
        ) {
          setData({
            muted: Boolean(payload.muted),
            muted_rules: Array.isArray(payload.muted_rules) ? payload.muted_rules : [],
            rules: payload.rules,
          });
        }
      })
      .catch(() => {
        // Non-critical row on General settings: stay quiet if endpoint is unavailable.
      });
    return () => {
      live = false;
    };
  }, []);

  // Hide when the workspace has no active rules and the user has not muted anything.
  if (!data || (data.rules.length === 0 && !data.muted && data.muted_rules.length === 0)) {
    return null;
  }

  const save = async (muted: boolean, mutedRules: string[]) => {
    setSaving(true);
    setError(null);
    try {
      const res = await fetch("/api/approval-alert-prefs", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ muted, muted_rules: mutedRules }),
      });
      if (!res.ok) {
        throw new Error(await responseErrorText(res, tr("Couldn't save your approval alert preference.")));
      }
      const updated = (await res.json()) as Partial<UserAlertPrefsPayload>;
      setData({
        muted: Boolean(updated.muted),
        muted_rules: Array.isArray(updated.muted_rules) ? updated.muted_rules : [],
        rules: Array.isArray(updated.rules) ? updated.rules : [],
      });
    } catch (e: unknown) {
      setError(errorMessage(e, tr("Couldn't save your approval alert preference.")));
    } finally {
      setSaving(false);
    }
  };

  const toggleAll = () => {
    void save(!data.muted, data.muted_rules);
  };

  const toggleRule = (ruleName: string) => {
    const isMuted = data.muted_rules.includes(ruleName);
    const next = isMuted
      ? data.muted_rules.filter((r) => r !== ruleName)
      : [...data.muted_rules, ruleName];
    void save(data.muted, next);
  };

  return (
    <SetRow
      label={tr("Approval alerts")}
      desc={
        <div className="grid gap-2">
          <span>
            {tr(
              "Receive email, Slack, or other workspace alerts when a chat is waiting for your approval. Turn off to mute all approval alerts for you.",
            )}
          </span>
          {!data.muted && data.rules.length > 0 ? (
            <div className="grid gap-1.5 pt-1" data-testid="user-alert-rules-list">
              {data.rules.map((r) => {
                const enabled = !data.muted_rules.includes(r.name);
                return (
                  <div
                    key={r.name}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-[var(--color-border-subtle)] px-2.5 py-1.5"
                  >
                    <div className="flex flex-wrap items-center gap-1.5 text-[0.76rem] text-[var(--color-text-secondary)]">
                      <span className="font-medium text-[var(--color-text-primary)]" translate="no">
                        {r.name}
                      </span>
                      <CodeChip>{r.server}</CodeChip>
                    </div>
                    <SetSwitch
                      small
                      on={enabled}
                      disabled={saving}
                      label={tr("Receive alerts from {0}", [r.name])}
                      testId={`user-alert-rule-toggle-${r.name}`}
                      onToggle={() => toggleRule(r.name)}
                    />
                  </div>
                );
              })}
            </div>
          ) : null}
          {error ? (
            <span className="text-[0.74rem] text-[var(--color-status-error-fg)]">{error}</span>
          ) : null}
        </div>
      }
    >
      <SetSwitch
        on={!data.muted}
        disabled={saving}
        label={tr("Approval alerts")}
        testId="user-approval-alerts-toggle"
        onToggle={toggleAll}
      />
    </SetRow>
  );
}
