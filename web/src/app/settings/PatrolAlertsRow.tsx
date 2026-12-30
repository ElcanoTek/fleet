// Settings → General → Patrol alerts: the person's own switch for the browser
// notifications and emails about their patrols and timers
// (docs/PATROL-ALERTS.md). What the app shows is not switched off by it.

import { useEffect, useState } from "react";
import { t as tr } from "@/app/lib/i18n";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { responseErrorText } from "@/app/lib/responseError";
import { SetRow, SetSwitch } from "./ui/atoms";

type Prefs = { muted: boolean; push: boolean; email: boolean };

function asPrefs(payload: unknown): Prefs | null {
  if (!payload || typeof payload !== "object") return null;
  const p = payload as Partial<Prefs>;
  return { muted: p.muted === true, push: p.push === true, email: p.email === true };
}

export function PatrolAlertsRow() {
  const [prefs, setPrefs] = useState<Prefs | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    fetch("/api/patrol-alert-prefs", { cache: "no-store" })
      .then(async (res) => (res.ok ? asPrefs(await res.json()) : null))
      .then((p) => {
        if (live && p) setPrefs(p);
      })
      .catch(() => {
        // Not worth an error on the page: the row stays away.
      });
    return () => {
      live = false;
    };
  }, []);

  // Nothing to switch where the server can send neither, unless it is off.
  if (!prefs || (!prefs.push && !prefs.email && !prefs.muted)) return null;

  const toggle = async () => {
    const failed = tr("Couldn't save your patrol alert preference.");
    setSaving(true);
    setError(null);
    try {
      const res = await fetch("/api/patrol-alert-prefs", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ muted: !prefs.muted }),
      });
      if (!res.ok) throw new Error(await responseErrorText(res, failed));
      const saved = asPrefs(await res.json());
      if (saved) setPrefs(saved);
    } catch (e: unknown) {
      setError(errorMessage(e, failed));
    } finally {
      setSaving(false);
    }
  };

  return (
    <SetRow
      label={tr("Patrol alerts")}
      desc={
        <>
          {tr(
            "Get told when one of your patrols or timers fails, needs attention or is paused: with a browser notification if you turned those on, and by email if this server sends email. The Patrols page shows it either way.",
          )}
          {error ? <span className="mt-1 block text-[0.74rem] text-[var(--color-status-error-fg)]">{error}</span> : null}
        </>
      }
    >
      <SetSwitch on={!prefs.muted} disabled={saving} label={tr("Patrol alerts")} testId="patrol-alerts-toggle" onToggle={() => void toggle()} />
    </SetRow>
  );
}
