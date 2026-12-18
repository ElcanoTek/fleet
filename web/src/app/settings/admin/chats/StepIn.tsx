import { t as tr } from "@/app/lib/i18n";
// How an administrator steps into someone else's chat (ADR-0115, ADR-0117).
// Three ways, each saying plainly who will see it and whether the assistant
// reads it:
//
//   - a pinned note: stays above the conversation for the chat's people until
//     it is removed; the assistant never reads it;
//   - a message to the assistant: starts a turn as the chat's owner, labelled
//     as the administrator's, always asking the owner before anything that
//     needs approval;
//   - a notice: one line in the conversation, which the assistant never reads.
//
// Nothing here types as the owner.

import { useCallback, useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { localizeError } from "@/app/lib/i18n/errors";
import { responseErrorText } from "@/app/lib/responseError";
import { usePageMemory, usePageMemoryObject } from "@/app/shared/hooks/usePageMemory";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { Icon } from "@/app/shared/ui/Icon";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

import { FormActions, InlineConfirmButton, MissingFieldsHint, SETTINGS_INPUT, Segmented } from "../../ui/atoms";
import { ConnPanel } from "../../ui/panels";
import { formatAgo } from "../lib";
import { chatUrl, sendJSON, type AdminChat, type AdminNote, type AdminRequest } from "./api";

export const NOTE_MAX = 2000;

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="grid gap-1 text-[0.78rem] font-medium text-[var(--color-text-secondary)]">
      <span className="flex flex-wrap items-baseline justify-between gap-x-3">
        <span>{label}</span>
        {hint ? <span className="font-normal text-[var(--color-text-muted)]">{hint}</span> : null}
      </span>
      {children}
    </label>
  );
}

export function Status({ text, tone }: { text: string | null; tone: "ok" | "error" }) {
  if (!text) return null;
  return (
    <p
      role={tone === "error" ? "alert" : "status"}
      className={cn("m-0 text-[0.75rem]", tone === "error" ? "text-[var(--color-danger)]" : "text-[var(--color-text-muted)]")}
    >
      {text}
    </p>
  );
}

// useRequestFollower polls an admin request until it is settled (and, for a
// message, until its turn has ended), reporting each step.
//
// One request at a time: following a new one stops following the last. The
// request being followed is kept in the open chat's memory under `keepAs`
// (#2105 QA), and polling stops when the panel goes, so a panel that opens
// again (after a look at another tab) reads the request again and goes on
// following it, as if it had never closed. A request recorded after its
// panel closed is picked up the same way.
type Followed = { id: string; started: number };

