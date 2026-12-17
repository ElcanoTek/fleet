import { useEffect, useRef } from "react";
import { RENAME_INPUT_CLASS } from "./classes";

// The rename field of a chat or project kept at the top of the sidebar
// (docs/SIDEBAR.md): its row's menu offers Rename there too, and the list's
// own field is not drawn for something listed only at the top. The same field
// as the list rows': it takes the focus (Rename starts from a menu), selects
// the name, saves on Enter or when it loses the focus, and Escape leaves the
// name as it was.
export function TopRenameInput({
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
  return (
    <input
      ref={ref}
      aria-label={label}
      className={RENAME_INPUT_CLASS}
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
