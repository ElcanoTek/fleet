import { useState } from "react";
import { t as tr } from "@/app/lib/i18n";
import { readPref, writePref } from "@/app/shared/lib/storage";

// Says, once, that the sidebar changed, over what changed. Undo puts the old
// way back (Customize has the same switch); Got it closes it for this account
// in this browser. After `UNTIL` nobody is left to tell: the notices, and what
// their callers compare to show them, can be deleted.
const UNTIL = Date.UTC(2027, 2, 1) / 1000;

const BUTTON =
  "hit-area-touch rounded px-1 text-[var(--color-link)] transition hover:underline focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]";

export function ChangeNotice({
  id,
  text,
  account,
  now,
  onUndo,
}: {
  /** Names the change: the test id, and the key it is remembered under. */
  id: "project-order" | "ready-mark";
  text: string;
  account: string;
  /** Unix seconds. */
  now: number;
  onUndo: () => void;
}) {
  const me = account.trim().toLowerCase();
  const key = `fleet.changeNotice.${id}`;
  const [closed, setClosed] = useState(() => readPref(key) === me);
  if (closed || !me || now >= UNTIL) return null;
  return (
    <div
      role="note"
      data-testid={`${id}-notice`}
      className="mx-1 mb-1 rounded-md bg-[var(--color-overlay-soft)] px-1.5 py-1 text-[0.75rem] leading-snug text-[var(--color-text-secondary)]"
    >
      <span className="block">{text}</span>
      <span className="-ms-1 whitespace-nowrap">
        <button type="button" className={BUTTON} onClick={onUndo}>
          {tr("Undo")}
        </button>
        <button
          type="button"
          className={BUTTON}
          onClick={() => {
            writePref(key, me);
            setClosed(true);
          }}
        >
          {tr("Got it")}
        </button>
      </span>
    </div>
  );
}
