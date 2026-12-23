import { t as tr } from "@/app/lib/i18n";
import { useState } from "react";
import { Segmented } from "@/app/shared/ui/Segmented";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";

// Where a memory saved from a chat goes (Item D1): the user's own memory or
// the team learnings of the project the chat is in. Shared by both ways to
// save one, the chat's suggestions and the "Save to memory" action under a
// reply, so members learn one control for both.

/** The chat's project: the id to save to, the name to show, and whether a
 * team shares it, which decides the preselected destination. */
export type MemoryProject = { id: string; name: string; teamShared: boolean };

export type MemoryDestination = "personal" | "project";

const MEMORY_DESTINATIONS = [
  { value: "personal", label: tr("My memory") },
  { value: "project", label: tr("Team learnings") },
] as const;

/**
 * useMemoryDestination: inside a team-shared project TEAM LEARNINGS is
 * preselected, the destination the context implies (docs/TEAM-SHARING.md,
 * "Capturing one"): "this project is for testing purposes" is a fact about the
 * project. Anywhere else there is no team to learn anything, so My memory. The
 * picker always shows which, so the default is never a hidden one.
 *
 * Synced while rendering rather than read once at mount: on a boot restore the
 * projects list can land after the first render, and the picker must not sit
 * on a default computed from a project not loaded yet, nor may a late project
 * replace a choice already made (`touched`).
 */
export function useMemoryDestination(project: MemoryProject | null | undefined) {
  const teamShared = Boolean(project?.teamShared);
  const [destination, setDestination] = useState<MemoryDestination>(teamShared ? "project" : "personal");
  const [touched, setTouched] = useState(false);
  const [seenTeamShared, setSeenTeamShared] = useState(teamShared);
  if (teamShared !== seenTeamShared) {
    setSeenTeamShared(teamShared);
    if (!touched) setDestination(teamShared ? "project" : "personal");
  }
  const choose = (next: MemoryDestination) => {
    setTouched(true);
    setDestination(next);
  };
  return [destination, choose] as const;
}

// The visible "Save to:" choice: a segmented control rather than a default
// with an override somewhere else, because the one thing worse than the wrong
// default is not being able to see which one is about to happen.
export function MemoryDestinationPicker({
  project,
  projects,
  onProject,
  value,
  onChange,
  disabled,
}: {
  /** The project Team learnings stands for. */
  project: MemoryProject;
  /** The projects to choose it from: a chat in no project has no obvious one. */
  projects?: MemoryProject[];
  onProject?: (id: string) => void;
  value: MemoryDestination;
  onChange: (next: MemoryDestination) => void;
  disabled?: boolean;
}) {
  // Spans, not divs: this renders both as a block among the suggestions and
  // INLINE inside the message action row, where a <div> in that row's <span>
  // is invalid markup.
  return (
    <span className="mb-2 flex flex-wrap items-center gap-1.5">
      <span className="text-[0.7rem] text-[var(--color-card-text-muted)]">{tr("Save to:")}</span>
      <Segmented
        label={tr("Where to save this memory")}
        value={value}
        options={MEMORY_DESTINATIONS}
        onChange={onChange}
        disabled={disabled}
      />
      <span className="text-[0.68rem] text-[var(--color-card-text-muted)]">
        {value === "project" ? tr("everyone in {0}", [project.name]) : tr("only you, in every chat")}
      </span>
      {value === "project" && projects && projects.length > 1 ? (
        <NativeSelect
          size="sm"
          className="w-auto max-w-full"
          aria-label={tr("Project")}
          value={project.id}
          disabled={disabled}
          onChange={(e) => onProject?.(e.target.value)}
        >
          {projects.map((p) => (
            <NativeSelectOption key={p.id} value={p.id}>
              {p.name}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      ) : null}
    </span>
  );
}
