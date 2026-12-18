import { rich } from "@/app/lib/i18n/rich";
import { t as tr, tCount, formatNumber } from "@/app/lib/i18n";
// Settings → Admin → Users (fleet-unified settings pass): the admin surface
// for the RBAC layer (#237) merged with the old /admin usage table. One table
// joins GET /api/admin/users (provisioned accounts: role/team/ops flag) with
// GET /api/admin/stats (per-email usage) keyed by email, and lets an admin
// manage accounts end-to-end — create, reassign role/team, reset passwords,
// delete — so user management no longer requires CLI access to the box
// (`fleet admin add` / `fleet chat user …` remain the scriptable equivalents).
// Roles gate access on the chat server (viewer = read-only) while Operations
// Center roles gate the scheduler. Admin is presented separately because it is
// one unified grant: selecting it grants admin on both planes. Row edits live
// in the kebab-opened popover (the design's .user-pop).
//
// Gating: useIsAdmin is VISIBILITY only (members are bounced back to
// /settings); authorization stays server-side — every endpoint here
// independently 403s non-admins, and fetchUsers surfaces that below.

import { useEffect, useId, useLayoutEffect, useRef, useState, type MouseEvent } from "react";
import { getBootstrap } from "@/app/lib/bootstrap";
import { Link } from "@/app/lib/Link";
import { useRouter } from "@/app/lib/navigation";

import { fetchStats, formatAgo, type UserStat } from "../lib";
import {
  InlineConfirmButton,
  RevealButton,
  MissingFieldsHint,
  useFocusOnOpen,
} from "../../ui/atoms";
import { ConnField, ConnForm, ConnPanel, SetSection } from "../../ui/panels";
import { useIsAdmin } from "../../useIsAdmin";
import { AdminGateFallback } from "../../AdminGateFallback";
import { DeleteRefusal, parseOwnedSharedProjects } from "./DeleteRefusal";
import type { OwnedSharedProject } from "./DeleteRefusal";
import { Icon } from "@/app/shared/ui/Icon";
import { escapeUsed } from "@/app/shared/ui/escapeLayers";
import { useFocusBackAfterEdit } from "@/app/shared/ui/focusAfterEdit";
import { CopyButton } from "@/app/chat/ui/ChatChips";
import { NoticeBanner } from "@/app/shared/ui/NoticeBanner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  NativeSelect,
  NativeSelectOption,
} from "@/components/ui/native-select";
import { Separator } from "@/components/ui/separator";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { responseErrorText } from "@/app/lib/responseError";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { localizeError } from "@/app/lib/i18n/errors";
import { getGatedJson } from "@/app/settings/lib/getGated";

export type AdminUser = {
  email: string;
  role: string;
  team_id: string;
  created_at: number;
  updated_at: number;
  ops_center_admin?: boolean;
  // Operations Center access in the legacy names: "admin" | "client" |
  // "readonly" | "" (none). Kept for older servers; ops_scope is the field.
  ops_center_role?: string;
  // Operations Center (Background tasks) access of a non-admin: "none" |
  // "view" | "run". One identity row holds it next to the role (#2049 M4); an
  // admin has full access whatever it says.
  ops_scope?: string;
};

const ROLES = ["member", "viewer", "admin"] as const;
type Role = (typeof ROLES)[number];
const CHAT_ROLE_LABELS = {
  member: tr("Contributor"),
  viewer: tr("Viewer"),
  admin: tr("Admin"),
} as const satisfies Record<Role, string>;

const CHAT_ROLE_OPTIONS = [
  {
    value: "viewer",
    label: CHAT_ROLE_LABELS.viewer,
    description: tr("Read-only Chat access: can view but cannot create or change content."),
  },
  {
    value: "member",
    label: CHAT_ROLE_LABELS.member,
    description: tr("Can actively use Chat, including creating and updating content."),
  },
] as const satisfies readonly {
  value: Role;
  label: string;
  description: string;
}[];

// Background tasks (Operations Center) access: the account's ops_scope.
// "run" is presented as "Contributor" — it can create and run tasks; "view"
// watches. "admin" is not a scope: it marks a Fleet Admin, whose access is
// full whatever the scope says.
const OPS_SCOPES = ["none", "view", "run", "admin"] as const;
type OpsScope = (typeof OPS_SCOPES)[number];
const OPS_SCOPE_OPTIONS = [
  {
    value: "none",
    label: tr("None\u0004access"),
    description: tr("No access to Background tasks."),
  },
  {
    value: "view",
    label: tr("Viewer"),
    description: tr("Can see background tasks and their logs but can't change them."),
  },
  {
    value: "run",
    label: tr("Contributor"),
    description: tr("Can see, create, and run background tasks."),
  },
] as const satisfies readonly {
  value: OpsScope;
  label: string;
  description: string;
}[];
const LEGACY_OPS_SCOPE: Record<string, OpsScope> = {
  admin: "admin",
  client: "run",
  readonly: "view",
};
const opsScopeOf = (u: AdminUser): OpsScope => {
  if (u.role === "admin" || u.ops_center_admin) return "admin";
  if (u.ops_scope === "view" || u.ops_scope === "run") return u.ops_scope;
  if (u.ops_scope === "none") return "none";
  // An older server sends only the legacy name.
  return LEGACY_OPS_SCOPE[u.ops_center_role ?? ""] ?? "none";
};

/** "1 admin" / "3 admin": the noun agrees with its count ("1 administrador"). */
function adminCountText(n: number): string {
  return tCount(n, "1 admin", "{0} admin");
}

