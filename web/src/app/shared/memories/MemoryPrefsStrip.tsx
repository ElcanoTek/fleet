import { t as tr } from "@/app/lib/i18n";
// MemoryPrefsStrip — the user's own two memory settings. Automatic saving only
// acts on what the suggestions find, so it is off while they are.

import { useEffect, useId, useState } from "react";
import { getMemoryPrefs, putMemoryPrefs, type MemoryPrefs } from "@/app/shared/lib/memoriesApi";
import { Switch } from "@/components/ui/switch";
import { memoryRequestError } from "./memoryRequestError";

function PrefRow({
  label,
  description,
  checked,
  disabled,
  onToggle,
}: {
  label: string;
  description: string;
  checked: boolean;
  disabled: boolean;
  onToggle: () => void;
}) {
  const id = useId();
  return (
    <div className="flex items-start justify-between gap-4">
      <div className="min-w-0 flex-1">
        <label htmlFor={id} className="text-[0.8125rem] font-medium text-[var(--color-text-primary)]">
          {label}
        </label>
        <p id={`${id}-about`} className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-text-muted)]">
          {description}
        </p>
      </div>
      <Switch
        id={id}
        className="mt-0.5"
        aria-describedby={`${id}-about`}
        checked={checked}
        disabled={disabled}
        onCheckedChange={onToggle}
      />
    </div>
  );
}

export function MemoryPrefsStrip() {
  const [prefs, setPrefs] = useState<MemoryPrefs | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    getMemoryPrefs(tr("Unable to load memory settings")).then(
      (loaded) => {
        if (!cancelled) setPrefs(loaded);
      },
      (err: unknown) => {
        if (!cancelled) setError(memoryRequestError(err, tr("Unable to load memory settings")));
      },
    );
    return () => {
      cancelled = true;
    };
  }, []);

  // The switch moves when the server has it, so it never shows a setting that
  // was not saved.
  const change = async (patch: Partial<MemoryPrefs>) => {
    setSaving(true);
    setError(null);
    try {
      setPrefs(await putMemoryPrefs(patch, tr("Unable to save memory settings")));
    } catch (err) {
      setError(memoryRequestError(err, tr("Unable to save memory settings")));
    } finally {
      setSaving(false);
    }
  };

  return (
    <section
      aria-label={tr("Memory settings")}
      data-testid="memory-prefs"
      className="mb-3 grid gap-3 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3.5 py-3"
    >
      {prefs ? (
        <>
          <PrefRow
            label={tr("Suggest memories from my chats")}
            description={tr("After a reply, the assistant may offer to remember a lasting fact from what you typed.")}
            checked={prefs.auto_suggest}
            disabled={saving}
            onToggle={() => void change({ auto_suggest: !prefs.auto_suggest })}
          />
          <PrefRow
            label={tr("Auto-save my preferences & rules (with Undo)")}
            description={tr("Saves only preferences, rules and facts about who you are that you typed yourself, never in a team’s project, and shows an Undo in the chat each time. It never replaces or retires a memory you have. Needs suggestions to be on.")}
            checked={prefs.auto_save_preferences}
            disabled={saving || !prefs.auto_suggest}
            onToggle={() => void change({ auto_save_preferences: !prefs.auto_save_preferences })}
          />
        </>
      ) : error ? null : (
        <p className="m-0 text-[0.75rem] text-[var(--color-text-muted)]">{tr("Loading memory settings…")}</p>
      )}
      {error ? (
        <p role="alert" className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-danger-text)]">
          {error}
        </p>
      ) : null}
    </section>
  );
}
