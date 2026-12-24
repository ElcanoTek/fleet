import { t as tr } from "@/app/lib/i18n";
// MemoryTeamChatsBar — allows every memory the list shows in team chats at
// once, or stops using them there (ADR-0129). Allowing takes a second press,
// which says who will be able to read them; stopping does not.

import { useState } from "react";
import { setMemoriesTeamChats, type UserMemory } from "@/app/shared/lib/memoriesApi";
import { Button } from "@/components/ui/button";
import { memoryRequestError } from "./memoryRequestError";

export function MemoryTeamChatsBar({
  listed,
  removing,
  onChanged,
}: {
  /** The memories on screen, as filtered and searched. */
  listed: UserMemory[];
  /** The list is of those already allowed. */
  removing: boolean;
  onChanged: () => void;
}) {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const ids = listed
    .filter((m) => m.retired_at == null && !m.expired && Boolean(m.team_chats) === removing)
    .map((m) => m.id);
  // One memory has its own button on its row.
  const several = ids.length > 1;
  if (!several && !error) return null;

  const apply = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await setMemoriesTeamChats(ids, !removing, tr("Unable to update memories"));
      setAsking(false);
    } catch (err) {
      setError(memoryRequestError(err, tr("Unable to update memories")));
    } finally {
      setBusy(false);
      // A long list goes in several requests, so a failure may follow a change.
      onChanged();
    }
  };

  const label = removing
    ? tr("Stop using {0} memories in team chats", [ids.length]) // never-one: `several`
    : tr("Use {0} memories in team chats", [ids.length]); // never-one: `several`
  return (
    <div data-testid="memory-team-chats" className="grid gap-1.5 text-[0.75rem] leading-[1.5]">
      {asking && !removing ? (
        <p role="status" className="m-0 text-[var(--color-text-secondary)]">
          {tr("In a chat others in your team can read, the assistant may repeat these memories in its replies.")}
        </p>
      ) : null}
      {several ? (
        <span className="flex flex-wrap items-center gap-1.5">
          <Button
            size="xs"
            variant={asking ? "secondary" : "ghost"}
            className="hit-area-touch border-border"
            disabled={busy}
            onClick={() => (removing || asking ? void apply() : setAsking(true))}
          >
            {busy ? tr("Saving...") : label}
          </Button>
          {asking && !removing ? (
            <Button size="xs" variant="ghost" className="hit-area-touch" disabled={busy} onClick={() => setAsking(false)}>
              {tr("Cancel")}
            </Button>
          ) : null}
        </span>
      ) : null}
      {error ? (
        <p role="alert" className="m-0 text-[var(--color-danger-text)]">
          {error}
        </p>
      ) : null}
    </div>
  );
}