function PermissionFields({
  role,
  opsScope,
  onChange,
  labelPrefix = "",
}: {
  role: Role;
  opsScope: OpsScope;
  onChange: (next: { role: Role; opsScope: OpsScope }) => void;
  labelPrefix?: string;
}) {
  const ariaPrefix = labelPrefix ? `${labelPrefix} ` : "";
  const fieldBaseId = useId();
  const choiceClass = (emphasized: boolean) =>
    [
      "block w-full cursor-pointer rounded-[var(--radius-md)] border-2 border-transparent p-2 text-[0.75rem] text-[var(--color-text-secondary)]",
      emphasized
        ? "bg-[linear-gradient(var(--color-surface-2),var(--color-surface-2))_padding-box,var(--gradient-action-primary)_border-box] text-[var(--color-text-primary)]"
        : "hover:bg-[var(--color-overlay-soft)]",
    ].join(" ");
  const inputClass =
    "mr-[0.4rem] accent-[var(--color-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]";
  const descriptionClass =
    "ml-[1.35rem] mt-[0.12rem] block text-[0.7rem] leading-snug text-[var(--color-text-muted)]";
  return (
    <>
      <fieldset
        aria-label={tr("{0}Fleet Admin permissions", [ariaPrefix])}
        className="m-0 grid min-w-0 gap-[0.3rem] border-0 p-0"
      >
        <legend className="mb-[0.3rem] text-[0.64rem] font-bold uppercase tracking-[0.07em] text-[var(--color-text-muted)]">
          {tr("Fleet Admin")}
        </legend>
        <label className={choiceClass(role === "admin")}>
          <input
            type="checkbox"
            checked={role === "admin"}
            aria-label={tr("Fleet Admin")}
            aria-describedby={`${fieldBaseId}-admin-description`}
            onChange={(event) =>
              onChange(
                event.currentTarget.checked
                  ? { role: "admin", opsScope: "admin" }
                  : { role: "member", opsScope: "none" },
              )
            }
            className={inputClass}
          />
          {tr("Fleet Admin")}
          <small
            id={`${fieldBaseId}-admin-description`}
            className={descriptionClass}
          >
            {tr("Full access to Chat and Background tasks.")}
          </small>
        </label>
      </fieldset>
      <fieldset
        aria-label={tr("{0}Chat permissions", [ariaPrefix])}
        className="m-0 grid min-w-0 gap-[0.15rem] border-0 p-0"
      >
        <legend className="mb-[0.3rem] text-[0.64rem] font-bold uppercase tracking-[0.07em] text-[var(--color-text-muted)]">
          {tr("Chat")}</legend>
        {CHAT_ROLE_OPTIONS.map((option) => (
          <label
            key={option.value}
            className={choiceClass(
              role === "admin" && option.value === "member",
            )}
        >
            <input
              type="radio"
              name={`${fieldBaseId}-chat`}
              value={option.value}
              checked={(role === "admin" ? "member" : role) === option.value}
              aria-label={option.label}
              aria-describedby={`${fieldBaseId}-chat-${option.value}-description`}
              onChange={() =>
                onChange({
                  role: option.value,
                  // Leaving Fleet Admin ends its full Background tasks access.
                  opsScope: role === "admin" ? "none" : opsScope,
                })
              }
              className={inputClass}
            />
            {option.label}
            <small
              id={`${fieldBaseId}-chat-${option.value}-description`}
              className={descriptionClass}
            >
              {option.description}
            </small>
          </label>
        ))}
      </fieldset>
      <fieldset
        aria-label={tr("{0}Background tasks permissions", [ariaPrefix])}
        className="m-0 grid min-w-0 gap-[0.15rem] border-0 p-0"
      >
        <legend className="mb-[0.3rem] text-[0.64rem] font-bold uppercase tracking-[0.07em] text-[var(--color-text-muted)]">
          {tr("Background tasks")}
        </legend>
        {OPS_SCOPE_OPTIONS.map((option) => (
          <label
            key={option.value}
            className={choiceClass(
              role === "admin" && option.value === "run",
            )}
        >
            <input
              type="radio"
              name={`${fieldBaseId}-ops`}
              value={option.value}
              checked={
                (opsScope === "admin" ? "run" : opsScope) === option.value
              }
              aria-label={option.label}
              aria-describedby={`${fieldBaseId}-ops-${option.value}-description`}
              onChange={() =>
                onChange({
                  // The member API role is the Chat Contributor fallback when
                  // a narrower scope replaces Fleet Admin.
                  role: role === "admin" ? "member" : role,
                  opsScope: option.value,
                })
              }
              className={inputClass}
            />
            {option.label}
            <small
              id={`${fieldBaseId}-ops-${option.value}-description`}
              className={descriptionClass}
            >
              {option.description}
            </small>
          </label>
        ))}
      </fieldset>
    </>
  );
}

// TeamPicker replaces the free-text team field (Item A5). Typing a team name
// silently created a new one on any typo or case difference — "Testing" and
// "testing" became two trust groups, and the difference only shows up later,
// as a project a teammate cannot see. Assignment is now a choice from the
// teams that exist, with "New team…" as the deliberate way to make one.
//
// The list comes from the accounts on this page, so a team whose only holder
// is a team-shared project (its members all left) is not offered — "New team…"
// still types that name if an admin needs it, and the server's own guards
// apply either way.
function TeamPicker({
  id,
  label,
  teams,
  value,
  onChange,
  className,
  selectClassName,
}: {
  id: string;
  label: string;
  teams: string[];
  value: string;
  onChange: (team: string) => void;
  className?: string;
  selectClassName?: string;
}) {
  // Creating a new team is a mode, not a value: the select shows "New team…"
  // while the adjacent input holds the draft. It opens automatically when the
  // current value is a name no account holds yet (a fresh team mid-edit).
  //
  // RESYNCED when `value` changes, not derived once. The kebab popover this
  // renders in is reused across rows, so choosing "New team…" for one account
  // and then opening another account's kebab left the mode set: the second
  // account's real team appeared inside a "New team name" box while the select
  // claimed a new team was being created.
  const known = value === "" || teams.includes(value);
  const [creating, setCreating] = useState(!known);
  const [seenValue, setSeenValue] = useState(value);
  if (value !== seenValue) {
    setSeenValue(value);
    setCreating(!(value === "" || teams.includes(value)));
  }
  const showInput = creating || !known;
  return (
    <span className="flex min-w-0 flex-1 flex-wrap items-center gap-[0.35rem]">
      <NativeSelect
        id={id}
        aria-label={label}
        value={showInput ? "__new__" : value}
        onChange={(e) => {
          if (e.target.value === "__new__") {
            setCreating(true);
            onChange("");
            return;
          }
          setCreating(false);
          onChange(e.target.value);
        }}
        wrapperClassName="min-w-[8rem] flex-1"
        className={selectClassName ?? className}
      >
        <NativeSelectOption value="">{tr("— No team")}</NativeSelectOption>
        {teams.map((t) => (
          <NativeSelectOption key={t} value={t}>
            {t}
          </NativeSelectOption>
        ))}
        <NativeSelectOption value="__new__">{tr("New team…")}</NativeSelectOption>
      </NativeSelect>
      {showInput ? (
        <Input
          id={`${id}New`}
          aria-label={tr("{0}: new team name", [label])}
          placeholder={tr("Team name")}
          maxLength={64}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          className={className}
        />
      ) : null}
    </span>
  );
}

// generatePassword returns a random 16-char password from an unambiguous
// alphabet (no 0/O/1/l/I). crypto.getRandomValues + rejection sampling keeps
// the distribution uniform; 16 chars over 55 symbols ≈ 92 bits.
function generatePassword(): string {
  const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789";
  const out: string[] = [];
  const buf = new Uint8Array(32);
  while (out.length < 16) {
    crypto.getRandomValues(buf);
    for (const b of buf) {
      if (out.length >= 16) break;
      if (b < alphabet.length * Math.floor(256 / alphabet.length)) {
        out.push(alphabet[b % alphabet.length]);
      }
    }
  }
  return out.join("");
}

async function fetchUsers(): Promise<AdminUser[] | null> {
  const data = await getGatedJson<{ users?: AdminUser[] }>("/api/admin/users", {
    label: tr("Users"),
    statusText: { 403: tr("You are not an admin.") },
  });
  return data ? (data.users ?? []) : null;
}

// One table row: the union of a provisioned account and its usage stats,
// keyed by email. Either side may be missing — a provisioned user with no
// activity yet shows "—" in the numeric cells; an email that only appears in
// the stats (activity from before account provisioning existed) renders
// read-only, with nothing to edit.
type Row = { email: string; account: AdminUser | null; stat: UserStat | null };