export function useRequestFollower(onDone: () => void, keepAs: string) {
  const [status, setStatus] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  const [followed, setFollowed] = usePageMemoryObject<Followed>(`${keepAs}.follow`);
  const timer = useRef<number | null>(null);
  // The request this panel is polling, and a count that makes every older
  // poll (a request followed before, or a panel since closed) stop.
  const following = useRef<string | null>(null);
  const run = useRef(0);
  const mounted = useRef(false);
  const done = useRef(onDone);
  useEffect(() => {
    done.current = onDone;
  }, [onDone]);

  // Follows request `id` from here on, stopping any older poll. `first` is
  // the request as just recorded; without it the request is read first.
  const track = useCallback(
    (id: string, started: number, first: AdminRequest | null) => {
      // A request recorded after its panel closed is only kept: the panel
      // that opens next follows it.
      if (!mounted.current) return;
      run.current += 1;
      const gen = run.current;
      if (timer.current !== null) window.clearTimeout(timer.current);
      timer.current = null;
      following.current = id;
      const current = () => run.current === gen;
      const settle = () => setFollowed((cur) => (cur && cur.id === id ? null : cur));
      // A request's result is a line the server recorded in English
      // ("archived the chat"); each is a known server message, so it reads
      // in the interface language (localizeError), as its failure does.
      const describe = (r: AdminRequest): [string, boolean] => {
        if (r.state === "failed") return [tr("Failed: {0}", [localizeError(r.result ?? "")]), true];
        if (r.state === "pending") return [tr("Waiting for the server…"), false];
        if (r.state === "running") return [tr("The server is carrying it out…"), false];
        if (r.kind !== "message") return [tr("Done: {0}", [localizeError(r.result ?? "")]), true];
        if (r.input_state === "queued") return [tr("Queued in the chat (waits for any running turn)…"), false];
        // A message steered into a running turn is still running, as
        // `fleet chats` reads it.
        if (r.input_state === "running" || r.input_state === "injected") return [tr("The turn is running…"), false];
        return [turnEndedText(r.input_state), true];
      };
      const check = () => {
        fetch(`/api/admin/chat-requests/${encodeURIComponent(id)}`, { cache: "no-store" })
          .then(async (res) => {
            if (!res.ok) throw new Error(await responseErrorText(res, tr("Couldn’t check the request")));
            const body = (await res.json()) as { request: AdminRequest };
            if (current()) step(body.request);
          })
          .catch((err: unknown) => {
            if (!current()) return;
            setStatus(errorMessage(err, tr("Couldn’t check the request")));
            setFailed(true);
            settle();
          });
      };
      const step = function step(r: AdminRequest): void {
        const [text, finished] = describe(r);
        setStatus(text);
        setFailed(r.state === "failed");
        // Each step reloads the chat, so the conversation above shows the
        // message arriving and the reply being written.
        done.current();
        if (finished) {
          settle();
          return;
        }
        if (Date.now() - started > 10 * 60 * 1000) {
          setStatus(tr("Still going after 10 minutes; check the chat later."));
          settle();
          return;
        }
        timer.current = window.setTimeout(() => {
          if (current()) check();
        }, 2000);
      };
      if (first) step(first);
      else check();
    },
    [setFollowed],
  );

  const follow = useCallback(
    (first: AdminRequest) => {
      const started = Date.now();
      setFollowed({ id: first.id, started });
      track(first.id, started, first);
    },
    [track, setFollowed],
  );

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      run.current += 1;
      if (timer.current !== null) window.clearTimeout(timer.current);
      timer.current = null;
      following.current = null;
    };
  }, []);
  // A request kept for this form that this panel is not polling (it was
  // followed by a panel since closed): read it again and follow it.
  const keptId = followed?.id ?? null;
  const keptStarted = followed?.started ?? 0;
  useEffect(() => {
    if (keptId !== null && following.current !== keptId) track(keptId, keptStarted, null);
  }, [keptId, keptStarted, track]);
  return { status, failed, follow, setStatus, setFailed };
}

// turnEndedText says how an administrator's message ended, by its queue
// row's state: a whole sentence for each, never the state's English name.
function turnEndedText(state: string | undefined): string {
  switch (state) {
    case "completed":
      return tr("The turn ended.");
    case "cancelled":
      return tr("The message was cancelled.");
    case undefined:
    case "":
      // The row is gone, as `fleet chats` says.
      return tr("The queued message is gone: its chat or its owner’s account was deleted, or its finished record was purged.");
    default:
      // A state this build does not know (a newer server's) shows as sent.
      return tr("The turn ended ({0}).", [state]);
  }
}

/** postRequest records an admin request (message, stop, transfer, delete…). */
export async function postRequest(chatId: string, body: Record<string, unknown>): Promise<AdminRequest | null> {
  const res = await sendJSON<{ request: AdminRequest }>(chatUrl(chatId, "/requests"), "POST", body);
  return res?.request ?? null;
}

