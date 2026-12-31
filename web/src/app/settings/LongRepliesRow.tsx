// Settings → General → Long replies: the person's own switch for the browser
// notification that a long reply finished (docs/PUSH-NOTIFICATIONS.md). The
// sidebar's Ready mark is not switched off by it.

import { useEffect, useState } from "react";
import { t as tr } from "@/app/lib/i18n";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { responseErrorText } from "@/app/lib/responseError";
import { SetRow, SetSwitch } from "./ui/atoms";

type Prefs = { muted: boolean; push: boolean };

function asPrefs(payload: unknown): Prefs | null {
  if (!payload || typeof payload !== "object") return null;
  const p = payload as Partial<Prefs>;
  return { muted: p.muted === true, push: p.push === true };
}

export function LongRepliesRow() {
  const [prefs, setPrefs] = useState<Prefs | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    fetch("/api/reply-alert-prefs", { cache: "no-store" })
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

  // Nothing to switch where the server sends no notifications, unless it is off.
  if (!prefs || (!prefs.push && !prefs.muted)) return null;

  const toggle = async () => {
    const failed = tr("Couldn't save your long reply preference.");
    setSaving(true);
    setError(null);
    try {
      const res = await fetch("/api/reply-alert-prefs", {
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
      label={tr("Long replies")}
      desc={
        <>
          {tr(
            "With browser notifications on, get one when a reply that took more than two minutes finishes and you are not looking at that chat.",
          )}
          {error ? <span className="mt-1 block text-[0.74rem] text-[var(--color-status-error-fg)]">{error}</span> : null}
        </>
      }
    >
      <SetSwitch on={!prefs.muted} disabled={saving} label={tr("Long replies")} testId="long-replies-toggle" onToggle={() => void toggle()} />
    </SetRow>
  );
}
