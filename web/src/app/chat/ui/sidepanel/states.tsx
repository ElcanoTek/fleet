import { t as tr } from "@/app/lib/i18n";

export function Loading() {
  return <p className="p-4 text-[0.8125rem] text-[var(--color-text-muted)]">{tr("Loading…")}</p>;
}

export function CannotShow() {
  return (
    <p role="alert" className="p-4 text-[0.8125rem] text-[var(--color-text-secondary)]">
      {tr("This file can’t be shown here. Try downloading it.")}
    </p>
  );
}
