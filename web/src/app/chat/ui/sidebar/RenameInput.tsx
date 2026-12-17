import { useEffect, useRef } from "react";
import { useFocusBackToRow } from "@/app/shared/ui/focusAfterEdit";
import { RENAME_INPUT_CLASS } from "./classes";

// The rename field of a sidebar row: a chat or a project in its list, or one
// kept at the top of the sidebar (docs/SIDEBAR.md), drawn in place of the row
// while it is renamed. It takes the focus (Rename starts from the row's ⋯
// menu), selects the name, saves on Enter or when it loses the focus, and
// Escape leaves the name as it was. Ended by Enter or Escape, it hands the
// focus back to the row's ⋯ button (focusAfterEdit.ts): the field goes, and
// the focus would otherwise go with it, to the page.
export function RenameInput({
  label,
  value,
  onCommit,
  onCancel,
}: {
  label: string;
  value: string;
  onCommit: (value: string) => void;
  onCancel: () => void;
}) {
  const ref = useRef<HTMLInputElement | null>(null);
  useEffect(() => {
    ref.current?.focus();
  }, []);
  useFocusBackToRow(ref);
  return (
    <input
      ref={ref}
      aria-label={label}
      className={RENAME_INPUT_CLASS}
      // Uncontrolled: it is drawn afresh for each rename, so the name it
      // starts from is the current one.
      defaultValue={value}
      onFocus={(e) => e.currentTarget.select()}
      onBlur={(e) => onCommit(e.currentTarget.value)}
      onKeyDown={(e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          onCommit(e.currentTarget.value);
        } else if (e.key === "Escape") {
          e.preventDefault();
          onCancel();
        }
      }}
    />
  );
}
