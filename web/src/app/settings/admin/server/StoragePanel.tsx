import { responseErrorText } from "@/app/lib/responseError";
import { formatList, t as tr, tCount, formatNumber } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
// Storage panel for Settings → Admin → Server: byte accounting for the
// fleet data trees (chat attachment uploads, orchestrator temp uploads,
// per-conversation workspaces), the largest workspaces with owner/pinned
// context, and a "clean up now" action that deletes old temporary chats
// and sweeps aged files nothing still uses. Chats the retention sweep keeps
// (pinned, archived, project, Multiplayer, shared, with a patrol or timer)
// are never touched — the server enforces that; the copy here just says so.

import { useEffect, useState } from "react";

import { Link } from "@/app/lib/Link";
import { InlineConfirmButton } from "../../ui/atoms";
import { AdminStats, ConnGroup, type AdminStat } from "../../ui/panels";
import { NoticeBanner } from "@/app/shared/ui/NoticeBanner";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Separator } from "@/components/ui/separator";
import { formatBytes } from "../lib";
import { errorMessage } from "@/app/shared/lib/errorMessage";

// MAX_CLEANUP_DAYS is the server's maxStorageCleanupDays
// (internal/httpapi/admin_storage.go): 100 years. A larger cutoff overflowed
// the server's duration and deleted recent conversations, so the server now
// refuses it; the form never sends one.
const MAX_CLEANUP_DAYS = 36500;

// cleanupDays turns what was typed into the cutoff the server accepts: a
// whole number of days from 1 to MAX_CLEANUP_DAYS.
function cleanupDays(raw: string): number {
  const n = Math.trunc(Number(raw));
  if (!Number.isFinite(n) || n < 1) return 1;
  return Math.min(n, MAX_CLEANUP_DAYS);
}

type StorageTree = { path: string; bytes: number; files: number };

type StorageWorkspaceRow = {
  conversation_id: string;
  bytes: number;
  title?: string;
  user_email?: string;
  pinned: boolean;
  orphaned: boolean;
};

type StorageResponse = {
  disk_total_bytes: number;
  disk_available_bytes: number;
  uploads: StorageTree;
  temp_uploads: StorageTree;
  workspaces: StorageTree;
  conversations_total: number;
  conversations_pinned: number;
  conversations_protected: number;
  reclaimable_conversations: number;
  default_days: number;
  largest_workspaces: StorageWorkspaceRow[] | null;
  // How far the server has got recording which chats use which uploads
  // after an upgrade. Until it is complete no upload is removed.
  upload_references?: { complete: boolean; through_id: number; upto_id: number };
};

type CleanupResponse = {
  deleted_conversations: number;
  removed_upload_files: number;
  removed_temp_files: number;
  removed_workspaces: number;
  bytes_freed: number;
};

// Above this share of the disk, the panel's tone flips to a warning so the
// operator notices before boxdoctor starts failing health checks (85/95%).
const CHAT_DATA_WARN_FRACTION = 0.5;

/** "12 conversations (3 pinned)": each count picks its own form, so the
 * noun and the participle agree with it ("1 conversación (1 fijada)"). */
function conversationsPinnedText(total: number, pinned: number): string {
  if (total === 1) return tCount(pinned, "1 conversation (1 pinned)", "1 conversation ({1} pinned)", [total, pinned]);
  // never-one: {0} is the total; one conversation returns above.
  return tCount(pinned, "{0} conversations (1 pinned)", "{0} conversations ({1} pinned)", [total, pinned]);
}