// Reach says, for the way of stepping in that is selected, who sees it and
// whether the assistant reads it — the two facts an administrator has to get
// right before writing into someone else's chat.
function Reach({ people, assistant }: { people: string; assistant: "reads" | "never" }) {
  return (
    <ul className="m-0 flex list-none flex-wrap gap-x-4 gap-y-1 p-0 text-[0.75rem] text-[var(--color-text-secondary)]" data-testid="step-in-reach">
      <li className="flex items-center gap-1.5">
        <Icon name="users" className="size-3.5 shrink-0 text-[var(--color-text-muted)]" />
        {people}
      </li>
      <li className="flex items-center gap-1.5">
        <Icon name={assistant === "reads" ? "sparkles" : "lock"} className="size-3.5 shrink-0 text-[var(--color-text-muted)]" />
        {assistant === "reads" ? tr("The assistant reads it and replies") : tr("The assistant never reads it")}
      </li>
    </ul>
  );
}

export type StepInMode = "note" | "message" | "notice";

export function StepIn({
  chat,
  note,
  mode,
  onMode,
  onChanged,
}: {
  chat: AdminChat;
  note: AdminNote | null;
  mode: StepInMode;
  onMode: (m: StepInMode) => void;
  onChanged: () => void;
}) {
  return (
    <ConnPanel className="mb-0">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <h3 className="m-0 text-[0.95rem] font-semibold text-[var(--color-text-primary)]">{tr("Step in")}</h3>
        <div className="max-w-full overflow-x-auto">
        <Segmented<StepInMode>
          label={tr("How to step in")}
          value={mode}
          onChange={onMode}
          options={[
            { value: "note", label: tr("Pin a note") },
            { value: "message", label: tr("Message the assistant") },
            { value: "notice", label: tr("Add a notice") },
          ]}
        />
        </div>
      </div>
      {/* The three forms stay mounted, the chosen one shown: a message being
          followed goes on being followed, and the conversation above
          refreshed with each step, while a note or a notice is written. */}
      <div className="mt-3">
        <div hidden={mode !== "note"}>
          <NoteForm chat={chat} note={note} onChanged={onChanged} />
        </div>
        <div hidden={mode !== "message"}>
          <MessageForm chat={chat} onChanged={onChanged} />
        </div>
        <div hidden={mode !== "notice"}>
          <NoticeForm chat={chat} onChanged={onChanged} />
        </div>
      </div>
    </ConnPanel>
  );
}

// NoteDraft is what an administrator has typed into the note form, with the
// note it was made from. It is kept in the open chat's memory (usePageMemory),
// so a look at another tab, or at another way of stepping in, does not lose
// it. Nothing kept means nothing typed: the form then shows the note as it is.
type NoteDraft = {
  text: string;
  // The note this draft was made from (its version; 0 = none pinned). The
  // chat is re-read every few seconds, so `note` may be newer than the draft:
  // a save sends this version and the server refuses it if another
  // administrator has pinned, replaced or removed the note since.
  at: number;
  baseText: string;
  // After this form's own write the server has answered but `note` is still
  // the chat as it was read before: `behind` is that older version, which is
  // not someone else's change. It is kept with the draft, so a look at
  // another tab before the chat is read again does not mistake the old note
  // for someone else's, and it is forgotten as soon as `note` moves on, to
  // this form's write or to anyone's later one.
  behind?: number;
};

// Nothing typed into it: the draft still says what the note it was made from said.
const untyped = (d: NoteDraft) => d.text.trim() === d.baseText;

