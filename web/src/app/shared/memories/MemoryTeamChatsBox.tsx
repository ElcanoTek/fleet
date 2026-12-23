import { t as tr } from "@/app/lib/i18n";
// MemoryTeamChatsBox — "Use in team chats" as a box: on a suggestion, and on
// the form that adds a memory. The user's team's chats may then use it too.

import { Checkbox } from "@/components/ui/checkbox";

export function MemoryTeamChatsBox({
  checked,
  disabled,
  describedBy,
  onChange,
}: {
  checked: boolean;
  disabled?: boolean;
  /** The text the box is about, when there are several. */
  describedBy?: string;
  onChange: (next: boolean) => void;
}) {
  return (
    <label className="hit-area-touch flex w-fit cursor-pointer items-center gap-1.5 text-[0.75rem] leading-[1.5] text-[var(--color-text-secondary)]">
      <Checkbox
        checked={checked}
        disabled={disabled}
        aria-describedby={describedBy}
        onCheckedChange={(next) => onChange(next === true)}
      />
      {tr("Use in team chats")}
    </label>
  );
}
