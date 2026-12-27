import { t as tr } from "@/app/lib/i18n";
// SettingsSearch — Google-style quick search bar across all Settings sections
// (and Admin settings when the signed-in user is an administrator). Press "/"
// anywhere outside an input to focus, arrow keys to move, Enter to jump, and
// Escape to close.

import { useEffect, useId, useMemo, useRef, useState } from "react";
import { useRouter } from "@/app/lib/navigation";
import { useClientConfig } from "@/app/lib/useClientConfig";
import { Icon } from "@/app/shared/ui/Icon";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Kbd } from "@/components/ui/kbd";
import { isComposing } from "@/app/shared/ui/escapeLayers";
import { ConnBadge } from "./ui/atoms";
import { useIsAdmin } from "./useIsAdmin";
import {
  getSettingsSearchEntries,
  searchSettingsEntries,
  type SettingsSearchEntry,
} from "./settingsSearchIndex";

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
}

export function SettingsSearch() {
  const router = useRouter();
  const adminState = useIsAdmin();
  const isAdmin = adminState === "admin";
  const listboxId = useId();
  const containerRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  const [query, setQuery] = useState("");
  const [open, setOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(0);

  const { demoMode } = useClientConfig(false);
  const entries = useMemo(() => getSettingsSearchEntries(isAdmin, demoMode), [isAdmin, demoMode]);
  const results = useMemo(() => searchSettingsEntries(entries, query), [entries, query]);
  const showDropdown = open && query.trim().length > 0;

  // Focus search when pressing "/" outside of an input field.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey || isEditableTarget(e.target)) {
        return;
      }
      e.preventDefault();
      inputRef.current?.focus();
      inputRef.current?.select();
      setOpen(true);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  // Close dropdown on outside click.
  useEffect(() => {
    if (!showDropdown) return;
    const onPointerDown = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    return () => document.removeEventListener("mousedown", onPointerDown);
  }, [showDropdown]);

  const navigateTo = (entry: SettingsSearchEntry) => {
    setOpen(false);
    setQuery("");
    setActiveIndex(0);
    router.push(entry.href);
  };

  const clampedIndex = results.length > 0 ? Math.min(activeIndex, results.length - 1) : -1;

  return (
    <div
      ref={containerRef}
      className="relative mb-5 max-w-[34rem]"
      data-testid="settings-search"
    >
      <div className="relative flex items-center">
        <Icon
          name="search"
          className="pointer-events-none absolute start-3 size-4 text-[var(--color-text-muted)]"
        />
        <Input
          ref={inputRef}
          type="search"
          role="combobox"
          aria-autocomplete="list"
          aria-expanded={showDropdown}
          aria-controls={showDropdown ? listboxId : undefined}
          aria-activedescendant={
            showDropdown && clampedIndex >= 0
              ? `${listboxId}-opt-${results[clampedIndex].id}`
              : undefined
          }
          aria-label={tr("Search settings")}
          placeholder={
            isAdmin
              ? tr("Search settings and admin controls…")
              : tr("Search settings…")
          }
          value={query}
          className="ps-9 pe-14"
          data-testid="settings-search-input"
          onFocus={() => setOpen(true)}
          onChange={(e) => {
            setQuery(e.target.value);
            setActiveIndex(0);
            setOpen(true);
          }}
          onKeyDown={(e) => {
            if (isComposing(e.nativeEvent)) return;
            if (e.key === "Escape") {
              if (showDropdown || query) {
                e.preventDefault();
                e.stopPropagation();
                if (showDropdown) {
                  setOpen(false);
                } else {
                  setQuery("");
                }
              }
              return;
            }
            if (!showDropdown || results.length === 0) return;
            if (e.key === "ArrowDown") {
              e.preventDefault();
              setActiveIndex((prev) => (prev + 1) % results.length);
            } else if (e.key === "ArrowUp") {
              e.preventDefault();
              setActiveIndex((prev) => (prev - 1 + results.length) % results.length);
            } else if (e.key === "Enter" && clampedIndex >= 0) {
              e.preventDefault();
              navigateTo(results[clampedIndex]);
            }
          }}
        />
        <div className="absolute end-2 flex items-center gap-1">
          {query ? (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-6 px-1.5 text-[0.72rem]"
              aria-label={tr("Clear search")}
              onClick={() => {
                setQuery("");
                setActiveIndex(0);
                inputRef.current?.focus();
              }}
            >
              <Icon name="close" className="size-3.5" />
            </Button>
          ) : (
            <Kbd aria-hidden="true">/</Kbd>
          )}
        </div>
      </div>

      {showDropdown ? (
        <div
          id={listboxId}
          role="listbox"
          aria-label={tr("Matching settings")}
          className="absolute inset-x-0 top-[calc(100%+0.35rem)] z-30 max-h-[24rem] overflow-y-auto rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface-1)] p-1.5 shadow-lg"
          data-testid="settings-search-results"
        >
          {results.length === 0 ? (
            <div className="px-3 py-4 text-center text-[0.8rem] text-[var(--color-text-muted)]">
              {tr("No settings match your search.")}
            </div>
          ) : (
            results.map((entry, idx) => {
              const active = idx === clampedIndex;
              return (
                <button
                  key={entry.id}
                  id={`${listboxId}-opt-${entry.id}`}
                  type="button"
                  role="option"
                  aria-selected={active}
                  data-testid={`settings-search-result-${entry.id}`}
                  className={[
                    "flex w-full flex-col gap-0.5 rounded-[var(--radius-md)] px-3 py-2 text-start transition",
                    active
                      ? "bg-[color-mix(in_srgb,var(--color-primary)_16%,transparent)] text-[var(--color-text-primary)]"
                      : "text-[var(--color-text-primary)] hover:bg-[var(--rail-hover)]",
                  ].join(" ")}
                  onMouseEnter={() => setActiveIndex(idx)}
                  onMouseDown={(e) => {
                    // Prevent input blur from closing before click fires.
                    e.preventDefault();
                  }}
                  onClick={() => navigateTo(entry)}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-[0.84rem] font-semibold">{entry.title}</span>
                    <div className="flex items-center gap-1.5">
                      {entry.adminOnly ? (
                        <ConnBadge variant="overridden">{tr("Admin")}</ConnBadge>
                      ) : null}
                      <span className="text-[0.72rem] text-[var(--color-text-muted)]">
                        {entry.section}
                      </span>
                    </div>
                  </div>
                  <span className="text-[0.74rem] leading-[1.4] text-[var(--color-text-muted)]">
                    {entry.description}
                  </span>
                </button>
              );
            })
          )}
        </div>
      ) : null}
    </div>
  );
}