function NoteForm({ chat, note, onChanged }: { chat: AdminChat; note: AdminNote | null; onChanged: () => void }) {
  const [kept, setKept] = usePageMemoryObject<NoteDraft>("note.draft");
  const [busy, setBusy] = usePageMemory<boolean>("note.busy", false);
  const [status, setStatus] = useState<{ text: string; error: boolean } | null>(null);
  const hintId = useId();
  const current = note?.version ?? 0;
  const behind = kept?.behind;
  useEffect(() => {
    if (behind !== undefined && current !== behind) {
      setKept((cur) => (cur && cur.behind === behind ? { text: cur.text, at: cur.at, baseText: cur.baseText } : cur));
    }
  }, [behind, current, setKept]);
  const outrun = (d: NoteDraft) => current !== d.at && current !== d.behind;
  // A draft nobody has typed into follows the note as it changes: once the
  // note has moved on from it, it is dropped and the form shows the note as
  // it is (not while this form's own write is out: its answer moves the draft
  // itself). A draft in progress is kept, with a warning and a way to start
  // over.
  const following: NoteDraft = { text: note?.text ?? "", at: current, baseText: note?.text ?? "" };
  const stale = kept !== null && outrun(kept) && untyped(kept) && !busy;
  useEffect(() => {
    if (!stale) return;
    setKept((cur) => (cur && current !== cur.at && current !== cur.behind && untyped(cur) ? null : cur));
  }, [stale, current, setKept]);
  const draft = kept && !stale ? kept : following;
  const text = draft.text;
  const trimmed = text.trim();
  const unchanged = draft.at !== 0 && trimmed === draft.baseText;
  const moved = outrun(draft);
  const setText = (value: string) => setKept({ ...draft, text: value });
  const startOver = () => setKept(null);
  const tooLong = [...trimmed].length > NOTE_MAX;
  // A write moves the draft onto the note it produced. The text is replaced
  // only if it still holds what was there when the write was sent, so what
  // was typed meanwhile (even after leaving the tab and coming back) stays.
  const rebase = (sentText: string, to: NoteDraft) =>
    setKept((cur) => (cur === null || cur.text === sentText ? to : { ...to, text: cur.text }));

  const run = async (fn: () => Promise<unknown>, ok: string) => {
    setBusy(true);
    try {
      await fn();
      setStatus({ text: ok, error: false });
      onChanged();
    } catch (err) {
      setStatus({ text: errorMessage(err, tr("The change failed")), error: true });
    } finally {
      setBusy(false);
    }
  };
  const pin = (e: FormEvent) => {
    e.preventDefault();
    void run(
      async () => {
        const res = await sendJSON<{ note: AdminNote }>(chatUrl(chat.id, "/note"), "PUT", { text: trimmed, expect_version: draft.at });
        if (res) rebase(text, { text: res.note.text, at: res.note.version, baseText: res.note.text, behind: current });
      },
      draft.at !== 0 ? tr("Note updated. It shows as new in the chat.") : tr("Note pinned to the chat."),
    );
  };
  const unpin = () => {
    void run(async () => {
      // Against the note this form is showing, so a replacement another
      // administrator has just pinned is not what gets removed.
      await sendJSON(`${chatUrl(chat.id, "/note")}?expect_version=${draft.at}`, "DELETE");
      rebase(text, { text: "", at: 0, baseText: "", behind: current });
    }, tr("Note removed from the chat."));
  };
  return (
    <form className="grid gap-2.5" onSubmit={pin} data-testid="step-in-note">
      <Reach
        people={chat.multiplayer ? tr("Everyone in the chat sees it, pinned above the conversation") : tr("{0} sees it, pinned above the conversation", [chat.owner_email])}
        assistant="never"
      />
      {moved ? (
        <p role="alert" className="m-0 flex flex-wrap items-center gap-x-2 gap-y-1 text-[0.75rem] text-[var(--color-danger)]" data-testid="admin-note-stale">
          <span className="min-w-0">{tr("Another administrator changed this note while you were writing. Saving now will be refused.")}</span>
          <Button type="button" variant="ghost" size="xs" onClick={startOver}>
            {tr("Start from the current note")}
          </Button>
        </p>
      ) : null}
      <Field label={tr("Note")} hint={tr("{0} / {1}", [[...trimmed].length, NOTE_MAX])}>
        <textarea
          className={cn(SETTINGS_INPUT, "min-h-[5.5rem]")}
          value={text}
          onChange={(e) => setText(e.target.value)}
          placeholder={tr("For example: I moved your morning patrol to 07:00. Reply to the card above when you’re back and it will carry on.")}
          aria-invalid={tooLong || undefined}
          data-testid="admin-note-text"
        />
      </Field>
      <FormActions
        className="justify-between"
        hint={
          tooLong ? (
            <span id={hintId} className="min-w-0 flex-[1_1_auto] text-right text-[0.72rem] text-[var(--color-danger)]">
              {/* never-one: NOTE_MAX is 2000. */}
              {tr("A note is at most {0} characters.", [NOTE_MAX])}
            </span>
          ) : (
            <MissingFieldsHint id={hintId} missing={trimmed ? [] : [tr("Note")]} />
          )
        }
      >
        {draft.at !== 0 ? <InlineConfirmButton label={tr("Unpin")} confirmLabel={tr("Confirm unpin")} onConfirm={unpin} disabled={busy} testId="admin-note-unpin" /> : null}
        <Button type="submit" size="sm" disabled={busy || !trimmed || unchanged || tooLong} aria-describedby={hintId} data-testid="admin-note-pin">
          <Icon name="pin" className="size-3.5" />
          {draft.at !== 0 ? tr("Update note") : tr("Pin note")}
        </Button>
      </FormActions>
      <Status tone={status?.error ? "error" : "ok"} text={status?.text ?? null} />
    </form>
  );
}

