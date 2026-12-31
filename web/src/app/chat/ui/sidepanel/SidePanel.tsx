// One email, chart or file, beside the chat (docs/SIDE-PANEL.md).
import { lazy, Suspense, useEffect, useMemo, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from "react";
import { t as tr, tCount } from "@/app/lib/i18n";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { ScrollRegion } from "@/app/shared/ui/ScrollRegion";
import { useDialogA11y } from "@/app/shared/ui/useDialogA11y";
import { readPref, writeFilesOpenBeside, writePref } from "@/app/shared/lib/storage";
import { asEdited, EmailPreview, toRecipientList, type PreviewInbox, type PreviewViewport } from "../ApprovalCards";
import type { Approval } from "../history";
import type { BoardPanel } from "../dashboard/board";
import { Icon } from "../Icon";
import { useEmailDraft } from "../emailEdit";
import { decodeText, MAX_TABLE_COLUMNS, parseTable } from "./csv";
import { loadsOutsideParts, previewUrl, resolveEmail, sidePanelFileType, type SidePanelTarget } from "./model";
import { MadeHere } from "./MadeHere";
import { CannotShow, Loading } from "./states";
import { useWorkspaceFile } from "./useWorkspaceFile";

const GenerativeCard = lazy(() => import("../genui/GenerativeCard"));
const WorkbookView = lazy(() => import("./WorkbookView"));

const WIDTH_KEY = "fleet.sidePanel.width";
const NOTICE_KEY = "fleet.sidePanel.filesNotice";
// Excel files came later: whoever had seen the first notice is told of them too.
const EXCEL_NOTICE_KEY = "fleet.sidePanel.excelNotice";
const MIN_SHARE = 30;
const MAX_SHARE = 70;
const DEFAULT_SHARE = 50;
const KEY_STEP = 4;
const UPDATED_MS = 5000;

const clampShare = (share: number) => Math.min(MAX_SHARE, Math.max(MIN_SHARE, Math.round(share)));

function storedShare(): number {
  const share = Number(readPref(WIDTH_KEY));
  return share ? clampShare(share) : DEFAULT_SHARE;
}

const BUTTON =
  "hit-area inline-flex size-8 shrink-0 items-center justify-center rounded-[var(--radius-md)] text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-strong)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]";
const LINK =
  "rounded px-1 text-[0.75rem] text-[var(--color-link)] transition hover:underline focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]";

/** True for a few seconds after `content` changes while the panel is open. */
function useJustUpdated(content: string): boolean {
  const [seen, setSeen] = useState(content);
  const [updated, setUpdated] = useState(false);
  if (seen !== content) {
    setSeen(content);
    setUpdated(true);
  }
  useEffect(() => {
    if (!updated) return;
    const t = window.setTimeout(() => setUpdated(false), UPDATED_MS);
    return () => window.clearTimeout(t);
  }, [updated, content]);
  return updated;
}

export type SidePanelProps = {
  target: SidePanelTarget;
  email: ReturnType<typeof resolveEmail>;
  chart: BoardPanel | null;
  fileRevision: string;
  /** The chat's id, or its draft's: opening another item starts afresh. */
  storageScope: string;
  /** What the list shows, oldest first, and how it opens one. */
  made: { convId: string | null; emails: Approval[]; charts: BoardPanel[] };
  canOpenFile: (url: string) => boolean;
  onOpenFile: (url: string) => boolean;
  onOpenChart: (slot: string) => void;
  onOpenList: (() => void) | null;
  onOpenEmail: (id: string) => void;
  /** Null when the open email's card is older than the loaded messages. */
  onGoToCard: ((approvalId: string) => void) | null;
  onClose: () => void;
};

export function SidePanel(props: SidePanelProps) {
  const { target, onClose } = props;
  const ref = useRef<HTMLElement | null>(null);
  const [share, setShare] = useState(storedShare);
  const [dragging, setDragging] = useState(false);
  const [full, setFull] = useState(false);
  useDialogA11y(full, ref, () => setFull(false));

  // Opened by the keyboard or the pointer, the panel takes the focus, so a
  // screen reader says what opened and the next Tab is inside it.
  const openedKey = target.kind === "list" ? "" : target.kind === "file" ? target.path : target.kind === "email" ? target.id : target.slot;
  useEffect(() => {
    ref.current?.focus({ preventScroll: true });
  }, [openedKey]);

  const resize = (next: number) => {
    const clamped = clampShare(next);
    setShare(clamped);
    writePref(WIDTH_KEY, String(clamped));
  };
  const onDrag = (e: PointerEvent<HTMLDivElement>) => {
    const shell = ref.current?.parentElement?.getBoundingClientRect();
    if (!dragging || !shell || shell.width === 0) return;
    const rtl = document.documentElement.dir === "rtl";
    resize(((rtl ? e.clientX - shell.left : shell.right - e.clientX) / shell.width) * 100);
  };
  const onDragKey = (e: KeyboardEvent<HTMLDivElement>) => {
    const wider = document.documentElement.dir === "rtl" ? "ArrowRight" : "ArrowLeft";
    const next =
      e.key === "ArrowLeft" || e.key === "ArrowRight"
        ? share + (e.key === wider ? KEY_STEP : -KEY_STEP)
        : e.key === "Home"
          ? MIN_SHARE
          : e.key === "End"
            ? MAX_SHARE
            : e.key === "Enter"
              ? DEFAULT_SHARE
              : null;
    if (next === null) return;
    e.preventDefault();
    resize(next);
  };

  const frame: Frame = { full, setFull, onClose, onOpenList: target.kind === "list" ? null : props.onOpenList };
  return (
    <section
      ref={ref}
      tabIndex={-1}
      role={full ? "dialog" : undefined}
      aria-modal={full || undefined}
      aria-label={tr("Side panel")}
      data-side-panel=""
      data-testid="side-panel"
      data-kind={target.kind}
      className={full ? "side-panel side-panel-full" : "side-panel"}
      style={full ? undefined : { flexBasis: `${share}%` }}
    >
      {full ? null : (
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label={tr("Resize side panel")}
          aria-valuemin={MIN_SHARE}
          aria-valuemax={MAX_SHARE}
          aria-valuenow={share}
          tabIndex={0}
          data-testid="side-panel-resize"
          data-dragging={dragging ? "true" : undefined}
          title={tr("Drag to resize the side panel")}
          className="side-panel-resize"
          onPointerDown={(e) => {
            if (e.button !== 0) return;
            e.preventDefault();
            e.currentTarget.setPointerCapture?.(e.pointerId);
            setDragging(true);
          }}
          onPointerMove={onDrag}
          onPointerUp={() => setDragging(false)}
          onPointerCancel={() => setDragging(false)}
          onDoubleClick={() => resize(DEFAULT_SHARE)}
          onKeyDown={onDragKey}
        />
      )}
      {target.kind === "list" ? (
        <MadeHere {...props} revision={props.fileRevision} head={<Header icon="layers" title={tr("Made in this chat")} updated={false} frame={frame} />} />
      ) : target.kind === "file" ? (
        <FileItem key={target.url} path={target.path} url={target.url} revision={props.fileRevision} frame={frame} />
      ) : props.email ? (
        <EmailItem
          key={target.kind === "email" ? target.id : ""}
          email={props.email.email}
          newer={props.email.newer}
          onOpenEmail={props.onOpenEmail}
          onGoToCard={props.onGoToCard}
          frame={frame}
        />
      ) : props.chart ? (
        <ChartItem key={target.kind === "chart" ? target.slot : ""} chart={props.chart} storageScope={props.storageScope} frame={frame} />
      ) : null}
    </section>
  );
}

type Frame = { full: boolean; setFull: (full: boolean) => void; onClose: () => void; onOpenList: (() => void) | null };

function Header({
  icon,
  title,
  updated,
  frame,
  children,
}: {
  icon: string;
  title: string;
  updated: boolean;
  frame: Frame;
  children?: ReactNode;
}) {
  return (
    <div className="side-panel-head">
      <Icon name={icon} className="size-4 shrink-0 text-[var(--color-text-muted)]" />
      <div className="flex-[1_1_10rem]">
        <h2 className="text-[0.875rem] font-medium leading-snug text-[var(--color-text-primary)] [overflow-wrap:anywhere]" dir="auto">
          {title}
        </h2>
      </div>
      <span role="status" className="shrink-0">
        {updated ? (
          <span
            data-testid="side-panel-updated"
            className="rounded-full bg-[var(--color-overlay-strong)] px-2 py-0.5 text-[0.7rem] font-medium text-[var(--color-text-primary)]"
          >
            {tr("Updated")}
          </span>
        ) : null}
      </span>
      {children}
      {frame.onOpenList ? (
        <button
          type="button"
          className={BUTTON}
          aria-label={tr("Everything made in this chat")}
          title={tr("Everything made in this chat")}
          data-testid="side-panel-list"
          onClick={frame.onOpenList}
        >
          <Icon name="layers" className="size-4" />
        </button>
      ) : null}
      <button
        type="button"
        className={BUTTON}
        aria-label={frame.full ? tr("Exit full screen") : tr("Full screen")}
        title={frame.full ? tr("Exit full screen") : tr("Full screen")}
        data-testid="side-panel-full"
        onClick={() => frame.setFull(!frame.full)}
      >
        <Icon name={frame.full ? "collapse-down" : "maximize"} className="size-4" />
      </button>
      <CloseButton label={tr("Close side panel")} testId="side-panel-close" onClick={frame.onClose} />
    </div>
  );
}

function EmailItem({
  email,
  newer,
  onOpenEmail,
  onGoToCard,
  frame,
}: {
  email: Approval;
  newer: Approval | null;
  onOpenEmail: (id: string) => void;
  onGoToCard: ((approvalId: string) => void) | null;
  frame: Frame;
}) {
  const [viewport, setViewport] = useState<PreviewViewport>("desktop");
  const [inbox, setInbox] = useState<PreviewInbox>("light");
  const [showRaw, setShowRaw] = useState(false);
  // A sent email reads as it was sent, on its card and here.
  const summary = asEdited(email.summary, email.emailEdit) ?? {};
  // What the person has typed into the card so far, as the card shows it.
  const edit = useEmailDraft(email.id)?.values;
  const body = edit?.body ?? summary.content ?? summary.preview ?? "";
  const subject = edit?.subject ?? summary.subject ?? tr("(no subject)");
  const to = edit?.to ?? toRecipientList(summary.to);
  const updated = useJustUpdated(email.id);
  return (
    <>
      <Header icon="mail" title={subject} updated={updated} frame={frame}>
        {onGoToCard ? (
          <button type="button" className={LINK} data-testid="side-panel-go-to-card" onClick={() => {
            frame.setFull(false);
            onGoToCard(email.id);
          }}>
            {tr("Go to card")}
          </button>
        ) : null}
      </Header>
      {newer ? (
        <div className="side-panel-note" data-testid="side-panel-newer">
          <span>{tr("There is a newer email in this chat.")}</span>
          <button type="button" className={LINK} onClick={() => onOpenEmail(newer.id)}>
            {tr("Show it")}
          </button>
        </div>
      ) : null}
      {to ? (
        <p className="max-h-20 shrink-0 overflow-y-auto border-b border-[var(--color-border)] px-3 py-1.5 text-[0.78rem] text-[var(--color-text-secondary)] [overflow-wrap:anywhere]">
          <span className="text-[var(--color-card-text-muted)]">{tr("To:")} </span>
          {to}
        </p>
      ) : null}
      <EmailPreview
        fill
        html={body}
        isHtml={(summary.content_type ?? "").toLowerCase().startsWith("text/html")}
        viewport={viewport}
        inbox={inbox}
        showRaw={showRaw}
        contentOverflow={summary.content_overflow ?? false}
        onViewportChange={setViewport}
        onInboxChange={setInbox}
        onShowRawChange={setShowRaw}
      />
    </>
  );
}

function ChartItem({ chart, storageScope, frame }: { chart: BoardPanel; storageScope: string; frame: Frame }) {
  const updated = useJustUpdated(`${chart.cardId}#${chart.occurrence}`);
  return (
    <>
      <Header icon="bar-chart" title={chart.spec.title} updated={updated} frame={frame} />
      <div className="min-h-0 flex-1 overflow-auto p-3">
        <Suspense fallback={<Loading />}>
          <GenerativeCard
            key={`${chart.cardId}#${chart.occurrence}`}
            variant="panel"
            cardId={chart.cardId}
            occurrence={chart.occurrence}
            spec={chart.spec}
            storageScope={storageScope}
            readOnly
          />
        </Suspense>
      </div>
    </>
  );
}

function FileItem({ path, url, revision, frame }: { path: string; url: string; revision: string; frame: Frame }) {
  const file = useWorkspaceFile(url, revision);
  const name = path.split("/").pop() ?? path;
  const type = sidePanelFileType(path);
  const updated = useJustUpdated(file.state === "ready" && file.version > 0 ? String(file.version) : "");
  return (
    <>
      <Header icon={type === "image" ? "image" : "file-text"} title={name} updated={updated} frame={frame}>
        <a className={BUTTON} href={url} download={name} aria-label={tr("Download {0}", [name])} title={tr("Download")} data-testid="side-panel-download">
          <Icon name="download" className="size-4" />
        </a>
      </Header>
      <FilesNotice excel={type === "workbook"} url={url} name={name} onClose={frame.onClose} />
      {file.state === "loading" ? (
        <Loading />
      ) : file.state === "failed" || ((type === "image" || type === "workbook") && !file.complete) ? (
        <CannotShow />
      ) : type === "page" ? (
        <HtmlPage key={file.version} bytes={file.bytes} url={url} name={name} />
      ) : type === "pdf" ? (
        <Pdf key={file.version} url={url} name={name} />
      ) : type === "image" ? (
        <Picture bytes={file.bytes} name={name} />
      ) : type === "workbook" ? (
        <Suspense fallback={<Loading />}>
          <WorkbookView bytes={file.bytes} name={name} />
        </Suspense>
      ) : (
        <TableView bytes={file.bytes} complete={file.complete} name={name} />
      )}
    </>
  );
}

// Clicking a file used to download it, so the first one opened here says so
// and offers the old way back. Settings → General has the same switch.
function FilesNotice({ excel, url, name, onClose }: { excel: boolean; url: string; name: string; onClose: () => void }) {
  const key = excel ? EXCEL_NOTICE_KEY : NOTICE_KEY;
  const [told, setTold] = useState(() => readPref(key) === "1");
  if (told) return null;
  const done = () => {
    writePref(key, "1");
    setTold(true);
  };
  return (
    <div role="note" className="side-panel-note" data-testid="side-panel-files-notice">
      <span>
        {excel
          ? tr("New: Excel files open here when you click them.")
          : tr("New: pictures, tables, PDFs and HTML files open here when you click them.")}
      </span>
      <span className="whitespace-nowrap">
        <a
          className={LINK}
          href={url}
          download={name}
          onClick={() => {
            writeFilesOpenBeside(false);
            done();
            onClose();
          }}
        >
          {tr("Download files instead")}
        </a>
        <button type="button" className={LINK} onClick={done}>
          {tr("Got it")}
        </button>
      </span>
    </div>
  );
}

const IMAGE_TYPES: Record<string, string> = { svg: "image/svg+xml", jpg: "image/jpeg" };

// Drawn by an <img> from its bytes: a script inside an SVG never runs there.
function Picture({ bytes, name }: { bytes: Uint8Array<ArrayBuffer>; name: string }) {
  const img = useRef<HTMLImageElement | null>(null);
  const [broken, setBroken] = useState<Uint8Array | null>(null);
  useEffect(() => {
    const ext = name.slice(name.lastIndexOf(".") + 1).toLowerCase();
    const src = URL.createObjectURL(new Blob([bytes], { type: IMAGE_TYPES[ext] ?? `image/${ext}` }));
    if (img.current) img.current.src = src;
    return () => URL.revokeObjectURL(src);
  }, [bytes, name]);
  if (broken === bytes) return <CannotShow />;
  return (
    <div className="flex min-h-0 flex-1 items-center justify-center overflow-auto bg-[var(--color-surface-inset)] p-3">
      <img ref={img} alt={name} className="max-h-full max-w-full object-contain" onError={() => setBroken(bytes)} />
    </div>
  );
}

// An HTML report or deck, in a frame that shares nothing with the app and
// reaches nothing outside itself (docs/adr/0139). The server sets the same
// limits on the file; `sandbox` here holds even if it did not.
function HtmlPage({ bytes, url, name }: { bytes: Uint8Array; url: string; name: string }) {
  const outside = useMemo(() => loadsOutsideParts(decodeText(bytes, true)), [bytes]);
  // A link in the file tries to send the frame elsewhere, which the browser
  // refuses with an error page in its place. The file is then put back.
  const [left, setLeft] = useState(0);
  const loads = useRef(0);
  return (
    <>
      {left > 0 ? (
        <p role="status" className="side-panel-note" data-testid="side-panel-link-note">
          {tr("Links in a file do not open here. Download the file to use them.")}
        </p>
      ) : outside ? (
        <p role="note" className="side-panel-note" data-testid="side-panel-outside-note">
          {tr("Parts of this file are loaded from elsewhere, so they are not shown here.")}
        </p>
      ) : null}
      <iframe
        key={left}
        src={previewUrl(url)}
        sandbox="allow-scripts"
        referrerPolicy="no-referrer"
        title={name}
        data-testid="side-panel-page"
        className="min-h-0 w-full flex-1 border-0 bg-white"
        onLoad={() => {
          loads.current += 1;
          if (loads.current < 2 || left >= MAX_RESTORES) return;
          loads.current = 0;
          setLeft(left + 1);
        }}
      />
    </>
  );
}

/** A file that keeps leaving on its own is not put back for ever. */
const MAX_RESTORES = 5;

// The browser's own viewer. One set to download PDFs has none.
function Pdf({ url, name }: { url: string; name: string }) {
  if (navigator.pdfViewerEnabled === false) return <CannotShow />;
  return <iframe src={previewUrl(url)} title={name} data-testid="side-panel-pdf" className="min-h-0 w-full flex-1 border-0" />;
}

function TableView({ bytes, complete, name }: { bytes: Uint8Array; complete: boolean; name: string }) {
  const table = useMemo(() => parseTable(decodeText(bytes, complete), name, complete), [bytes, name, complete]);
  const columns = Math.min(table.totalColumns, MAX_TABLE_COLUMNS);
  if (columns === 0) {
    return <p className="p-4 text-[0.8125rem] text-[var(--color-text-muted)]">{tr("This file is empty.")}</p>;
  }
  const cut = !complete || table.rows.length < table.totalRows || columns < table.totalColumns;
  const at = Array.from({ length: columns }, (_, i) => i);
  return (
    <>
      <ScrollRegion axis="both" className="side-panel-table" label={name}>
        <table>
          <thead>
            <tr>
              {at.map((c) => (
                <th key={c} scope="col" dir="auto">
                  {table.header[c] ?? ""}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {table.rows.map((row, r) => (
              <tr key={r}>
                {at.map((c) => (
                  <td key={c} dir="auto">
                    {row[c] ?? ""}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </ScrollRegion>
      <p className="shrink-0 border-t border-[var(--color-border)] px-3 py-1.5 text-[0.72rem] text-[var(--color-text-muted)]" data-testid="side-panel-table-size">
        {cut ? tr("This is only part of the file. Download it to see everything.") : tCount(table.totalRows, "{0} row", "{0} rows")}
      </p>
    </>
  );
}