function joinRows(users: AdminUser[] | null, stats: UserStat[] | null): Row[] {
  const byEmail = new Map<string, Row>();
  for (const u of users ?? []) {
    byEmail.set(u.email, { email: u.email, account: u, stat: null });
  }
  for (const s of stats ?? []) {
    const existing = byEmail.get(s.email);
    if (existing) {
      existing.stat = s;
    } else {
      byEmail.set(s.email, { email: s.email, account: null, stat: s });
    }
  }
  return [...byEmail.values()].sort((a, b) => a.email.localeCompare(b.email));
}

// Design table metrics (.users-table on the base table styles): th/td
// 0.55rem/0.5rem padding, subtle bottom rule dropped on the last row, numeric
// columns right-aligned tabular-nums.
// max-sm:px-1 (here and on TH): on a phone the four columns were a few pixels
// wider than the card in Spanish and Portuguese, which pushed the row's
// actions button out of view; tighter side padding buys the room back.
const TD =
  "whitespace-nowrap border-b border-[var(--color-border-subtle)] px-2 py-[0.55rem] text-left group-last/row:border-b-0 max-sm:px-1";
// Wrap-safety for anything server-authored that lands inside a table cell.
// Table layout sizes a column to its content, so one long unbroken token (a
// server sentence, a project name, a generated password, a long email) both
// refuses to wrap AND widens the table until the whole thing grows a
// horizontal scrollbar. `overflow-wrap: anywhere` breaks the token, and the
// max-width caps what the cell can contribute to the column's preferred width.
const TD_TEXT_WRAP =
  "block max-w-[26rem] whitespace-normal [overflow-wrap:anywhere]";
const TD_NUM = `${TD} text-right [font-variant-numeric:tabular-nums]`;
const TH =
  "whitespace-nowrap border-b border-[var(--color-border-subtle)] px-2 py-[0.55rem] text-left text-[0.7rem] font-semibold uppercase text-[var(--color-text-muted)] max-sm:px-1";
const TH_NUM = `${TH} text-right`;

// The design's .admin-badge (accent) and its neutral sibling for Viewer/ops.
function RoleBadge({
  accent = false,
  title,
  children,
}: {
  accent?: boolean;
  title?: string;
  children: string;
}) {
  return (
    <Badge
      variant={accent ? "accent" : "secondary"}
      title={title}
      className={[
        // On a phone a long badge ("TAREAS: CONTRIBUTOR") may take two
        // lines: unbroken, it alone set the User column's minimum width.
        "rounded-[0.35rem] px-[0.4rem] py-[0.12rem] text-[0.56rem] font-bold uppercase tracking-[0.08em] max-sm:shrink max-sm:whitespace-normal",
        accent
          ? "border-transparent bg-[color-mix(in_srgb,var(--color-accent)_14%,transparent)] text-[var(--color-accent)]"
          : "border-transparent bg-[var(--color-overlay-soft)] text-[var(--color-text-muted)]",
      ].join(" ")}
    >
      {children}
    </Badge>
  );
}

// The kebab popover's state: which row it edits, its fixed-position anchor,
// and the pending (unsaved) role/team edits.
type Menu = {
  email: string;
  x: number;
  y: number;
  role: Role;
  team: string;
  opsScope: OpsScope;
};

const MENU_WIDTH_PX = 352; // 22rem — the three permission sections need room
const MENU_EST_HEIGHT_PX = 640; // flip-above threshold (described permissions + account actions)

