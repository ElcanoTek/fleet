import { useEffect, useState, type ReactNode } from "react";
import { t as tr } from "@/app/lib/i18n";
import { conversationWorkspaceUrl } from "@/app/lib/conversationApiUrl";
import { formatFileSize, formatWhen } from "@/app/shared/lib/format";
import { asEdited, toRecipientList } from "../ApprovalCards";
import type { BoardPanel } from "../dashboard/board";
import type { Approval } from "../history";
import { Icon } from "../Icon";
import { fetchConversationOutputs, type ConversationOutputs } from "../teamSharing";
import { sidePanelFileType } from "./model";

const ROW =
  "flex w-full items-start gap-2 rounded-[var(--radius-md)] px-2 py-1.5 text-start transition hover:bg-[var(--color-overlay-soft)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]";

type Files = ConversationOutputs | "loading" | "failed";

/** The chat's files, read again when `revision` changes. */
function useOutputs(convId: string | null, revision: string): Files {
  const [files, setFiles] = useState<Files>("loading");
  useEffect(() => {
    if (!convId) return;
    let stale = false;
    fetchConversationOutputs(convId).then(
      (next) => {
        if (!stale) setFiles(next);
      },
      () => {
        // What is on screen stays when it cannot be read again.
        if (!stale) setFiles((shown) => (typeof shown === "string" ? "failed" : shown));
      },
    );
    return () => {
      stale = true;
    };
  }, [convId, revision]);
  return files;
}

/**
 * Everything made in the chat, newest first in each group: emails and charts
 * from the transcript, files from the listing the share dialog uses (what a
 * reply linked to and is still there).
 */
export function MadeHere({
  head,
  made,
  revision,
  canOpenFile,
  onOpenFile,
  onOpenEmail,
  onOpenChart,
}: {
  head: ReactNode;
  made: { convId: string | null; emails: Approval[]; charts: BoardPanel[] };
  revision: string;
  canOpenFile: (url: string) => boolean;
  onOpenFile: (url: string) => boolean;
  onOpenEmail: (id: string) => void;
  onOpenChart: (slot: string) => void;
}) {
  const files = useOutputs(made.convId, revision);
  const [now] = useState(() => Date.now());
  const outputs = typeof files === "string" ? [] : [...files.outputs].sort((a, b) => b.modified_at - a.modified_at);
  const nothing = typeof files !== "string" && outputs.length + made.emails.length + made.charts.length === 0;
  return (
    <>
      {head}
      <div className="min-h-0 flex-1 overflow-y-auto p-3" data-testid="side-panel-made">
        {made.emails.length > 0 ? (
          <Group title={tr("Emails")}>
            {made.emails.toReversed().map((a) => {
              const summary = asEdited(a.summary, a.emailEdit) ?? {};
              return (
                <button key={a.id} type="button" className={ROW} onClick={() => onOpenEmail(a.id)}>
                  <Row icon="mail" title={summary.subject || tr("(no subject)")} detail={toRecipientList(summary.to)} />
                </button>
              );
            })}
          </Group>
        ) : null}
        {made.charts.length > 0 ? (
          <Group title={tr("Charts and cards")}>
            {made.charts.toReversed().map((c) => (
              <button key={c.key} type="button" className={ROW} onClick={() => onOpenChart(c.key)}>
                <Row icon="bar-chart" title={c.spec.title} />
              </button>
            ))}
          </Group>
        ) : null}
        {outputs.length > 0 ? (
          <Group title={tr("Files")}>
            {outputs.map((f) => {
              const url = made.convId ? conversationWorkspaceUrl(made.convId, f.path) : null;
              if (!url) return null;
              const row = (
                <Row
                  icon={sidePanelFileType(f.path) === "image" ? "image" : "file-text"}
                  title={f.name}
                  detail={`${formatFileSize(f.size, 1)} · ${formatWhen(f.modified_at * 1000, now)}`}
                />
              );
              return canOpenFile(url) ? (
                <button key={f.path} type="button" className={ROW} onClick={() => onOpenFile(url)}>
                  {row}
                </button>
              ) : (
                <a key={f.path} className={ROW} href={url} download={f.name}>
                  {row}
                  <Icon name="download" className="mt-0.5 size-4 shrink-0 text-[var(--color-text-muted)]" />
                </a>
              );
            })}
          </Group>
        ) : null}
        {files === "loading" && made.convId ? <Note>{tr("Loading…")}</Note> : null}
        {files === "failed" ? <Note alert>{tr("The files of this chat could not be listed.")}</Note> : null}
        {typeof files !== "string" && files.truncated ? <Note>{tr("Older files are not listed.")}</Note> : null}
        {nothing ? <Note>{tr("Nothing here yet. Emails, charts and files the assistant makes are listed here.")}</Note> : null}
      </div>
    </>
  );
}

function Group({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="mb-3">
      <h3 className="px-2 pb-1 text-[0.75rem] font-medium text-[var(--color-text-muted)]">{title}</h3>
      {children}
    </section>
  );
}

function Row({ icon, title, detail }: { icon: string; title: string; detail?: string }) {
  return (
    <>
      <Icon name={icon} className="mt-0.5 size-4 shrink-0 text-[var(--color-text-muted)]" />
      <span className="flex-1 [overflow-wrap:anywhere]">
        <span className="block text-[0.8125rem] text-[var(--color-text-primary)]" dir="auto">
          {title}
        </span>
        {detail ? <span className="block text-[0.75rem] text-[var(--color-text-secondary)]">{detail}</span> : null}
      </span>
    </>
  );
}

function Note({ children, alert }: { children: ReactNode; alert?: boolean }) {
  return (
    <p role={alert ? "alert" : undefined} className="px-2 py-1 text-[0.8125rem] text-[var(--color-text-muted)]">
      {children}
    </p>
  );
}
