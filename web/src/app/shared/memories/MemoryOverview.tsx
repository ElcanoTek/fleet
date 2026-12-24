import { memoryKindLabel } from "@/app/lib/i18n/ownedLabels";
import { formatNumber } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
import { MEMORY_KINDS, type ChatMemoryUse, type UserMemory } from "@/app/shared/lib/memoriesApi";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { chatMemoryText, memoryCounts, memorySummaryText, type MemoryFilter } from "./memoryStatus";

const FILTERS: { id: MemoryFilter; label: string }[] = [
  { id: "active", label: tr("All active\u0004memories") },
  { id: "always", label: tr("Always included\u0004memories") },
  { id: "relevance", label: tr("Matched by relevance\u0004memories") },
  { id: "expired", label: tr("Expired\u0004memories") },
  { id: "retired", label: tr("Retired\u0004memories") },
];
const AUTO_FILTER = { id: "auto" as const, label: tr("Auto-extracted\u0004memories") };
const TEAM_FILTER = { id: "team" as const, label: tr("Team chats") };

/** What a chat is given of the user's memories, and the list's filters. */
export function MemoryOverview({
  memories,
  injectionCap,
  filter,
  onFilter,
  kind,
  onKind,
  inTeam = false,
  chat = null,
}: {
  memories: UserMemory[];
  injectionCap: number | null;
  filter: MemoryFilter;
  onFilter: (next: MemoryFilter) => void;
  kind: string;
  onKind: (next: string) => void;
  /** The user has a team, so there are team chats to filter by. */
  inTeam?: boolean;
  /** How the chat the manager was opened from uses the memories. */
  chat?: ChatMemoryUse | null;
}) {
  const counts = memoryCounts(memories);
  const chatLine = chatMemoryText(chat, counts.team);
  // What fleet noticed by itself, once there is some, or while it is the list
  // on screen (the last one was just deleted).
  const filters = [
    ...FILTERS,
    ...(counts.auto > 0 || filter === "auto" ? [AUTO_FILTER] : []),
    ...(inTeam ? [TEAM_FILTER] : []),
  ];
  return (
    <div className="grid gap-2">
      {chatLine ? (
        <p
          data-testid="memory-chat-use"
          className="m-0 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-3 py-2 text-[0.75rem] leading-[1.5] text-[var(--color-text-primary)]"
        >
          {chatLine}
        </p>
      ) : null}
      <p data-testid="memory-summary" className="m-0 text-[0.75rem] leading-[1.5] text-[var(--color-text-secondary)]">
        {memorySummaryText(counts, injectionCap)}
      </p>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <div className="flex flex-wrap items-center gap-1" role="group" aria-label={tr("Filter memories")}>
          {filters.map((f) => (
            <button
              key={f.id}
              type="button"
              aria-pressed={filter === f.id}
              onClick={() => onFilter(f.id)}
              className="pill-btn hit-area-touch h-6 px-2.5 text-[0.72rem]"
            >
              {f.label} <span className="tabular-nums">{formatNumber(counts[f.id])}</span>
            </button>
          ))}
        </div>
        <NativeSelect
          size="sm"
          className="w-auto"
          aria-label={tr("Filter by kind")}
          value={kind}
          onChange={(e) => onKind(e.target.value)}
        >
          <NativeSelectOption value="">{tr("All kinds")}</NativeSelectOption>
          {MEMORY_KINDS.map((k) => (
            <NativeSelectOption key={k} value={k}>
              {memoryKindLabel(k)}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
    </div>
  );
}
