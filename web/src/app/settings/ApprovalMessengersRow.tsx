// Settings → General → Approve from Slack or Microsoft Teams
// (docs/SLACK-APPROVALS.md, docs/TEAMS-APPROVALS.md): link the person's own
// account in a connected chat app, mute its messages, unlink. One row per app
// the server names; none while the operator has connected none.

import { useCallback, useEffect, useState } from "react";
import { getLanguage, t as tr } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
import { responseErrorText } from "@/app/lib/responseError";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { InlineConfirmButton, SetRow, SetSwitch } from "./ui/atoms";

type Messenger = {
  name: string;
  label: string;
  available: boolean;
  linked: boolean;
  member_name?: string;
  workspace_name?: string;
  language?: string;
  muted: boolean;
};

type LinkCode = { command: string; expires_at: number };

/** How often the row looks whether the code was used, while one is shown. */
export const LINK_POLL_MS = 3_000;

const urlOf = (name: string, tail = "") => `/api/approval-messengers/${encodeURIComponent(name)}${tail}`;

async function readMessengers(): Promise<Messenger[] | null> {
  try {
    const res = await fetch("/api/approval-messengers", { cache: "no-store" });
    if (!res.ok) return null;
    const body = (await res.json()) as { messengers?: unknown };
    return Array.isArray(body?.messengers) ? (body.messengers as Messenger[]) : null;
  } catch {
    return null; // an optional row: stay quiet when it cannot be read
  }
}

export function ApprovalMessengersRow() {
  const [list, setList] = useState<Messenger[]>([]);

  useEffect(() => {
    let live = true;
    void readMessengers().then((found) => {
      if (!live || !found) return;
      setList(found);
      // The messages follow the interface language, chosen on this page.
      const language = getLanguage();
      for (const m of found) {
        if (!m.linked || m.language === language) continue;
        void fetch(urlOf(m.name), {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ language }),
        }).catch(() => {});
      }
    });
    return () => {
      live = false;
    };
  }, []);

  const update = useCallback((next: Messenger) => {
    setList((prev) => prev.map((m) => (m.name === next.name ? next : m)));
  }, []);

  return list.map((m) => <MessengerRow key={m.name} m={m} onChange={update} />);
}

function MessengerRow({ m, onChange }: { m: Messenger; onChange: (next: Messenger) => void }) {
  const [code, setCode] = useState<LinkCode | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // While a code is shown the other half happens in the app: look for it, and
  // take the code away when it is used or over.
  useEffect(() => {
    if (!code) return;
    let live = true;
    const id = window.setInterval(() => {
      if (Date.now() / 1000 >= code.expires_at) {
        setCode(null);
        setError(tr("The code expired before it was used. Get a new one."));
        return;
      }
      if (document.visibilityState !== "visible") return;
      void readMessengers().then((found) => {
        const now = found?.find((x) => x.name === m.name);
        if (!live || !now?.linked) return;
        setCode(null);
        onChange(now);
      });
    }, LINK_POLL_MS);
    return () => {
      live = false;
      window.clearInterval(id);
    };
  }, [code, m.name, onChange]);

  const send = async (path: string, init: RequestInit, failed: string): Promise<unknown> => {
    setBusy(true);
    setError(null);
    try {
      const res = await fetch(path, { ...init, headers: { "Content-Type": "application/json" } });
      if (!res.ok) throw new Error(await responseErrorText(res, failed));
      return await res.json();
    } catch (e: unknown) {
      setError(errorMessage(e, failed));
      return null;
    } finally {
      setBusy(false);
    }
  };

  const link = async () => {
    const got = await send(
      urlOf(m.name, "/code"),
      { method: "POST", body: JSON.stringify({ language: getLanguage() }) },
      tr("Couldn't get a code. Try again."),
    );
    if (got) setCode(got as LinkCode);
  };
  const setMuted = async (muted: boolean) => {
    const got = await send(
      urlOf(m.name),
      { method: "PUT", body: JSON.stringify({ muted }) },
      tr("Couldn't save your approval alert preference."),
    );
    if (got) onChange(got as Messenger);
  };
  const unlink = async () => {
    const got = await send(urlOf(m.name), { method: "DELETE" }, tr("Couldn't unlink. Try again."));
    if (got) onChange(got as Messenger);
  };

  const name = <bdi translate="no">{m.member_name}</bdi>;
  const workspace = <bdi translate="no">{m.workspace_name}</bdi>;

  return (
    <SetRow
      label={tr("Approve from {0}", [m.label])}
      desc={
        <div className="grid gap-2" data-testid={`approval-messenger-${m.name}`}>
          <span>
            {tr(
              "Get a direct message in {0} when a chat is waiting for your approval, and approve or reject it there. The message shows the whole request, such as the full text of an email, and stays in your {0} history.",
              [m.label],
            )}
          </span>
          {m.linked ? (
            <span className="text-[var(--color-text-primary)]">{rich("Linked as {0} in {1}.", name, workspace)}</span>
          ) : null}
          {!m.available ? <span>{tr("{0} cannot be reached right now.", [m.label])}</span> : null}
          {code ? (
            <div className="grid justify-items-start gap-1.5 rounded-md border border-[var(--color-border-subtle)] px-2.5 py-2">
              <span>
                {m.name === "slack"
                  ? tr("In {0}, type this command in any conversation and send it. Only you see it:", [m.label])
                  : tr("In {0}, open your chat with the app and send it this message:", [m.label])}
              </span>
              <span className="flex max-w-full flex-wrap items-center gap-1.5">
                <code
                  dir="ltr"
                  translate="no"
                  data-testid="messenger-link-command"
                  className="rounded-[0.3rem] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-2 py-1 font-[family-name:var(--font-code)] text-[0.86rem] text-[var(--color-text-primary)] [overflow-wrap:anywhere]"
                >
                  {code.command}
                </code>
                <CopyButton value={code.command} label={tr("Copy")} copiedLabel={tr("Copied")} />
              </span>
              <span>{tr("The code works once and expires in 10 minutes. Do not share it: whoever uses it answers your approvals.")}</span>
            </div>
          ) : null}
          {error ? (
            <span role="alert" className="text-[0.74rem] text-[var(--color-status-error-fg)]">
              {error}
            </span>
          ) : null}
        </div>
      }
    >
      {m.linked ? (
        <span className="flex items-center gap-3">
          <InlineConfirmButton
            label={tr("Unlink")}
            confirmLabel={tr("Confirm unlink")}
            disabled={busy}
            onConfirm={() => void unlink()}
            testId={`messenger-unlink-${m.name}`}
          />
          <SetSwitch
            on={!m.muted}
            disabled={busy}
            label={tr("Approve from {0}", [m.label])}
            testId={`messenger-toggle-${m.name}`}
            onToggle={() => void setMuted(!m.muted)}
          />
        </span>
      ) : (
        <Button
          variant="outline"
          size="sm"
          disabled={busy || !m.available}
          onClick={() => void link()}
          data-testid={`messenger-link-${m.name}`}
        >
          {code ? tr("Get a new code") : tr("Link {0}", [m.label])}
        </Button>
      )}
    </SetRow>
  );
}