function MessageForm({ chat, onChanged }: { chat: AdminChat; onChanged: () => void }) {
  const [message, setMessage] = usePageMemory<string>("message.text", "");
  const [reason, setReason] = usePageMemory<string>("message.reason", "");
  const [busy, setBusy] = usePageMemory<boolean>("message.busy", false);
  const { status, failed, follow, setStatus, setFailed } = useRequestFollower(onChanged, "message");
  const hintId = useId();
  const canMessage = !chat.archived && !chat.lockdown;
  const missing = [message.trim() ? "" : tr("Message"), reason.trim() ? "" : tr("Reason")].filter(Boolean);

  const send = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setStatus(null);
    try {
      const req = await postRequest(chat.id, { kind: "message", message, reason });
      if (req) follow(req);
      // Sent: cleared, unless something new was typed while it was on its way.
      setMessage((cur) => (cur === message ? "" : cur));
    } catch (err) {
      setStatus(errorMessage(err, tr("The change failed")));
      setFailed(true);
    } finally {
      setBusy(false);
    }
  };
  if (!canMessage) {
    return (
      <p className="m-0 text-[0.8rem] text-[var(--color-text-secondary)]" data-testid="step-in-message-off">
        {chat.lockdown
          ? tr("A Lockdown chat takes no administrator messages. Pin a note to reach its owner instead.")
          : tr("An archived chat takes no administrator messages. Restore it first, or pin a note.")}
      </p>
    );
  }
  return (
    <form className="grid gap-2.5" onSubmit={send} data-testid="step-in-message">
      <Reach people={tr("{0} sees it, marked as yours, and the reply", [chat.owner_email])} assistant="reads" />
      <p className="m-0 text-[0.75rem] leading-[1.55] text-[var(--color-text-muted)]">
        {tr("The turn runs as {0}, with their connections. Anything that needs approval asks them first, whatever the chat’s approval setting.", [chat.owner_email])}
      </p>
      <Field label={tr("Message")}>
        <textarea
          className={cn(SETTINGS_INPUT, "min-h-[5.5rem]")}
          value={message}
          onChange={(e) => setMessage(e.target.value)}
          data-testid="admin-chat-message"
        />
      </Field>
      <Field label={tr("Reason")} hint={tr("recorded and shown in the chat")}>
        <input className={SETTINGS_INPUT} value={reason} onChange={(e) => setReason(e.target.value)} data-testid="admin-chat-reason" />
      </Field>
      <FormActions hint={<MissingFieldsHint id={hintId} missing={missing} />}>
        <Button type="submit" size="sm" disabled={busy || missing.length > 0} aria-describedby={hintId}>
          <Icon name="arrow-up" className="size-3.5" />
          {tr("Send message")}
        </Button>
      </FormActions>
      <Status tone={failed ? "error" : "ok"} text={status} />
    </form>
  );
}

