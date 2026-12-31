import { formatNumber, getLanguage, tCount } from "@/app/lib/i18n";
// Pure formatting helpers for the orchestrator view. Ported from moc's
// assets/js/utils.js. The HTML-escaping helpers are intentionally dropped:
// React escapes text content by default, so there is no innerHTML path to
// guard. What remains is the date/number/size formatting + the email regex
// + ANSI stripping the log viewer needs.

export function formatDate(dateStr: string | null | undefined): string {
  if (!dateStr) return "-";
  try {
    const d = new Date(dateStr);
    if (isNaN(d.getTime())) return "-";
    // Minutes are enough visually ("7/14/2026, 3:32 PM") — the backend keeps
    // the exact timestamp; seconds were display bloat.
    return d.toLocaleString(getLanguage(), {
      year: "numeric",
      month: "numeric",
      day: "numeric",
      hour: "numeric",
      minute: "2-digit",
    });
  } catch {
    return "-";
  }
}

// Time-first stamp for the task list ("9:00 AM · 7/20/2026"): the time of
// day is the salient part and the date qualifies it; the middle dot keeps the
// two visually separate.
export function formatTimeFirst(dateStr: string | null | undefined): string {
  if (!dateStr) return "-";
  const d = new Date(dateStr);
  if (isNaN(d.getTime())) return "-";
  const time = d.toLocaleTimeString(getLanguage(), { hour: "numeric", minute: "2-digit" });
  return `${time} · ${d.toLocaleDateString(getLanguage())}`;
}

// When something happened, for a tooltip: the time alone today, else the day
// with it ("4:12 PM", "Dec 29, 4:12 PM").
export function formatWhen(ms: number, nowMs: number): string {
  const d = new Date(ms);
  const time = { hour: "numeric", minute: "2-digit" } as const;
  return d.toDateString() === new Date(nowMs).toDateString()
    ? d.toLocaleTimeString(getLanguage(), time)
    : d.toLocaleString(getLanguage(), { month: "short", day: "numeric", ...time });
}

export function truncate(str: string | null | undefined, maxLength = 60): string {
  if (!str) return "";
  return str.length > maxLength ? str.slice(0, maxLength) + "..." : str;
}

export function isValidEmail(email: unknown): boolean {
  if (!email || typeof email !== "string") return false;
  return /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email);
}

// formatFileSize is a size shown alone (a file's, a limit's), as short as it
// reads: up to `decimals` decimals, none when they are zero, so 1024 bytes
// is "1 KB". A word after a size agrees with it in Spanish and Portuguese,
// and its one-form is chosen by the size in bytes (docs/LOCALIZATION.md), so
// this never fills a message with such a word: formatBytes does, writing
// every unit above a byte with decimals. Bytes are a count of their own
// ("1 byte", "512 bytes").
export function formatFileSize(bytes: number, decimals = 2): string {
  const k = 1024;
  if (bytes < k) return tCount(bytes, "{0} byte", "{0} bytes", [formatNumber(bytes)]);
  const dm = decimals < 0 ? 0 : decimals;
  const sizes = ["", "KB", "MB", "GB", "TB"];
  const i = Math.min(Math.floor(Math.log(bytes) / Math.log(k)), sizes.length - 1);
  return formatNumber(bytes / Math.pow(k, i), { maximumFractionDigits: dm, useGrouping: false }) + " " + sizes[i];
}

// Matching the ESC control char (U+001B) is the whole point of an ANSI
// sanitizer, so no-control-regex has nothing to warn us about here. The
// Unicode escape the rule's help suggests is already what we use — oxlint
// flags the escape too — so the rule is suppressed with the intent stated
// rather than turned off repo-wide.
// eslint-disable-next-line no-control-regex -- ESC (U+001B) is the SGR-sequence introducer this sanitizer exists to strip; matching it is the point.
const ANSI_ESCAPE = /\u001b\[[0-9;]*m/g;

export function stripAnsiCodes(text: string | null | undefined): string {
  if (!text) return text ?? "";
  // Strip real terminal color codes only (ESC[..m). We deliberately do NOT also
  // strip bare "[..m" without the ESC byte: chat-server output always carries
  // the ESC prefix, and a bare-bracket pass mangles legitimate log text like
  // model ids ("claude-opus-4-8[1m]") or "[42m headroom".
  return text.replace(ANSI_ESCAPE, "");
}

// Truncates a filename for display, preserving the extension. From moc's
// file-upload helper.
export function truncateFilename(name: string, maxLen = 35): string {
  if (name.length <= maxLen) return name;
  const ext = name.lastIndexOf(".");
  if (ext > 0) {
    const extension = name.slice(ext);
    const base = name.slice(0, ext);
    const available = maxLen - extension.length - 3;
    if (available > 0) return base.slice(0, available) + "..." + extension;
  }
  return name.slice(0, maxLen - 3) + "...";
}