export function StoragePanel({ allowCleanup = true }: { allowCleanup?: boolean } = {}) {
  const [data, setData] = useState<StorageResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [days, setDays] = useState(30);
  const [deleteChats, setDeleteChats] = useState(true);
  const [sweepFiles, setSweepFiles] = useState(true);
  const [cleaning, setCleaning] = useState(false);
  const [result, setResult] = useState<string | null>(null);
  // A failed cleanup is reported next to the button that ran it. It used to
  // land in `error`, the LOAD failure state, which unmounts the whole panel
  // and reads "Storage statistics unavailable: cleanup failed" — the stats
  // were fine; the cleanup was not.
  const [cleanupError, setCleanupError] = useState<string | null>(null);

  const load = (isStale: () => boolean) =>
    fetch("/api/admin/storage", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("storage request failed: {0}", [res.status]));
        const parsed = (await res.json()) as StorageResponse;
        // Guard the shape: an older server (or a proxy error page) must
        // degrade to the error banner, not crash the whole settings page.
        if (!parsed || typeof parsed !== "object" || !parsed.uploads || !parsed.workspaces || !parsed.temp_uploads) {
          throw new Error(tr("storage stats unavailable on this server"));
        }
        return parsed;
      })
      .then((next) => {
        if (isStale()) return;
        setData(next);
        setDays((d) => (d === 30 && next.default_days > 0 ? next.default_days : d));
        setError(null);
      })
      .catch((err: unknown) => {
        if (!isStale()) setError(errorMessage(err, tr("storage stats unavailable")));
      });

  useEffect(() => {
    let stale = false;
    void load(() => stale);
    return () => {
      stale = true;
    };
  }, []);

  const runCleanup = async () => {
    setCleaning(true);
    setResult(null);
    setCleanupError(null);
    try {
      const res = await fetch("/api/admin/storage/cleanup", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          older_than_days: days,
          delete_conversations: deleteChats,
          sweep_files: sweepFiles,
        }),
      });
      if (!res.ok) {
        throw new Error(await responseErrorText(res, tr("Request failed")));
      }
      const out = (await res.json()) as CleanupResponse;
      setResult(
        // The counts are a list, in the language's own commas and "and".
        tr("Removed {0} — {1} freed.", [
          formatList([
            tCount(out.deleted_conversations, "{0} conversation", "{0} conversations", [formatNumber(out.deleted_conversations)]),
            tCount(out.removed_workspaces, "{0} workspace dir", "{0} workspace dirs", [formatNumber(out.removed_workspaces)]),
            tCount(out.removed_upload_files + out.removed_temp_files, "{0} file", "{0} files", [formatNumber(out.removed_upload_files + out.removed_temp_files)]),
          ]),
          formatBytes(out.bytes_freed),
        ]),
      );
      void load(() => false);
    } catch (err) {
      setCleanupError(errorMessage(err, tr("cleanup failed")));
    } finally {
      setCleaning(false);
    }
  };

  // The server computes reclaimable_conversations at ITS default cutoff
  // (default_days), not at whatever number is in the box — so the count is
  // only quoted while the two agree. Quoting it under a different cutoff was
  // a confident wrong number.
  const previewAtDefault = data !== null && days === data.default_days;

  const chatDataBytes = data
    ? data.uploads.bytes + data.temp_uploads.bytes + data.workspaces.bytes
    : 0;
  const heavy =
    data !== null &&
    data.disk_total_bytes > 0 &&
    chatDataBytes > data.disk_total_bytes * CHAT_DATA_WARN_FRACTION;

  const items: AdminStat[] = data
    ? [
        {
          title: tr("Chat data on disk"),
          value: formatBytes(chatDataBytes),
          sub: tCount(data.disk_available_bytes, "1 B free of {1}", "{0} free of {1}", [formatBytes(data.disk_available_bytes), formatBytes(data.disk_total_bytes)]),
        },
        {
          title: tr("Attachment uploads"),
          value: formatBytes(data.uploads.bytes),
          sub: tCount(data.uploads.files, "{0} file", "{0} files", [formatNumber(data.uploads.files)]),
        },
        {
          title: tr("Task file uploads"),
          value: formatBytes(data.temp_uploads.bytes),
          sub: tCount(data.temp_uploads.files, "{0} file", "{0} files", [formatNumber(data.temp_uploads.files)]),
        },
        {
          title: tr("Workspaces"),
          value: formatBytes(data.workspaces.bytes),
          sub: conversationsPinnedText(data.conversations_total, data.conversations_pinned),
        },
      ]
    : [];

  return (
    <ConnGroup>
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <h3 className="m-0 text-[0.98rem] font-semibold text-[var(--color-text-primary)]">{tr("Storage")}</h3>
      </div>

      {error ? (
        <NoticeBanner tone="danger" data-testid="storage-error">{tr("Storage statistics unavailable:")}{" "}{error}</NoticeBanner>
      ) : !data ? (
        <p className="text-sm text-[var(--color-text-muted)]" data-testid="storage-loading">{tr("Loading storage statistics…")}</p>
      ) : (
        <div data-testid="storage-panel">
          {heavy ? (
            <NoticeBanner tone="warning" data-testid="storage-heavy-warning">
              {tr("Chat data is using {0}, more than half of this disk. You can delete old data below.", [formatBytes(chatDataBytes)])}
            </NoticeBanner>
          ) : null}
          {data.upload_references && !data.upload_references.complete ? (
            <NoticeBanner tone="warning" data-testid="storage-upload-references-pending">
              {tr("Files uploaded in chats are not being removed yet: the server is still recording which chats use them (message {0} of {1} checked). Until it finishes, the hourly cleanup and the cleanup below keep every file uploaded in a chat.", [data.upload_references.through_id, data.upload_references.upto_id])}
            </NoticeBanner>
          ) : null}
          <AdminStats items={items} />

          {data.largest_workspaces && data.largest_workspaces.length > 0 ? (
            <div className="mt-5 border-t border-[var(--color-border)] pt-4">
              <h4 className="m-0 mb-2 text-[0.85rem] font-semibold text-[var(--color-text-primary)]">{tr("Largest conversation workspaces")}</h4>
              <ul className="m-0 list-none p-0 text-sm">
                {data.largest_workspaces.map((w) => (
                  <li
                    key={w.conversation_id}
                    className="flex flex-col gap-0.5 border-b border-[var(--color-border)] py-2 last:border-b-0 sm:flex-row sm:items-baseline sm:justify-between sm:gap-3"
                  >
                    <span className="min-w-0 break-words text-[var(--color-text-secondary)] sm:truncate">
                      {w.orphaned ? tr("(orphaned — reclaimed on next sweep)") : w.title || tr("(untitled)")}
                      {w.user_email ? <span className="text-[var(--color-text-muted)]"> · {w.user_email}</span> : null}
                      {w.pinned ? <span className="text-[var(--color-text-muted)]"> {tr("· pinned\u0004conversation")}</span> : null}
                    </span>
                    <span className="shrink-0 font-medium tabular-nums text-[var(--color-text-primary)]">
                      {formatBytes(w.bytes)}
                    </span>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          {allowCleanup ? (
            <div className="mt-5">
              <Separator className="mb-4" />
              <h4 className="m-0 mb-1 text-[0.85rem] font-semibold text-[var(--color-text-primary)]">{tr("Delete old data")}</h4>
              <p className="m-0 mb-3 text-[0.8rem] text-[var(--color-text-muted)]">
                {tr("Permanently deletes chats with no activity for longer than the number of days below, and uploaded files that old that no remaining chat or live task uses. Pinned, archived, project and Multiplayer chats, chats shared by link or with your team, and chats with a patrol or timer are always kept.")}{" "}
                <span data-testid="storage-cleanup-preview">
                  {previewAtDefault
                    // never-one: days is the server's default cutoff here, a fixed 30 (storageCleanupDefaultDays).
                    ? tCount(
                      data.reclaimable_conversations,
                      "A cleanup at {0} days would remove {1} conversation.",
                      "A cleanup at {0} days would remove {1} conversations.",
                      [days, data.reclaimable_conversations],
                    )
                    // Two counts: days chooses here, the conversations by tCount.
                    : days === 1
                      ? tCount(
                        data.reclaimable_conversations,
                        "At the default {0}-day cutoff a cleanup would remove 1 conversation; the count at 1 day isn't known until it runs.",
                        "At the default {0}-day cutoff a cleanup would remove {1} conversations; the count at 1 day isn't known until it runs.",
                        [data.default_days, data.reclaimable_conversations],
                      )
                      // never-one: {2} is days, which reads "1 day" in its own pair above.
                      : tCount(
                        data.reclaimable_conversations,
                        "At the default {0}-day cutoff a cleanup would remove 1 conversation; the count at {2} days isn't known until it runs.",
                        "At the default {0}-day cutoff a cleanup would remove {1} conversations; the count at {2} days isn't known until it runs.",
                        [data.default_days, data.reclaimable_conversations, days],
                      )}
                </span>
              </p>
              <div className="flex flex-wrap items-center gap-3">
                <Label
                  className="flex items-center gap-1.5 text-[0.8rem] font-normal text-[var(--color-text-secondary)]"
                  htmlFor="cleanupDays"
                >
                  {tr("Cutoff")}
                  <Input
                    id="cleanupDays"
                    type="number"
                    min={1}
                    max={MAX_CLEANUP_DAYS}
                    step={1}
                    value={days}
                    onChange={(e) => setDays(cleanupDays(e.target.value))}
                    className="h-8 w-16 px-2 py-1 text-[0.8rem]"
                  />
                  {tr("days")}
                </Label>
                <div className="flex items-center gap-1.5">
                  <Checkbox
                    id="cleanupDeleteChats"
                    checked={deleteChats}
                    onCheckedChange={(v) => setDeleteChats(v === true)}
                  />
                  <Label
                    htmlFor="cleanupDeleteChats"
                    className="cursor-pointer text-[0.8rem] font-normal text-[var(--color-text-secondary)]"
                  >
                    {tr("Delete unpinned chats")}
                  </Label>
                </div>
                <div className="flex items-center gap-1.5">
                  <Checkbox
                    id="cleanupSweepFiles"
                    checked={sweepFiles}
                    onCheckedChange={(v) => setSweepFiles(v === true)}
                  />
                  <Label
                    htmlFor="cleanupSweepFiles"
                    className="cursor-pointer text-[0.8rem] font-normal text-[var(--color-text-secondary)]"
                  >
                    {tr("Delete old uploaded files")}
                  </Label>
                </div>
                {/* Cleanup deletes chats and files for good, so it takes the
                    same two-click inline confirmation as every other
                    irreversible action in Settings — no native dialog. */}
                <InlineConfirmButton
                  label={cleaning ? tr("Deleting…") : tr("Delete old data")}
                  confirmLabel={tr("Permanently delete")}
                  disabled={cleaning || (!deleteChats && !sweepFiles)}
                  onConfirm={() => void runCleanup()}
                  testId="storage-cleanup-run"
                />
              </div>
              {result ? (
                <p className="m-0 mt-3 text-[0.8rem] text-[var(--color-text-secondary)]" data-testid="storage-cleanup-result" role="status">
                  {result}
                </p>
              ) : null}
              {cleanupError ? (
                <NoticeBanner tone="danger" className="mt-3" data-testid="storage-cleanup-error" role="alert">
                  {tr("Cleanup failed:")}{" "}{cleanupError}
                </NoticeBanner>
              ) : null}
            </div>
          ) : (
            <p
              className="m-0 mt-5 border-t border-[var(--color-border)] pt-3 text-[0.78rem] text-[var(--color-text-muted)]"
              data-testid="storage-readonly-note"
            >
              {rich("To prune old conversations or reclaim workspace files, go to {0}.", (
                <Link
                  href="/settings/admin/server"
                  className="font-medium text-[var(--color-accent)] hover:underline"
                >
                  {tr("Settings → Admin → Server")}
                </Link>
              ))}
            </p>
          )}
        </div>
      )}
    </ConnGroup>
  );
}