function NoticeForm({ chat, onChanged }: { chat: AdminChat; onChanged: () => void }) {
  const [notice, setNotice] = usePageMemory<string>("notice.text", "");
  const [busy, setBusy] = usePageMemory<boolean>("notice.busy", false);
  const [status, setStatus] = useState<{ text: string; error: boolean } | null>(null);
  const hintId = useId();
  const post = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      await sendJSON(chatUrl(chat.id, "/notice"), "POST", { text: notice });
      setNotice((cur) => (cur === notice ? "" : cur));
      setStatus({ text: tr("Notice posted."), error: false });
      onChanged();
    } catch (err) {
      setStatus({ text: errorMessage(err, tr("The change failed")), error: true });
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="grid gap-2.5" onSubmit={post} data-testid="step-in-notice">
      <Reach people={tr("A line in the conversation, where the chat’s people will scroll past it")} assistant="never" />
      <Field label={tr("Notice")}>
        <input className={SETTINGS_INPUT} value={notice} onChange={(e) => setNotice(e.target.value)} maxLength={1000} data-testid="admin-notice-text" />
      </Field>
      <FormActions hint={<MissingFieldsHint id={hintId} missing={notice.trim() ? [] : [tr("Notice")]} />}>
        <Button type="submit" size="sm" variant="outline" disabled={busy || !notice.trim()} aria-describedby={hintId}>
          {tr("Post notice")}
        </Button>
      </FormActions>
      <Status tone={status?.error ? "error" : "ok"} text={status?.text ?? null} />
    </form>
  );
}

// PinnedNoteCard is the note as the administrator sees it: what it says, who
// pinned it, and whether anyone in the chat has acknowledged it.
export function PinnedNoteCard({ note, onEdit }: { note: AdminNote; onEdit: () => void }) {
  return (
    <div
      className="rounded-[var(--radius-lg)] border border-[color-mix(in_srgb,var(--color-accent)_34%,var(--color-border))] bg-[color-mix(in_srgb,var(--color-accent)_7%,transparent)] px-3.5 py-3"
      data-testid="admin-pinned-note"
    >
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
        <span className="flex min-w-0 items-center gap-1.5 text-[0.7rem] font-semibold uppercase tracking-[0.07em] text-[var(--color-text-secondary)]">
          <Icon name="pin" className="size-3.5 shrink-0 text-[var(--color-accent)]" />
          {tr("Pinned note")}
        </span>
        <Button type="button" variant="ghost" size="xs" onClick={onEdit}>
          <Icon name="edit" className="size-3" />
          {tr("Edit")}
        </Button>
      </div>
      <p className="mb-0 mt-1.5 whitespace-pre-wrap text-[0.86rem] leading-[1.55] text-[var(--color-text-primary)] [overflow-wrap:anywhere]">{note.text}</p>
      <p className="mb-0 mt-2 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[0.72rem] text-[var(--color-text-muted)]">
        <span className="min-w-0 [overflow-wrap:anywhere]">{tr("{0} · {1}", [note.author, formatAgo(note.updated_at)])}</span>
        <span aria-hidden="true">·</span>
        {note.seen_at ? (
          <span className="flex items-center gap-1 text-[var(--color-success)]" data-testid="admin-note-seen">
            <Icon name="check" className="size-3 shrink-0" />
            <span className="min-w-0 [overflow-wrap:anywhere]">{tr("Seen by {0} {1}", [note.seen_by ?? "", formatAgo(note.seen_at)])}</span>
          </span>
        ) : (
          <span data-testid="admin-note-unseen">{tr("Not acknowledged yet")}</span>
        )}
      </p>
    </div>
  );
}
