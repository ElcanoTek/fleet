import { getLanguage, sentenceStart } from "@/app/lib/i18n";

// When a message was sent or a reply finished, shown small and muted beside
// it. Kept short, because it sits in the transcript on every message: the
// time alone for today, with the day once it is another day, and with the
// year once it is another year. The full date, seconds and time zone are in
// the tooltip. All in the viewer's own locale and time zone.

const sameDay = (a: Date, b: Date) =>
  a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();

export function formatMessageTime(at: number, now: number = Date.now()): string {
  const d = new Date(at);
  const today = new Date(now);
  const time: Intl.DateTimeFormatOptions = { hour: "numeric", minute: "2-digit" };
  if (sameDay(d, today)) return d.toLocaleTimeString(getLanguage(), time);
  return d.toLocaleString(getLanguage(), {
    month: "short",
    day: "numeric",
    ...(d.getFullYear() === today.getFullYear() ? {} : { year: "numeric" }),
    ...time,
  });
}

// The tooltip starts with the weekday, so it takes a capital ("Lun, 14 dic 2026…").
export function formatMessageTimeFull(at: number): string {
  return sentenceStart(
    new Date(at).toLocaleString(getLanguage(), {
      weekday: "short",
      year: "numeric",
      month: "short",
      day: "numeric",
      hour: "numeric",
      minute: "2-digit",
      second: "2-digit",
      timeZoneName: "short",
    }),
  );
}

export function MessageTime({ at, align = "start" }: { at?: number; align?: "start" | "end" }) {
  if (!at || !Number.isFinite(at)) return null;
  return (
    <div
      className={[
        "mt-1 flex text-[0.68rem] leading-none text-[var(--color-text-muted)]",
        align === "end" ? "justify-end" : "justify-start",
      ].join(" ")}
    >
      <time data-testid="message-time" dateTime={new Date(at).toISOString()} title={formatMessageTimeFull(at)}>
        {formatMessageTime(at)}
      </time>
    </div>
  );
}