export default function AdminUsersPage() {
  const router = useRouter();
  const admin = useIsAdmin();
  // Set when central Auth manages this Fleet's accounts: people, roles, teams
  // and passwords are all changed in Auth (which sends them here), so the page
  // is the view-only usage list and links to Auth. The server refuses every
  // account write there too.
  const centralAuth = getBootstrap().centralAuth;

  const [users, setUsers] = useState<AdminUser[] | null>(null);
  const [stats, setStats] = useState<UserStat[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  // Per-email status for inline feedback ("saving" | "saved" | error text).
  const [rowStatus, setRowStatus] = useState<Record<string, string>>({});
  // Per-email freshly reset password, shown ONCE until dismissed/navigated.
  const [resetShown, setResetShown] = useState<Record<string, string>>({});
  const [menu, setMenu] = useState<Menu | null>(null);
  // Delete is the one mutation whose failure is REPORTED IN THE PANEL rather
  // than in the row (QA #21). The fail-closed 409 for an account that still
  // owns team-shared projects is a paragraph naming projects to transfer — a
  // next step, decided right where Confirm delete was clicked — and rendering
  // it in the row put it far from the decision and widened the whole table.
  // So the panel stays open on failure and holds the refusal; only a
  // SUCCESSFUL delete closes it.
  const [deleteError, setDeleteError] = useState<{
    email: string;
    message: string;
    // The projects the fail-closed guard named, WITH their ids, so each can
    // link at its own transfer control. Undefined for any other failure, and
    // for a server predating the structured 409 body.
    projects?: OwnedSharedProject[];
  } | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);
  // A delete that succeeded with steps left: the account is gone (the row is
  // removed and the panel closed), and the server says what is left and how
  // to remove it. Shown above the table until the next delete.
  const [deleteWarnings, setDeleteWarnings] = useState<{
    email: string;
    warnings: string[];
  } | null>(null);
  // ── discovery toolbar state (search / filters / grouping) ──
  const [query, setQuery] = useState("");
  const [filterRole, setFilterRole] = useState("all");
  const [filterOps, setFilterOps] = useState("all");
  const [filterTeam, setFilterTeam] = useState("all");
  // Rename-team flow: non-null = the inline rename input is open, holding the
  // draft new name. Renames relabel the team everywhere (all members + team-
  // shared projects) server-side in one transaction.
  const [renameDraft, setRenameDraft] = useState<string | null>(null);
  const [renameStatus, setRenameStatus] = useState<string | null>(null);
  // "Rename team" swaps the button for an input; focus follows to it so the
  // flow is usable without a mouse. An explicit focus() (not autoFocus) ties
  // the move to the moment the user opened the rename — a state change a
  // screen reader announces — instead of to React mounting the node.
  const renameInputRef = useRef<HTMLInputElement | null>(null);
  const renameOpen = renameDraft !== null;
  useEffect(() => {
    if (renameOpen) renameInputRef.current?.focus();
  }, [renameOpen]);
  // And back to "Rename team" when the rename ends from the keyboard or its
  // own buttons: they go with it, and the focus would go to the page
  // (focusAfterEdit.ts).
  const renameButtonRef = useRef<HTMLButtonElement | null>(null);
  const renameFocusBack = useFocusBackAfterEdit(renameOpen, () => renameButtonRef.current);
  // The row-edit popover: focus enters it on open (it renders after the whole
  // table in the DOM, so without this a keyboard user would have to tab past
  // every remaining row to reach the controls they just opened), and the
  // outside-click close below tests containment against this ref rather than
  // having the popover swallow clicks with an onClick on a plain <div>.
  const popRef = useRef<HTMLDivElement | null>(null);
  // The kebab that opened the popover, so focus can be handed back when it
  // closes rather than dropped on the document.
  const menuTriggerRef = useRef<HTMLButtonElement | null>(null);
  const menuEmail = menu?.email ?? null;
  useEffect(() => {
    if (menuEmail) {
      popRef.current?.focus();
      return;
    }
    menuTriggerRef.current?.focus();
    menuTriggerRef.current = null;
  }, [menuEmail]);

  // openMenu places the panel from an estimate of its height. On a phone the
  // text wraps and the panel is taller than the estimate, so for a user near
  // the top of the list it opened downward with its last lines (what Delete
  // user removes) below the screen, out of reach. Once the panel is laid out
  // its real height is known: move it up until its bottom edge is on screen,
  // and again if it grows (the delete confirmation, a refusal).
  const menuY = menu?.y;
  useLayoutEffect(() => {
    const pop = popRef.current;
    if (!menuEmail || !pop) return;
    const fit = () => {
      const maxTop = Math.max(8, window.innerHeight - 8 - pop.offsetHeight);
      setMenu((m) => (m && m.y > maxTop ? { ...m, y: maxTop } : m));
    };
    fit();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(fit);
    observer.observe(pop);
    return () => observer.disconnect();
    // menuY too: pressing the same row's button again places the panel from
    // the estimate once more, with nothing else changed to re-run this.
  }, [menuEmail, menuY]);

  useEffect(() => {
    if (admin === "member") router.replace("/settings");
  }, [admin, router]);

  useEffect(() => {
    if (admin !== "admin") return;
    let stale = false;
    fetchUsers()
      .then((rows) => {
        if (stale || rows === null) return;
        setUsers(rows);
      })
      .catch((err: unknown) => {
        if (stale) return;
        setError(errorMessage(err, tr("Failed to load.")));
      })
      .finally(() => {
        if (stale) return;
        setLoading(false);
      });
    // Usage stats are enrichment on this page — a failure just leaves the
    // numeric cells at "—" (the users fetch above surfaces the real
    // auth/availability error; a 401 already redirected inside fetchStats).
    fetchStats()
      .then((rows) => {
        if (stale || rows === null) return;
        setStats(rows);
      })
      .catch(() => {});
    return () => {
      stale = true;
    };
  }, [admin]);

  // The popover closes on any outside click or Escape (the design's
  // document-level listeners). "Outside" is decided here, by containment
  // against the popover element — the popover itself no longer carries a
  // stopPropagation onClick handler it had no accessible role for.
  useEffect(() => {
    if (!menu) return;
    // A delete in flight pins the panel open: it is the only surface that
    // reports the refusal, so dismissing it mid-request would drop the
    // server's answer on the floor.
    if (deleting) return;
    const close = (e: globalThis.MouseEvent) => {
      const target = e.target as Node | null;
      if (target && popRef.current?.contains(target)) return;
      // Returning focus to the kebab is right for Escape, for an action taken
      // inside the popover, and for a click on dead space — in each case the
      // user dismissed the popover without saying where focus should go, and
      // dropping it to <body> would lose a keyboard user's place. It is WRONG
      // when the click landed on another CONTROL: that click already chose the
      // focus target, and pulling it back to the kebab yanks focus out of the
      // thing the user just clicked. So the restore is skipped only in that
      // case, by dropping the stored trigger before the close.
      if (
        target instanceof Element &&
        target.closest(
          'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
        )
      ) {
        menuTriggerRef.current = null;
      }
      setMenu(null);
    };
    // Used, so the sidebar under the page (NavRail's drawers) leaves it be.
    // One the Customize panel passed on is this menu's unless something
    // took it first (escapeLayers.ts).
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || escapeUsed(e)) return;
      e.preventDefault();
      setMenu(null);
    };
    document.addEventListener("click", close);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("click", close);
      document.removeEventListener("keydown", onKey);
    };
  }, [menu, deleting]);

  const openMenu = (u: AdminUser, e: MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    // A previous refusal belongs to the panel session that provoked it.
    setDeleteError(null);
    menuTriggerRef.current = e.currentTarget;
    // Fixed positioning, ported from the design's openMenu math: clamp x into
    // the viewport, open below the kebab, flip above when it would overflow.
    const rect = e.currentTarget.getBoundingClientRect();
    const menuW = Math.min(MENU_WIDTH_PX, window.innerWidth - 16);
    const x = Math.max(
      8,
      Math.min(
        rect.right - menuW,
        window.innerWidth - menuW - 8,
      ),
    );
    let y = rect.bottom + 6;
    if (y + MENU_EST_HEIGHT_PX > window.innerHeight)
      y = Math.max(8, rect.top - MENU_EST_HEIGHT_PX);
    setMenu({
      email: u.email,
      x,
      y,
      role: (ROLES as readonly string[]).includes(u.role)
        ? (u.role as Role)
        : "member",
      team: u.team_id,
      opsScope: opsScopeOf(u),
    });
  };

  const save = async (
    u: AdminUser,
    next: { role: string; team_id: string; ops_scope?: OpsScope },
  ) => {
    // Send ONLY what changed. Resending an unchanged role used to make a
    // self-edit look like a self-demotion upstream — an ADMIN_EMAILS bootstrap
    // admin (whose users.role is the default "member") could not set their own
    // team at all (#1157). The server-side guard is narrowed too; this keeps
    // the request honest about what the admin actually touched.
    //
    // ops_scope rides along on the same rule. "admin" is not sent: a Fleet
    // Admin's full access is the role itself.
    const body: Record<string, string> = {};
    if (next.role !== u.role) body.role = next.role;
    if (next.team_id !== u.team_id) body.team_id = next.team_id;
    if (
      next.ops_scope !== undefined &&
      next.ops_scope !== "admin" &&
      next.ops_scope !== opsScopeOf(u)
    ) {
      body.ops_scope = next.ops_scope;
    }
    if (Object.keys(body).length === 0) return; // nothing to do
    setRowStatus((s) => ({ ...s, [u.email]: "saving" }));
    try {
      const res = await fetch(
        `/api/admin/users/${encodeURIComponent(u.email)}`,
        {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        },
      );
      if (!res.ok) {
        throw new Error(
          await responseErrorText(res, tr("Save failed")),
        );
      }
      const updated = (await res.json()) as AdminUser;
      setUsers((prev) =>
        prev ? prev.map((x) => (x.email === u.email ? updated : x)) : prev,
      );
      setRowStatus((s) => ({ ...s, [u.email]: "saved" }));
    } catch (err) {
      setRowStatus((s) => ({
        ...s,
        [u.email]: errorMessage(err, tr("Save failed.")),
      }));
    }
  };

  // The panel is left OPEN while this runs and on failure: the refusal belongs
  // under the button that provoked it. Success removes the row and closes it.
  const remove = async (u: AdminUser) => {
    setDeleteError(null);
    setDeleteWarnings(null);
    setDeleting(u.email);
    try {
      const res = await fetch(
        `/api/admin/users/${encodeURIComponent(u.email)}`,
        { method: "DELETE" },
      );
      if (!res.ok) {
        const raw = (await res.text()).trim();
        // The fail-closed refusal is JSON carrying {id, name} per project, so
        // the notice can link at each transfer control. A pre-structured
        // server answers in plain text; that still renders, with names parsed
        // out of the prose and no links.
        let message = "";
        let projects: OwnedSharedProject[] | undefined;
        try {
          const body = JSON.parse(raw) as {
            error?: string;
            owns_shared_projects?: OwnedSharedProject[];
          };
          if (typeof body.error === "string") message = body.error.trim();
          if (Array.isArray(body.owns_shared_projects)) {
            const named = body.owns_shared_projects.filter(
              (p) => p && typeof p.id === "string" && typeof p.name === "string",
            );
            if (named.length > 0) projects = named;
          }
        } catch {
          message = raw;
        }
        // A 200-char rule (an anti-HTML-error-page guard) is too
        // tight for THIS body: the refusal grows one project name at a time,
        // and an account owning a handful of them would have had its whole
        // explanation replaced by "Delete failed (409)." — the exact sentence
        // the admin needs. So it gets a larger, still bounded allowance, and
        // only when the body actually is that refusal.
        const isRefusal =
          Boolean(projects) || parseOwnedSharedProjects(message).length > 0;
        setDeleteError({
          email: u.email,
          message:
            message.length > 0 && message.length <= (isRefusal ? 1000 : 200)
              ? message
              : tr("Delete failed ({0}).", [res.status]),
          projects,
        });
        return;
      }
      // 200 carries {"warnings": [...]} — deleted, with steps left; 204 is a
      // complete deletion.
      if (res.status === 200) {
        try {
          const body = (await res.json()) as { warnings?: unknown };
          const warnings = Array.isArray(body.warnings)
            ? body.warnings.filter((w): w is string => typeof w === "string" && w.trim() !== "")
            : [];
          if (warnings.length > 0) setDeleteWarnings({ email: u.email, warnings });
        } catch {
          // An unreadable body still means the account was deleted.
        }
      }
      setUsers((prev) =>
        prev ? prev.filter((x) => x.email !== u.email) : prev,
      );
      setMenu(null);
    } catch (err) {
      setDeleteError({
        email: u.email,
        message: errorMessage(err, tr("Delete failed.")),
      });
    } finally {
      setDeleting(null);
    }
  };

  const resetPassword = async (u: AdminUser) => {
    const password = generatePassword();
    setRowStatus((s) => ({ ...s, [u.email]: "saving" }));
    try {
      const res = await fetch(
        `/api/admin/users/${encodeURIComponent(u.email)}/password`,
        {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ password }),
        },
      );
      if (!res.ok) {
        throw new Error(
          await responseErrorText(res, tr("Reset failed")),
        );
      }
      setRowStatus((s) => ({ ...s, [u.email]: "saved" }));
      setResetShown((s) => ({ ...s, [u.email]: password }));
    } catch (err) {
      setRowStatus((s) => ({
        ...s,
        [u.email]: errorMessage(err, tr("Reset failed.")),
      }));
    }
  };

  // ── add-user form state ──
  const [addOpen, setAddOpen] = useState(false);
  const newEmailRef = useFocusOnOpen<HTMLInputElement>(addOpen);
  const [newEmail, setNewEmail] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [newRole, setNewRole] = useState<Role>("member");
  const [newOpsScope, setNewOpsScope] = useState<OpsScope>("none");
  const [newTeam, setNewTeam] = useState("");
  const [addStatus, setAddStatus] = useState<string | null>(null);
  const [addedPassword, setAddedPassword] = useState<{
    email: string;
    password: string;
  } | null>(null);

  const addUser = async () => {
    setAddStatus("saving");
    setAddedPassword(null);
    try {
      const res = await fetch("/api/admin/users", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          email: newEmail.trim(),
          password: newPassword,
          role: newRole,
          // A Fleet Admin's access is the role; only a scope is sent.
          ...(newOpsScope === "admin" ? {} : { ops_scope: newOpsScope }),
          team_id: newTeam.trim(),
        }),
      });
      if (!res.ok) {
        throw new Error(
          await responseErrorText(res, tr("Create failed")),
        );
      }
      const created = (await res.json()) as AdminUser;
      setUsers((prev) =>
        prev
          ? [...prev, created].sort((a, b) => a.email.localeCompare(b.email))
          : [created],
      );
      setAddedPassword({ email: created.email, password: newPassword });
      setNewEmail("");
      setNewPassword("");
      setNewRole("member");
      setNewOpsScope("none");
      setNewTeam("");
      setAddStatus(null);
      setAddOpen(false);
    } catch (err) {
      setAddStatus(errorMessage(err, tr("Create failed.")));
    }
  };

  const renameTeam = async (from: string, to: string) => {
    setRenameStatus("saving");
    try {
      const res = await fetch("/api/admin/teams/rename", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ from, to }),
      });
      if (!res.ok) {
        throw new Error(
          await responseErrorText(res, tr("Rename failed")),
        );
      }
      // The server relabels team-shared PROJECTS as well as members and
      // reports both counts; saying only the member count hid the half of the
      // rename with the wider blast radius.
      const out = (await res.json()) as {
        users_updated?: number;
        projects_updated?: number;
      };
      const members = out.users_updated ?? 0;
      const projects = out.projects_updated ?? 0;
      setRenameStatus(
        tr("Renamed \"{0}\" to \"{1}\" ({2}, {3}).", [from, to.trim(), tCount(members, "{0} member", "{0} members", [formatNumber(members)]), tCount(projects, "{0} shared project", "{0} shared projects", [formatNumber(projects)])]),
      );
      setRenameDraft(null);
      setFilterTeam(to.trim());
      const rows = await fetchUsers();
      if (rows !== null) setUsers(rows);
    } catch (err) {
      setRenameStatus(errorMessage(err, tr("Rename failed.")));
    }
  };

  const addDisabled =
    addStatus === "saving" || newEmail.trim() === "" || newPassword.length < 8;

  if (admin !== "admin") return <AdminGateFallback state={admin} />;

  const allRows = joinRows(users, stats);
  const teams = Array.from(
    new Set(
      allRows.map((r) => r.account?.team_id.trim() ?? "").filter(Boolean),
    ),
  ).sort();
  const q = query.trim().toLowerCase();
  const rows = allRows.filter((r) => {
    const a = r.account;
    if (q) {
      const hay = `${r.email} ${a?.team_id ?? ""}`.toLowerCase();
      if (!hay.includes(q)) return false;
    }
    if (filterRole !== "all" && (a?.role ?? "member") !== filterRole)
      return false;
    if (filterOps !== "all" && (a ? opsScopeOf(a) : "none") !== filterOps)
      return false;
    if (filterTeam !== "all") {
      const team = a?.team_id.trim() ?? "";
      if (filterTeam === "(none)" ? team !== "" : team !== filterTeam)
        return false;
    }
    return true;
  });
  const filtersActive =
    q !== "" ||
    filterRole !== "all" ||
    filterOps !== "all" ||
    filterTeam !== "all";
  const menuAccount = menu
    ? (users?.find((u) => u.email === menu.email) ?? null)
    : null;
  const menuDirty =
    menu && menuAccount
      ? menu.role !== menuAccount.role ||
        menu.team !== menuAccount.team_id ||
        menu.opsScope !== opsScopeOf(menuAccount)
      : false;

  return (
    <SetSection
      title={tr("Users")}
      intro={
        <>
          {centralAuth
            ? tr("View activity of everyone in the workspace. People, roles and teams are managed in Auth.")
            : tr("View activity and manage roles of everyone in the workspace.")}{" "}
          {rich("Numbers here show conversations and scheduled tasks per account; for windowed spend, model usage, friction signals, and the team adoption audit, open {0}.", <Link href="/analytics">{tr("Analytics")}</Link>)}
        </>
      }
    >
      {deleteWarnings ? (
        <NoticeBanner tone="warning" className="mb-3">
          <p>{tr("{0} was deleted, but some steps did not finish:", [deleteWarnings.email])}</p>
          <ul className="mt-1 list-disc pl-5">
            {deleteWarnings.warnings.map((w) => (
              <li key={w}>{localizeError(w)}</li>
            ))}
          </ul>
        </NoticeBanner>
      ) : null}
      {error ? (
        <NoticeBanner tone="danger">{error}</NoticeBanner>
      ) : (
        <ConnPanel>
          {/* ── discovery toolbar: search on its own bar, filters sharing one
              row as equal thirds. ── */}
          <div className="mb-3 grid gap-[0.55rem]">
            <Input
              id="userSearch"
              aria-label={tr("Search users")}
              placeholder={tr("Search email or team…")}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            <div className="flex flex-wrap items-center gap-[0.55rem]">
              <NativeSelect
                id="filterChatRole"
                aria-label={tr("Filter by chat role")}
                value={filterRole}
                onChange={(e) => setFilterRole(e.target.value)}
                wrapperClassName="min-w-[7.5rem] flex-1 basis-0"
              >
                <NativeSelectOption value="all">{tr("Chat: all")}</NativeSelectOption>
                {ROLES.map((r) => (
                  <NativeSelectOption key={r} value={r}>
                    {tr("Chat:")}{" "}{CHAT_ROLE_LABELS[r].toLowerCase()}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
              <NativeSelect
                id="filterOpsRole"
                aria-label={tr("Filter by Background tasks role")}
                value={filterOps}
                onChange={(e) => setFilterOps(e.target.value)}
                wrapperClassName="min-w-[7.5rem] flex-1 basis-0"
              >
                <NativeSelectOption value="all">{tr("Tasks: all")}</NativeSelectOption>
                {OPS_SCOPE_OPTIONS.map((o) => (
                  <NativeSelectOption key={o.value} value={o.value}>
                    {tr("Tasks:")}{" "}{o.label.toLowerCase()}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
              <NativeSelect
                id="filterTeam"
                aria-label={tr("Filter by team")}
                value={filterTeam}
                onChange={(e) => setFilterTeam(e.target.value)}
                wrapperClassName="min-w-[7.5rem] flex-1 basis-0"
              >
                <NativeSelectOption value="all">{tr("Team: all")}</NativeSelectOption>
                <NativeSelectOption value="(none)">{tr("Team: none")}</NativeSelectOption>
                {teams.map((t) => (
                  <NativeSelectOption key={t} value={t}>
                    {tr("Team:")}{" "}{t}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
              {!centralAuth && filterTeam !== "all" && filterTeam !== "(none)" ? (
                renameDraft === null ? (
                  <Button
                    ref={renameButtonRef}
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => {
                      setRenameStatus(null);
                      setRenameDraft(filterTeam);
                    }}
                    title={tr("Rename this team for every member and every team-shared project")}
                  >
                    {tr("Rename team")}
                  </Button>
                ) : (
                  <span className="inline-flex items-center gap-[0.35rem]">
                    <Input
                      ref={renameInputRef}
                      id="renameTeamName"
                      aria-label={tr("New name for team {0}", [filterTeam])}
                      value={renameDraft}
                      onChange={(e) => setRenameDraft(e.target.value)}
                      onKeyDown={(e) => {
                        if (
                          e.key === "Enter" &&
                          renameDraft.trim() &&
                          renameDraft.trim() !== filterTeam
                        ) {
                          renameFocusBack();
                          void renameTeam(filterTeam, renameDraft);
                        }
                        if (e.key === "Escape") {
                          renameFocusBack();
                          setRenameDraft(null);
                        }
                      }}
                      className="h-8 w-[10rem]"
                    />
                    <Button
                      type="button"
                      size="sm"
                      disabled={
                        !renameDraft.trim() ||
                        renameDraft.trim() === filterTeam ||
                        renameStatus === "saving"
                      }
                      onClick={() => {
                        renameFocusBack();
                        void renameTeam(filterTeam, renameDraft);
                      }}
                    >
                      {renameStatus === "saving" ? tr("Renaming…") : tr("Rename")}
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => {
                        renameFocusBack();
                        setRenameDraft(null);
                      }}
                    >
                      {tr("Cancel")}
                    </Button>
                  </span>
                )
              ) : null}
            </div>
          </div>
          {renameStatus && renameStatus !== "saving" ? (
            <p className="mb-2 text-[0.72rem] text-[var(--color-text-secondary)]">
              {renameStatus}
            </p>
          ) : null}
          <p className="mb-2 text-[0.72rem] text-[var(--color-text-muted)]">
        {[
          filtersActive
            ? tCount(allRows.length, "{0} of {1} account", "{0} of {1} accounts", [rows.length, allRows.length])
            : tCount(rows.length, "{0} account", "{0} accounts"),
          adminCountText(allRows.filter((r) => r.account?.role === "admin").length),
          tCount(teams.length, "{0} team", "{0} teams"),
        ].join(" · ")}
      </p>

          <Table
            containerClassName="rounded-none border-0 [scrollbar-width:thin]"
            className="text-[0.85rem] text-[var(--color-text-secondary)]"
          >
            <TableHeader>
              <TableRow className="border-[var(--color-border-subtle)]">
                <TableHead className={TH}>{tr("User")}</TableHead>
                <TableHead className={TH_NUM}>{tr("Convs")}</TableHead>
                <TableHead className={TH_NUM}>{tr("Tasks")}</TableHead>
                {/* The kebab column. A blank header leaves the row-edit
                    buttons announced with no column name at all, so the
                    name is given visually-hidden rather than dropped. */}
                <TableHead className={`${TH} w-[2.4rem] text-right`}>
                  <span className="sr-only">{tr("Actions")}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
                {loading ? (
                  <TableRow className="group/row border-[var(--color-border-subtle)]">
                    <TableCell
                      colSpan={4}
                      className={`${TD} py-4 text-center text-[var(--color-text-muted)]`}
                    >
                      {tr("Loading…")}
                    </TableCell>
                  </TableRow>
                ) : rows.length > 0 ? (
                  rows.map((row) => {
                    // Consts (not row.account/.stat property accesses) so the
                    // null-narrowing flows into the JSX callbacks below.
                    const { account, stat } = row;
                    const status = rowStatus[row.email];
                    return (
                      <TableRow key={row.email} className="group/row border-[var(--color-border-subtle)]">
                        <TableCell className={`${TD} min-w-0 sm:min-w-[12rem] whitespace-normal`}>
                          <span className="flex flex-wrap items-center gap-[0.45rem]">
                            <span
                              className={`text-[0.8rem] text-[var(--color-text-primary)] ${TD_TEXT_WRAP}`}
                            >
                              {row.email}
                            </span>
                            {account?.role === "admin" ? (
                              <RoleBadge accent>{tr("Admin")}</RoleBadge>
                            ) : null}
                            {account?.role === "viewer" ? (
                              <RoleBadge>{tr("Viewer")}</RoleBadge>
                            ) : null}
                            {account &&
                            opsScopeOf(account) !== "none" &&
                            // An admin already has the accent Admin badge;
                            // repeating "ops: admin" would present one grant as two.
                            opsScopeOf(account) !== "admin" ? (
                              <RoleBadge
                                title={
                                  opsScopeOf(account) === "run"
                                    ? tr("Background tasks contributor (creates tasks)")
                                    : tr("Background tasks viewer (read-only)")
                                }
                              >
                                {tr("ops: {0}", [{
                                    run: "contributor",
                                    view: "viewer",
                                  }[opsScopeOf(account) as "run" | "view"]])}
                              </RoleBadge>
                            ) : null}
                          </span>
                          <span className="mt-[0.18rem] block text-[0.7rem] text-[var(--color-text-muted)]">
        {rich("last active {0}{1}", formatAgo(stat?.last_activity ?? 0), account?.team_id.trim()
                              ? tr(" · team: {0}", [account.team_id.trim()])
                              : "")}
      </span>
                          {resetShown[row.email] ? (
                            /* Shown ONCE, so it needs both halves of that
                               contract: a way to take the value (16 random
                               characters are not retyped from a table cell by
                               hand) and a way to put it away again, since an
                               admin screen is often shared. Without a dismiss
                               the credential simply sat here for the rest of
                               the session. */
                            <span
                              className={`mt-[0.18rem] flex flex-wrap items-center gap-[0.3rem] text-[0.7rem] text-[var(--color-text-muted)] ${TD_TEXT_WRAP}`}
                            >
                              {tr("New password (shown once):")}{" "}
                              <code className="font-[family-name:var(--font-code)] text-[var(--color-text-secondary)]">
                                {resetShown[row.email]}
                              </code>
                              <CopyButton
                                text={resetShown[row.email]}
                                title={tr("Copy the new password")}
                                variant="compact"
                              />
                              <button
                                type="button"
                                className="touch-target text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
                                aria-label={tr("Hide the new password for {0}", [row.email])}
                                title={tr("Hide")}
                                onClick={() =>
                                  setResetShown((prev) => {
                                    const next = { ...prev };
                                    delete next[row.email];
                                    return next;
                                  })
                                }
                              >
                                ×
                              </button>
                            </span>
                          ) : null}
                          {/* Row status = the mutations that finish AFTER the
                              panel closes (role/team save, password reset).
                              Delete does not report here: its refusal is a
                              next-step paragraph and belongs under the button
                              that provoked it (see deleteError). Whatever the
                              server says still has to survive a table cell, so
                              it wraps and is width-capped. */}
                          {status ? (
                            <span
                              className={`mt-[0.18rem] text-[0.75rem] ${TD_TEXT_WRAP} ${
                                status === "saving" || status === "saved"
                                  ? "text-[var(--color-text-muted)]"
                                  : "text-[var(--color-danger-soft)]"
                              }`}
                              title={status === "saving" ? tr("Saving…") : status === "saved" ? tr("Saved") : status}
                            >
                              {status === "saving"
                                ? tr("Saving…")
                                : status === "saved"
                                  ? tr("Saved")
                                  : status}
                            </span>
                          ) : null}
                        </TableCell>
                        <TableCell className={TD_NUM}>
                          {stat ? stat.conversation_count : "—"}
                        </TableCell>
                        <TableCell className={TD_NUM}>
                          {stat ? (stat.task_count ?? 0) : "—"}
                        </TableCell>
                        <TableCell className={`${TD} w-[2.4rem] text-right`}>
                          {account && !centralAuth ? (
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              aria-label={tr("Edit {0}", [row.email])}
                              aria-haspopup="true"
                              aria-expanded={menu?.email === row.email}
                              onClick={(e) => openMenu(account, e)}
                              className="size-[1.8rem] border-transparent"
                            >
                              <Icon name="dots" className="size-4" />
                            </Button>
                          ) : null}
                        </TableCell>
                      </TableRow>
                    );
                  })
                ) : (
                  <TableRow className="group/row border-[var(--color-border-subtle)]">
                    <TableCell
                      colSpan={4}
                      className={`${TD} py-4 text-center text-[var(--color-text-muted)]`}
                    >
                      {centralAuth
                        ? tr("No users yet. People are added in Auth.")
                        : tr("No users provisioned yet — add one below.")}
                    </TableCell>
                  </TableRow>
                )}
            </TableBody>
          </Table>

          {/* ── row-edit popover (the design's .user-pop) ── */}
          {menu && menuAccount ? (
            <div
              ref={popRef}
              tabIndex={-1}
              role="dialog"
              aria-label={tr("Edit {0}", [menu.email])}
              style={{ left: menu.x, top: menu.y }}
              // max-h + scroll: the panel is fixed-positioned from an
              // estimated height, and the delete refusal is the one child that
              // can grow it by several lines — without this it could run off
              // the bottom of the viewport with no way to reach it.
              className="fixed z-[400] grid max-h-[calc(100vh-1rem)] w-[22rem] max-w-[calc(100vw-1rem)] gap-[0.7rem] overflow-y-auto rounded-[var(--radius-md)] border border-[var(--color-border-strong)] bg-[var(--color-surface-2)] px-[0.85rem] py-[0.8rem] shadow-[var(--shadow-md)] focus:outline-none motion-safe:animate-set-fade"
            >
              <div className="text-[0.76rem] font-semibold text-[var(--color-text-primary)] [overflow-wrap:anywhere]">
                {menu.email}
              </div>
              <PermissionFields
                role={menu.role}
                opsScope={menu.opsScope}
                onChange={({ role, opsScope }) =>
                  setMenu({ ...menu, role, opsScope })
                }
              />
              <div className="grid gap-[0.3rem]">
                <span className="text-[0.64rem] font-bold uppercase tracking-[0.07em] text-[var(--color-text-muted)]">
                  {tr("Team")}
                </span>
                <TeamPicker
                  id="editUserTeam"
                  label={tr("Team for {0}", [menu.email])}
                  teams={teams}
                  value={menu.team}
                  onChange={(team) => setMenu({ ...menu, team })}
                  className="h-8 min-w-0 flex-1 px-2.5 text-[0.78rem]"
                  selectClassName="h-8 min-w-0 flex-1 pr-8 pl-2.5 text-[0.78rem]"
                />
              </div>
              <div className="mt-[0.05rem] flex justify-end gap-[0.45rem]">
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => setMenu(null)}
                >
                  {tr("Cancel")}
                </Button>
                <Button
                  type="button"
                  size="sm"
                  disabled={!menuDirty}
                  onClick={() => {
                    setMenu(null);
                    void save(menuAccount, {
                      role: menu.role,
                      team_id: menu.team,
                      ops_scope: menu.opsScope,
                    });
                  }}
                >
                  {tr("Save")}
                </Button>
              </div>
              <Separator />
              <div className="flex flex-wrap items-center justify-between gap-[0.45rem]">
                {/* Rotating a password locks the user out of their current
                    one the moment it lands, so it arms first like Delete
                    beside it instead of firing off a single click. */}
                <InlineConfirmButton
                  label={tr("Reset password")}
                  confirmLabel={tr("Confirm reset")}
                  onConfirm={() => {
                    setMenu(null);
                    void resetPassword(menuAccount);
                  }}
                />
                <InlineConfirmButton
                  label={tr("Delete user")}
                  disabled={deleting !== null}
                  onConfirm={() => void remove(menuAccount)}
                />
              </div>
              {deleting === menu.email ? (
                <p className="text-[0.7rem] text-[var(--color-text-muted)]">
                  {tr("Deleting…")}
                </p>
              ) : null}
              {/* The refusal, where the action was taken. */}
              {deleteError && deleteError.email === menu.email ? (
                <DeleteRefusal
                  message={deleteError.message}
                  projects={deleteError.projects}
                  currentOwner={deleteError.email}
                  onTransferred={() => {
                    // The refusal's whole purpose is unblocking this delete,
                    // so the handover retries it rather than leaving the admin
                    // to re-open the kebab and click Confirm delete again. A
                    // second blocked project simply refuses again, naming what
                    // is left.
                    void remove(menuAccount);
                  }}
                />
              ) : null}
              {/* Deleting an account is a cascade, not a de-provision, and the
                  two-click button alone said none of it. The one thing it
                  CANNOT take is a team-shared project — the server refuses and
                  names what to transfer — so say that here too, where the
                  admin decides. */}
              <p className="mt-2 text-[0.7rem] leading-[1.5] text-[var(--color-text-muted)]">
                {tr("Deleting removes their chats, personal memories, connected MCP servers (and stored credentials), connector settings, skills, personal projects, API keys and uploaded files. Team learnings they wrote in other people’s projects stay there as written; only each project’s owner can delete them. Projects they share with a team are kept — transfer those first, from the project’s settings.")}
              </p>
            </div>
          ) : null}

          {/* ── add user ── Where Auth manages accounts, people are added in
              Auth, whose Fleet grant creates the account here. */}
          {!centralAuth ? (
            <div className="mt-2 border-t border-[var(--color-border-subtle)] pt-3">
              <RevealButton
                open={addOpen}
                closedLabel={tr("Add user")}
                onClick={() => setAddOpen((o) => !o)}
              />
              {addOpen ? (
                <ConnForm className="mt-[0.7rem]">
                  <ConnField label={tr("Email")} grow>
                    <Input
                      id="newUserEmail"
                      ref={newEmailRef}
                      aria-label={tr("New user email")}
                      type="email"
                      value={newEmail}
                      placeholder="email@example.com"
                      onChange={(e) => setNewEmail(e.target.value)}
                    />
                  </ConnField>
                  <ConnField label={tr("Password")} grow>
                    <div className="flex flex-wrap gap-[0.45rem]">
                      <Input
                        id="newUserPassword"
                        aria-label={tr("New user password")}
                        type="text"
                        value={newPassword}
                        placeholder={tr("min 8 chars")}
                        onChange={(e) => setNewPassword(e.target.value)}
                        className="min-w-[10rem] flex-1 font-[family-name:var(--font-code)] text-[0.85rem]"
                      />
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        onClick={() => setNewPassword(generatePassword())}
                      >
                        {tr("Generate")}
                      </Button>
                    </div>
                  </ConnField>
                  <div className="grid w-full gap-[0.7rem] rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] bg-[var(--color-surface-2)] p-[0.7rem]">
                    <PermissionFields
                      role={newRole}
                      opsScope={newOpsScope}
                      labelPrefix={tr("New user")}
                      onChange={({ role, opsScope }) => {
                        setNewRole(role);
                        setNewOpsScope(opsScope);
                      }}
                    />
                  </div>
                  <ConnField label={tr("Team")} grow>
                    <TeamPicker
                      id="newUserTeam"
                      label={tr("New user team")}
                      teams={teams}
                      value={newTeam}
                      onChange={setNewTeam}
                    />
                  </ConnField>
                  <Button
                    type="button"
                    onClick={() => void addUser()}
                    disabled={addDisabled}
                    aria-describedby={newEmail.trim() !== "" && newPassword.length >= 8 ? undefined : "newUserMissing"}
                  >
                    {addStatus === "saving" ? tr("Adding…") : tr("Add user")}
                  </Button>
                  <MissingFieldsHint
                    block
                    align="left"
                    id="newUserMissing"
                    missing={[
                      ...(newEmail.trim() === "" ? [tr("Email")] : []),
                      ...(newPassword.length < 8 ? [tr("Password (at least 8 characters)")] : []),
                    ]}
                  />
                </ConnForm>
              ) : null}
              {addStatus && addStatus !== "saving" ? (
                <p className="mt-2 text-[0.75rem] text-[var(--color-danger-soft)]">
                  {addStatus}
                </p>
              ) : null}
              {addedPassword ? (
                <p className="mt-2 text-[0.75rem] text-[var(--color-text-muted)]">
                  {rich("Created {0} — password (shown once): {1}", (
                    <span className="text-[var(--color-text-secondary)]">
                      {addedPassword.email}
                    </span>
                  ), (
                    <code className="font-[family-name:var(--font-code)] text-[var(--color-text-secondary)]">
                      {addedPassword.password}
                    </code>
                  ))}
                </p>
              ) : null}
              <p className="mt-2 text-[0.75rem] text-[var(--color-text-muted)]">
        {rich("Chat and Background tasks permissions are separate: a chat Viewer is read-only, while a Contributor can use Chat or create background tasks. Admin is one unified grant across both. CLI equivalent for the admin case: {0}.", <code className="font-[family-name:var(--font-code)]">
                  fleet admin add
                </code>)}
      </p>
            </div>
          ) : (
            <div className="mt-2 border-t border-[var(--color-border-subtle)] pt-3">
              <p className="text-[0.75rem] leading-[1.5] text-[var(--color-text-muted)]">
        {rich("People sign in to this Fleet through Auth and are managed there: adding someone, their Chat and Background tasks roles, their team and password resets. Granting someone Fleet in Auth creates their account here; removing it signs them out and keeps their data. {0}", centralAuth.adminUrl ? (
                  <a
                    href={centralAuth.adminUrl}
                    target="_blank"
                    rel="noreferrer"
                    className="underline"
                  >
                    {tr("Open Auth")}
                  </a>
                ) : null)}
      </p>
            </div>
          )}
        </ConnPanel>
      )}
    </SetSection>
  );
}
