import { useState } from "react";
import { t as tr } from "@/app/lib/i18n";
import { readPref, writePref } from "@/app/shared/lib/storage";

// Projects used to be listed by when each was last edited, and are now listed
// by the person's own latest activity (docs/PROJECTS.md, "Projects in the
// rail"). This says so, once, over the list it changed: Undo goes back to the
// old order (Customize has the same switch), Got it closes it for this account
// in this browser. After `UNTIL` nobody is left to tell, and the notice and
// its caller's comparison can be deleted.
const SEEN_KEY = "fleet.projectOrderNotice.v1";
const UNTIL = Date.UTC(2027, 2, 1) / 1000;

const BUTTON =
  "hit-area-touch rounded px-1 text-[var(--color-link)] transition hover:underline focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]";

export function ProjectOrderNotice({
  account,
  now,
  onUndo,
}: {
  account: string;
  /** Unix seconds. */
  now: number;
  onUndo: () => void;
}) {
  const me = account.trim().toLowerCase();
  const [closed, setClosed] = useState(() => readPref(SEEN_KEY) === me);
  if (closed || !me || now >= UNTIL) return null;
  return (
    <div
      role="note"
      data-testid="project-order-notice"
      className="mx-1 mb-1 rounded-md bg-[var(--color-overlay-soft)] px-1.5 py-1 text-[0.75rem] leading-snug text-[var(--color-text-secondary)]"
    >
      <span className="block">{tr("The projects you used last now come first.")}</span>
      <span className="-ms-1 whitespace-nowrap">
        <button type="button" className={BUTTON} onClick={onUndo}>
          {tr("Undo")}
        </button>
        <button
          type="button"
          className={BUTTON}
          onClick={() => {
            writePref(SEEN_KEY, me);
            setClosed(true);
          }}
        >
          {tr("Got it")}
        </button>
      </span>
    </div>
  );
}
