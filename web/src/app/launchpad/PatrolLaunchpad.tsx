import { rich, richCount } from "@/app/lib/i18n/rich";
import { t as tr, tCount } from "@/app/lib/i18n";
// Patrol Launchpad (docs/PATROL-LAUNCHPAD.md) — the guided path from "nothing
// set up" to "an assistant on patrol, reporting back on a schedule".
//
// Seven steps (STEPS): why a patrol → the plan → hook up tools → ground rules
// (who patrols, and the non-negotiables saved as memories) → what to watch
// and how hands-on → how often → review and launch. Every number the wizard
// shows about them comes from STEPS: the counter, the bar of steps, and the
// plan, which lists the steps after its own (planSteps).
// Launch goes through the same endpoints Settings → Personas' "Start patrol"
// uses — create the chat, set its connectors, arm the schedule, run the first
// check — so every rule about patrols (the five-minute floor, auto-approve,
// ownership) stays the server's.
//
// Progress lives in sessionStorage so a person can leave to connect a tool
// (that opens in a new tab, but a reload or a closed dialog must not cost them
// their answers) and come back to the same step.

import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type Dispatch,
  type SetStateAction,
} from "react";
import { getBootstrap } from "@/app/lib/bootstrap";
import { navigate } from "@/app/lib/navigation";
import { currentDefaultModel } from "@/app/lib/modelAliases";
import { DialogShell } from "@/app/shared/ui/DialogShell";
import { Icon } from "@/app/shared/ui/Icon";
import { PatrolSchedulePicker } from "@/app/shared/ui/PatrolSchedulePicker";
import { onRadioGroupKeyDown, radioTabIndex } from "@/app/shared/ui/radioGroupKeys";
import { describeCronExpression } from "@/app/shared/lib/cron";
import { browserTimeZone } from "@/app/shared/lib/timezones";
import {
  checkPatrolSchedule,
  describePatrolScheduleProblem,
  patrolAsStored,
  type PatrolScheduleProblem,
} from "@/app/shared/lib/patrolScheduleRules";
import { btnClass, SETTINGS_INPUT } from "@/app/settings/ui/atoms";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  NativeSelect,
  NativeSelectOption,
} from "@/components/ui/native-select";
import { Textarea } from "@/components/ui/textarea";
import { MindArt, type MindLevel } from "./MindArt";
import {
  CADENCE_PRESETS,
  cadenceInSentence,
  cadenceSummary,
  connectorLabel,
  draftPrompt,
  draftTitle,
  initialSelection,
  matchingConnectors,
  MEMORY_SUGGESTIONS,
  MODE_OPTIONS,
  optionalSelection,
  PATROL_GOALS,
  usable,
  connectedTool,
  type LaunchpadConnector,
  type PatrolMode,
} from "./launchpadModel";
import { responseErrorText } from "@/app/lib/responseError";
import { readPref, removePref, writePref } from "@/app/shared/lib/storage";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { fetchMe, invalidateMe } from "@/app/shared/lib/account";
import { conversationApiUrl } from "@/app/lib/conversationApiUrl";
import { createSchedule, listSchedules, PatrolApiError, runScheduleNow, setScheduleAction } from "@/app/shared/lib/patrolApi";
import type { ChatSchedule } from "@/app/chat/ui/history";
import { AutonomousRiskModal } from "@/app/chat/ui/AutonomousRiskModal";
import { openedByTouch } from "@/app/chat/ui/toolsPicker";

export const LAUNCHPAD_PROGRESS_ITEM = "fleet.launchpad.v1";

// progressItem scopes saved answers to the signed-in account, so on a shared
// browser (sign out, sign in as someone else in the same tab — sessionStorage
// survives that) the next person never sees or launches the last one's notes,
// persona or drafted instructions.
// recoveryItem is where an unsettled launch is kept (see setCreated).
export function recoveryItem(): string {
  return `${progressItem()}:recovery`;
}

export function progressItem(): string {
  const email = getBootstrap().session?.email?.trim().toLowerCase() ?? "";
  return `${LAUNCHPAD_PROGRESS_ITEM}:${email}`;
}
export const LAUNCHPAD_LAUNCHED_ITEM = "fleet.launchpad.launched";

// "why" is the preamble (the expanding-mind ladder: why a patrol is the big
// step), "welcome" the run-through of what the wizard is about to do.
const STEPS = [
  { id: "why", label: tr("Why"), icon: "sparkles" },
  { id: "welcome", label: tr("Plan"), icon: "map-pin" },
  { id: "tools", label: tr("Tools"), icon: "plug" },
  { id: "rules", label: tr("Rules"), icon: "brain" },
  { id: "watch", label: tr("Watch"), icon: "target" },
  { id: "schedule", label: tr("Rhythm"), icon: "clock" },
  { id: "launch", label: tr("Launch"), icon: "zap" },
] as const;
type StepId = (typeof STEPS)[number]["id"];

// The plan lists the steps after its own, taken from STEPS and numbered as
// the counter numbers them ("3. Hook up your tools" is "Step 3 of 7"), and
// its heading counts them. It used to keep a list of its own, numbered 1 to
// 5 under "Five steps", which a person read against "Step 2 of 7". A step
// added to STEPS without a line here does not compile. The Chat guide's
// copy of this list is pinned to it (launchpadGuide.test.ts).
type PlannedStepId = Exclude<StepId, "why" | "welcome">;
export type PlannedStep = { id: PlannedStepId; icon: string; number: number; title: string; text: string };
export function planSteps(): PlannedStep[] {
  const copy: Record<PlannedStepId, { title: string; text: string }> = {
    tools: { title: tr("Hook up your tools"), text: tr("Email, deals, reporting — whatever you check every day.") },
    rules: { title: tr("Set your ground rules"), text: tr("Non-negotiables it remembers in every chat.") },
    watch: { title: tr("Pick what to watch"), text: tr("Misconfigured deals, spend drops, missing reports, your inbox…") },
    schedule: { title: tr("Choose a rhythm"), text: tr("Every morning, every two hours — you decide.") },
    launch: { title: tr("Launch"), text: tr("The first check runs right away, then it reports back on schedule.") },
  };
  const plan = STEPS.findIndex((s) => s.id === "welcome");
  return STEPS.slice(plan + 1).map((s, i) => {
    const id = s.id as PlannedStepId;
    return { id, icon: s.icon, number: plan + 2 + i, ...copy[id] };
  });
}

// What takes the focus when a view comes on screen (a step's heading, the
// launch screen's progress, Watch it work), and when the control that had it
// goes away. One per view, except that a view may also show a message that
// comes first (data-launchpad-focus="first": the server's refusal on Rhythm),
// so it is read in full rather than cut off by the heading.
const VIEW_FOCUS = "[data-launchpad-focus]";
function viewFocus(panel: Element | null | undefined): HTMLElement | null {
  return (
    panel?.querySelector<HTMLElement>('[data-launchpad-focus="first"]') ??
    panel?.querySelector<HTMLElement>(VIEW_FOCUS) ??
    null
  );
}

type Memory = {
  id: string;
  content: string;
  kind?: string;
  pinned?: boolean;
  source?: string;
  retired_at?: number;
};

// activeMemories is what a turn actually reads: /api/memories is the
// management view and also lists retired memories and unaccepted proposals
// (source "proposed"), neither of which is injected into a chat — so neither
// is shown as a ground rule or handed to the patrol drafter.
// newRequestId makes a launch's idempotency key: random and unguessable where
// the browser offers crypto.randomUUID (every secure context), with a
// time-and-random fallback that is still unique per launch.
function newRequestId(): string {
  try {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return `launchpad-${crypto.randomUUID()}`;
  } catch {
    // fall through
  }
  return `launchpad-${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
}

export function activeMemories(all: Memory[]): Memory[] {
  return all.filter((m) => !m.retired_at && m.source !== "proposed");
}

/**
 * withMemory adds a just-saved memory to the roster in the store's order —
 * pinned first — so the drafter's 50-memory window (taken from the front)
 * keeps a new pinned rule instead of dropping it off the end.
 */
export function withMemory(list: Memory[], mem: Memory): Memory[] {
  if (list.some((m) => m.id === mem.id)) return list;
  const at = mem.pinned ? 0 : list.filter((m) => m.pinned).length;
  return [...list.slice(0, at), mem, ...list.slice(at)];
}
type UserPersona = { ref: string; display_name: string; description?: string };

type Saved = {
  step: StepId;
  selected: string[] | null;
  persona: string;
  goals: string[];
  notes: string;
  mode: PatrolMode;
  cron: string;
  timezone: string;
  title: string;
  prompt: string;
  // Edits are tracked per field: renaming the patrol must not freeze its
  // instructions. promptBasis is the template the custom instructions were
  // written against, so a later change to the plan can be pointed out.
  titleEdited: boolean;
  promptEdited: boolean;
  promptBasis: string;
  summary: string;
  // Non-negotiables saved on Ground rules: they are memories the moment they
  // are saved, which the launch step must not pretend otherwise about.
  memoriesAdded: number;
};

const FRESH: Saved = {
  step: "why",
  selected: null,
  persona: "",
  goals: [],
  notes: "",
  mode: "suggest",
  cron: CADENCE_PRESETS[0].cron,
  timezone: "",
  title: "",
  prompt: "",
  titleEdited: false,
  promptEdited: false,
  promptBasis: "",
  summary: "",
  memoriesAdded: 0,
};

function loadSaved(): Saved {
  try {
    const raw = window.sessionStorage.getItem(progressItem());
    if (!raw) return { ...FRESH, timezone: browserTimeZone() };
    const parsed = JSON.parse(raw) as Partial<Saved>;
    const step = STEPS.some((s) => s.id === parsed.step) ? (parsed.step as StepId) : "why";
    const mode: PatrolMode = MODE_OPTIONS.some((m) => m.id === parsed.mode)
      ? (parsed.mode as PatrolMode)
      : FRESH.mode;
    return { ...FRESH, timezone: browserTimeZone(), ...parsed, step, mode };
  } catch {
    return { ...FRESH, timezone: browserTimeZone() };
  }
}

// A failed step names itself ahead of the server's reason ("Could not arm the
// patrol: over the cap"), so the banner says which of the launch's several
// requests refused. An empty body already reads "<step> (NNN)" from
// responseErrorText and is not prefixed twice.
async function stepErrorText(res: Response, step: string): Promise<string> {
  return stepMessage(await responseErrorText(res, step), step);
}

// stepMessage prefixes a refusal with the step it stopped, unless the text
// already is that step's own fallback ("<step> (<status>)").
function stepMessage(text: string, step: string): string {
  return text.startsWith(`${step} (`) ? text : `${step}: ${text}`;
}

// draftRefusal is why the server refused "Draft it with AI", said once. Its
// 502 is the generic "could not draft" (the model failed), which the wizard
// words itself; any other refusal (a draft already being written, memories
// that could not be read) is the server's own reason, translated. There is
// no step prefix: the draft is one request, and its reason names it already.
async function draftRefusal(res: Response): Promise<string> {
  if (res.status === 502) return tr("The assistant could not draft this patrol.");
  return responseErrorText(res, tr("The assistant could not draft this patrol"));
}

// asSentence starts a reason with a capital and ends it with a full stop, so
// it reads as the first sentence of a longer message: the server's reasons
// are lower-case phrases ("a draft is already being written; wait for it to
// finish") in English.
function asSentence(text: string): string {
  const t = text.trim();
  if (!t) return t;
  const s = t.charAt(0).toUpperCase() + t.slice(1);
  return /[.!?…]$/.test(s) ? s : `${s}.`;
}

// The patrols and timers on or paused in a chat, as a rollback reads them.
type LiveSchedule = Pick<ChatSchedule, "id" | "kind" | "status" | "title" | "prompt" | "cron" | "timezone">;

// checkChat reads what a rollback must know before it removes a launch's
// chat: whether the chat has any message in it, its name now (the person may
// have renamed it), and the patrols and timers on or paused in it. A chat the
// server no longer has (404) is empty: there is nothing left to keep. null: it
// could not be read, and a rollback that cannot tell must not delete.
// The schedules are read from their own route: the chat read lists them too,
// but answers an empty list when it cannot read them, which a rollback would
// take for none.
async function checkChat(conversationId: string): Promise<{ used: boolean; title: string; schedules: LiveSchedule[] } | null> {
  const url = conversationApiUrl(conversationId, "?limit=1");
  if (!url) return null;
  const res = await fetch(url, { cache: "no-store" }).catch(() => null);
  if (res?.status === 404) return { used: false, title: "", schedules: [] };
  if (!res?.ok) return null;
  const data = (await res.json().catch(() => null)) as {
    conversation?: { title?: unknown } | null;
    history?: unknown;
  } | null;
  if (!data || !Array.isArray(data.history)) return null;
  const schedules = await listSchedules(conversationId).then(
    (r) => (Array.isArray(r.schedules) ? r.schedules : null),
    (e: unknown) => (e instanceof PatrolApiError && e.status === 404 ? [] : null),
  );
  if (!schedules) return null;
  return {
    used: data.history.length > 0,
    title: typeof data.conversation?.title === "string" ? data.conversation.title.trim() : "",
    schedules: schedules.filter((s) => s?.status === "active" || s?.status === "paused"),
  };
}

// ArmedPatrol is the patrol a launch asks the server to arm, as the server
// stores it and lists it from then on (patrolAsStored: trimmed, the cadence
// without a CRON_TZ= prefix). The launch keeps it from just before that
// request goes out, so a rollback can still find the patrol when the server's
// answer, and with it the patrol's ID, never reached the wizard: the reply was
// lost, or the page reloaded first.
type ArmedPatrol = { title: string; prompt: string; cron: string; timezone: string };

// isLaunchPatrol says whether s is the patrol the launch armed. Once its ID
// is known, the ID alone decides, whatever has become of that patrol since.
// Without one, the patrol must still be exactly what the launch sent: a
// recurring patrol with that name, instructions, cadence and zone. A patrol
// the person armed in the chat by hand (the chat's patrol form or the Patrols
// page, which write no message), or the launch's own changed since, is then
// theirs, and a rollback keeps the chat with it. With neither (an older
// build's saved launch, or one that never got as far as arming), no patrol is
// the launch's.
function isLaunchPatrol(s: LiveSchedule, launch: { scheduleId: string; armed?: ArmedPatrol }): boolean {
  const { scheduleId, armed } = launch;
  if (scheduleId) return s.id === scheduleId;
  return (
    !!armed &&
    s.kind !== "timer" &&
    s.title === armed.title &&
    s.prompt === armed.prompt &&
    s.cron === armed.cron &&
    s.timezone === armed.timezone
  );
}

type LaunchPhase = "conversation" | "tools" | "schedule" | "first-run";
type LaunchState = {
  phase: LaunchPhase | "done";
  error?: string;
  conversationId?: string;
  // How the first check went once the patrol was armed.
  // "unknown": the run-now request got no answer at all, so it may or may
  // not have started — the copy must not invite a second, duplicate run.
  firstRun?: "running" | "refused" | "skipped" | "unknown";
  // The server refused the schedule itself (400 on arming), so Back to the
  // plan goes to Rhythm, where it is changed, with the server's reason.
  scheduleRefused?: boolean;
};
const LAUNCH_PHASES: { id: LaunchPhase; label: string }[] = [
  { id: "conversation", label: tr("Opening the patrol chat") },
  { id: "tools", label: tr("Switching on your tools") },
  { id: "schedule", label: tr("Arming the schedule") },
  { id: "first-run", label: tr("Starting the first check") },
];

export function PatrolLaunchpad({ onClose }: { onClose: () => void }) {
  const [state, setState] = useState<Saved>(loadSaved);
  const patch = useCallback((p: Partial<Saved>) => setState((s) => ({ ...s, ...p })), []);
  // The Ground rules step's rule being typed, that its save is on its way,
  // and the rules it saved. Next and Back unmount a step, so they are held
  // here while the Launchpad is open (#2105 QA): a rule typed but not added
  // is still there after a look at the next step, and a save still on its
  // way is not offered again. Not with the progress in sessionStorage.
  const [ruleDraft, setRuleDraft] = useState("");
  const [ruleBusy, setRuleBusy] = useState(false);
  const [rulesAdded, setRulesAdded] = useState<string[]>([]);
  // Whether the Schedule step shows its custom builder, held here for the
  // same reason. Null until it is chosen: the step then opens the builder
  // for a schedule that is none of its presets.
  const [scheduleCustom, setScheduleCustom] = useState<boolean | null>(null);
  const stepIndex = STEPS.findIndex((s) => s.id === state.step);

  // Data the steps read.
  const [connectors, setConnectors] = useState<LaunchpadConnector[] | null>(null);
  const [memories, setMemories] = useState<Memory[] | null>(null);
  const [workspacePersonas, setWorkspacePersonas] = useState<string[]>([]);
  const [defaultPersona, setDefaultPersona] = useState("");
  const [userPersonas, setUserPersonas] = useState<UserPersona[]>([]);
  const [loadError, setLoadError] = useState<string | null>(null);
  // Whether the catalog ever loaded. Until it has, the person's selection is
  // unknown, and launch must leave the server's default connector seed alone
  // rather than replace it with an empty set.
  const [catalogLoaded, setCatalogLoaded] = useState(false);
  // A read-only viewer can read the preamble but cannot save memories or
  // create a patrol (every write is refused for the viewer role), so the
  // flow stops there with an explanation instead of failing at Launch.
  const [readOnly, setReadOnly] = useState(false);
  const [pendingRiskAction, setPendingRiskAction] = useState<(() => void) | null>(null);
  // Autonomous was confirmed on the risk prompt in this visit. Entering
  // Autonomous always asks, as it does in the chat: an earlier acceptance
  // makes the account eligible, it is not consent to this patrol
  // (docs/CONVERSATION-AUTO-APPROVE.md). Picking the mode asks; a mode
  // restored from saved progress was never confirmed, so Launch asks then.
  const autonomousConfirmedRef = useRef(false);

  // Each read takes a generation; only the latest one's answer lands, so a
  // slow earlier read (mount, then a focus refresh) cannot overwrite a newer.
  const connectorsGen = useRef(0);
  const loadConnectors = useCallback(async () => {
    const gen = ++connectorsGen.current;
    try {
      const res = await fetch("/api/mcp-servers", { cache: "no-store" });
      if (!res.ok) throw new Error(await stepErrorText(res, tr("Could not load your connectors")));
      const data = (await res.json()) as { servers?: LaunchpadConnector[] };
      if (gen !== connectorsGen.current) return;
      setConnectors(data.servers ?? []);
      setCatalogLoaded(true);
      setLoadError(null);
    } catch (e) {
      if (gen !== connectorsGen.current) return;
      // The list stays as it was: unknown (null) if it never loaded, which
      // every step shows as "couldn't check", never as "no tools".
      // A failed refresh leaves the catalog unknown again: the list on screen
      // may be stale (a tool connected or removed in the other tab), so launch
      // must not replace the server's connector seed with it.
      setCatalogLoaded(false);
      setLoadError(errorMessage(e, tr("Could not load your connectors.")));
    }
  }, []);

  const [memoriesFailed, setMemoriesFailed] = useState(false);
  // A local add bumps the generation too: a read that left before the save
  // must not land after it and drop the memory the person just added.
  const memoriesGen = useRef(0);
  const loadMemories = useCallback(async () => {
    const gen = ++memoriesGen.current;
    try {
      const res = await fetch("/api/memories", { cache: "no-store" });
      if (!res.ok) throw new Error();
      const data = (await res.json()) as { memories?: Memory[] };
      if (gen !== memoriesGen.current) return;
      setMemories(activeMemories(data.memories ?? []));
      setMemoriesFailed(false);
    } catch {
      if (gen !== memoriesGen.current) return;
      // Unknown is not "none": a failed read keeps the roster unknown, so the
      // Plan step does not claim zero memories and the AI draft — which must
      // not contradict memories every patrol turn still receives — waits.
      setMemoriesFailed(true);
    }
  }, []);

  useEffect(() => {
    // Deferred a microtask so no state is set synchronously inside the effect.
    queueMicrotask(() => {
      void loadConnectors();
      void loadMemories();
    });
    // Unknown role (an unreadable record): the server still refuses what a
    // viewer cannot do.
    void fetchMe().then((me) => {
      if (me?.role === "viewer") {
        setReadOnly(true);
        // A viewer sees only the preamble, even with progress saved on a
        // later step from before their role changed (or after a quick Next
        // while this read was in flight). The server still refuses every
        // write a viewer attempts; this keeps the screen honest.
        setState((cur) => (cur.step === "why" ? cur : { ...cur, step: "why" }));
      }
    });
    void (async () => {
      try {
        const res = await fetch("/api/personas", { cache: "no-store" });
        if (!res.ok) return;
        const data = (await res.json()) as {
          personas?: string[];
          default?: string;
          user_personas?: UserPersona[] | null;
        };
        const workspace = data.personas ?? [];
        // null means the personal roster could not be read ("unknown"), not
        // "none" — a saved user: persona is only judged against a real list.
        const usersKnown = Array.isArray(data.user_personas);
        const users = data.user_personas ?? [];
        setWorkspacePersonas(workspace);
        setDefaultPersona(data.default ?? "");
        setUserPersonas(users);
        // A persona saved in earlier progress may have been deleted since:
        // fall back to the workspace default rather than launch a stale ref.
        setState((cur) =>
          cur.persona &&
          !workspace.includes(cur.persona) &&
          (cur.persona.startsWith("user:") ? usersKnown && !users.some((u) => u.ref === cur.persona) : true)
            ? { ...cur, persona: "" }
            : cur,
        );
      } catch {
        // Personas are optional; the patrol runs on the workspace default.
      }
    })();
  }, [loadConnectors, loadMemories]);

  // Connecting a tool happens in a new tab; coming back refreshes the list.
  useEffect(() => {
    const onFocus = () => void loadConnectors();
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [loadConnectors]);

  // Persist progress (not while launching or after launch: those clear it).
  const [launch, setLaunch] = useState<LaunchState | null>(null);
  const [drafting, setDrafting] = useState(false);
  // What a launch has created so far, so a failure can be rolled back.
  // What a launch has created so far. `pendingCreate` holds the create
  // request while its outcome is unknown (the request or its reply was lost):
  // the chat may exist without its ID ever reaching us. The request carries a
  // per-launch idempotency key (client_request_id), so sending it again is
  // safe and answers with the chat it made, if it made one.
  // `phase` is the step the launch was on, so the recovery screen after a
  // reload marks the step that failed (an item saved without one, by an
  // older build, falls back to the old guess).
  // `armed` is the patrol the launch asked the server to arm (isLaunchPatrol),
  // from just before that request until the launch settles; a refusal drops
  // it, since nothing was armed.
  type Created = {
    conversationId: string;
    scheduleId: string;
    pendingCreate?: { body: Record<string, string> };
    phase?: LaunchPhase;
    armed?: ArmedPatrol;
  };
  const created = useRef<Created>({ conversationId: "", scheduleId: "" });
  // What a launch has created is also kept in session storage while it is
  // unsettled (a chat made, or a create whose outcome is unknown), so a
  // reload at the error screen can still settle it and roll it back instead
  // of forgetting it. Every change goes through setCreated. A launch is
  // settled when it succeeds, when it is rolled back (backToPlan), or when its
  // chat is handed to the person: by Open the chat (openPatrol), or by a
  // rollback that finds the person has used the chat (messages in it, or a
  // patrol or timer the launch did not set) and keeps it. A settled launch
  // leaves nothing in `created`, so only an unsettled one can be rolled back.
  const setCreated = useCallback((next: Created) => {
    created.current = next;
    try {
      if (next.conversationId || next.pendingCreate) {
        window.sessionStorage.setItem(recoveryItem(), JSON.stringify(next));
      } else {
        window.sessionStorage.removeItem(recoveryItem());
      }
    } catch {
      // Storage unavailable: recovery lasts for this page only.
    }
  }, []);
  // A launch left unsettled by a reload comes back on its error screen, where
  // Back to the plan (or closing) settles and rolls it back, and Open the
  // chat settles it by handing the chat over.
  useEffect(() => {
    let saved: Created | null = null;
    try {
      const raw = window.sessionStorage.getItem(recoveryItem());
      saved = raw ? (JSON.parse(raw) as Created) : null;
    } catch {
      saved = null;
    }
    if (!saved || !(saved.conversationId || saved.pendingCreate)) return;
    const recovered = saved;
    created.current = recovered;
    const phase = LAUNCH_PHASES.find((p) => p.id === recovered.phase)?.id ?? (recovered.pendingCreate ? "conversation" : "tools");
    queueMicrotask(() => {
      setState((cur) => ({ ...cur, step: "launch" }));
      setLaunch({
        phase,
        error: tr("Your last launch didn’t finish. Go back to the plan to clean up what it left, then launch again."),
        conversationId: recovered.conversationId || undefined,
      });
    });
  }, []);
  // Sends a keyed create and returns the chat's ID, or "" when the outcome is
  // unknown (no reply, or one that could not be read). A clean HTTP error
  // throws: the server refused, so nothing was made.
  const sendCreate = async (body: Record<string, string>): Promise<string> => {
    const res = await fetch("/api/conversations", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      // keep_title: the patrol's name stays the chat's name past its first run.
      body: JSON.stringify({ ...body, keep_title: true }),
    }).catch(() => null);
    if (!res) return "";
    if (!res.ok) throw new Error(await stepErrorText(res, tr("Could not create the patrol chat")));
    return res
      .json()
      .then((d: { id?: string }) => (typeof d?.id === "string" ? d.id : ""))
      .catch(() => "");
  };
  // Settles an unknown create by sending it again with the same key: the
  // server answers with the chat the first attempt made (or makes it now, to
  // be rolled back like any other). True when settled.
  const resolvePendingCreate = async (): Promise<boolean> => {
    const pending = created.current.pendingCreate;
    if (!pending) return true;
    const id = await sendCreate(pending.body).catch(() => "");
    if (!id) return false;
    setCreated({ ...created.current, conversationId: id, pendingCreate: undefined });
    return true;
  };
  useEffect(() => {
    if (launch) return;
    // Private mode: progress just is not remembered.
    writePref(progressItem(), JSON.stringify(state), "session");
  }, [state, launch]);

  // The person's optional choices, plus every usable always-on connector the
  // catalog has now — one set up in another tab after a box was ticked must
  // still count, since the patrol will use it.
  const selected = useMemo(() => {
    const base = state.selected ?? (connectors ? initialSelection(connectors) : []);
    const alwaysOn = (connectors ?? []).filter((c) => c.always_on && usable(c)).map((c) => c.name);
    return [...new Set([...base, ...alwaysOn])];
  }, [state.selected, connectors]);
  // The schedule on its own (the plan's Rhythm row, the instructions, the
  // draft request) and inside the success screen's sentence.
  const cadenceText = useMemo(() => cadenceSummary(state.cron, state.timezone || "UTC"), [state.cron, state.timezone]);
  const cadenceSentence = useMemo(() => cadenceInSentence(state.cron, state.timezone || "UTC"), [state.cron, state.timezone]);

  const template = useMemo(
    () =>
      draftPrompt({
        goals: state.goals,
        notes: state.notes,
        connectors: connectors ?? [],
        selected,
        mode: state.mode,
        cadenceLabel: cadenceText,
      }),
    [state.goals, state.notes, connectors, selected, state.mode, cadenceText],
  );
  // Until the person edits the instructions (or the assistant drafts them),
  // the review step shows the live template, so going back to change a goal
  // updates the draft instead of leaving a stale one.
  const title = state.titleEdited ? state.title : draftTitle(state.goals);
  // The name the patrol is actually saved under: an emptied name field falls
  // back to "My patrol" in both requests and on every screen that names it.
  const savedTitle = title.trim() || tr("My patrol");
  const prompt = state.promptEdited ? state.prompt : template;
  const promptStale = state.promptEdited && state.promptBasis !== template;

  // The server's schedule rules (patrolScheduleRules.ts), with the zone the
  // launch sends. A schedule it would refuse never gets past Rhythm, and never
  // launches: the chat is created before the patrol is armed.
  const scheduleProblem = useMemo(
    () => checkPatrolSchedule(state.cron, state.timezone || "UTC"),
    [state.cron, state.timezone],
  );
  const canNext =
    (state.step !== "watch" || state.goals.length > 0 || state.notes.trim().length > 0) &&
    (state.step !== "schedule" || scheduleProblem === null);
  const go = (delta: number) => {
    const next = STEPS[Math.min(STEPS.length - 1, Math.max(0, stepIndex + delta))];
    patch({ step: next.id });
  };
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const headerRef = useRef<HTMLDivElement | null>(null);

  // The focus follows the screen. A step change (Next, Back, Change the
  // rhythm, the way back from a failed launch) and the launch screen coming
  // or going replace what the focus was on, and Next itself turns disabled on
  // a step that needs an answer first (Watch, with nothing picked yet): the
  // focus fell out of the dialog onto the page behind it. It goes to the new
  // view's VIEW_FOCUS instead: a step's heading, so a screen reader says
  // where the person is now and Tab carries on into the step from its top;
  // on the launch screen, its progress (or Watch it work, once it is live).
  // Not on open: the dialog takes the focus itself then (DialogShell).
  const view = launch ? "launching" : state.step;
  const shownView = useRef(view);
  useEffect(() => {
    if (shownView.current === view) return;
    shownView.current = view;
    bodyRef.current?.scrollTo?.({ top: 0 });
    viewFocus(headerRef.current?.closest('[role="dialog"]'))?.focus({ preventScroll: true });
  }, [view]);
  // And when anything else takes away the control that has the focus (a
  // "Set up" link that becomes a ticked tool when the person comes back from
  // setting it up, a notice whose button did its job), the focus goes back
  // to the view's VIEW_FOCUS rather than to the page behind the dialog. Only
  // when something was removed (as Radix's FocusScope does): the focus on the
  // body for another reason is left alone. Without scrolling: a person who
  // scrolled down a step stays where they were. Not while the Autonomous
  // confirmation is open over the Launchpad: the focus is that dialog's.
  const riskOpen = pendingRiskAction !== null;
  useEffect(() => {
    const panel = headerRef.current?.closest<HTMLElement>('[role="dialog"]');
    if (!panel || riskOpen) return;
    const observer = new MutationObserver((mutations) => {
      const active = document.activeElement;
      if (active && active !== document.body) return;
      if (!mutations.some((m) => m.removedNodes.length > 0)) return;
      viewFocus(panel)?.focus({ preventScroll: true });
    });
    observer.observe(panel, { childList: true, subtree: true });
    return () => observer.disconnect();
  }, [riskOpen]);

  const doLaunch = async (acceptedOverride = false) => {
    // Never launch over a draft in flight: it would save the template and
    // then show the assistant's text as if it had been launched.
    if (drafting) return;
    if (state.mode === "autonomous" && !autonomousConfirmedRef.current && !acceptedOverride) {
      setPendingRiskAction(() => () => void doLaunch(true));
      return;
    }
    let phase: LaunchPhase = "conversation";
    let scheduleRefused = false;
    const setPhase = (next: LaunchPhase) => {
      phase = next;
      setCreated({ ...created.current, phase: next });
      setLaunch({ phase: next });
    };
    setCreated({ conversationId: "", scheduleId: "" });
    try {
      setPhase("conversation");
      // The connector set to persist. With a known catalog it is what the
      // Tools step shows. When the catalog is unknown (a refresh failed) but
      // the person made explicit choices, read it again now, before anything
      // is created: skipping the replacement would silently drop a tool the
      // plan promised, and a stale list could drop one set up meanwhile. If
      // it still cannot be read the launch stops here, with nothing created.
      // Never chose and never loaded: the server's defaults stand.
      let toolsCatalog: LaunchpadConnector[] | null = catalogLoaded ? (connectors ?? []) : null;
      if (!toolsCatalog && state.selected !== null) {
        const res = await fetch("/api/mcp-servers", { cache: "no-store" }).catch(() => null);
        if (!res?.ok) throw new Error(tr("Couldn’t confirm the tools you picked. Check your connection and try again."));
        toolsCatalog = ((await res.json()) as { servers?: LaunchpadConnector[] }).servers ?? [];
      }
      const toolsSelection = toolsCatalog
        ? [
            ...new Set([
              ...(state.selected ?? initialSelection(toolsCatalog)),
              ...toolsCatalog.filter((c) => c.always_on && usable(c)).map((c) => c.name),
            ]),
          ]
        : [];
      const body: Record<string, string> = { title: savedTitle, model: currentDefaultModel() };
      if (state.persona) body.persona = state.persona;
      // A fresh idempotency key per launch: a create whose reply is lost is
      // sent again with it (now, and on Back or close), and the server
      // answers with the chat it already made instead of a second one.
      body.client_request_id = newRequestId();
      let conversationId = await sendCreate(body);
      if (!conversationId) conversationId = await sendCreate(body); // one immediate retry
      if (!conversationId) {
        setCreated({ ...created.current, pendingCreate: { body } });
        throw new Error(
          tr("Couldn’t confirm whether the patrol chat “{0}” was created. Check your connection and try again.", [body.title]),
        );
      }
      setCreated({ ...created.current, conversationId });
      const toolsUrl = conversationApiUrl(conversationId, "/mcp-servers");
      if (!toolsUrl) throw new Error(tr("The server returned an invalid chat id."));

      setPhase("tools");
      // Only replace the chat's connector set when the catalog is known: an
      // unknown selection keeps the defaults the server seeded at creation.
      if (toolsCatalog) {
        const toolsRes = await fetch(toolsUrl, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ enabled_optional: optionalSelection(toolsCatalog, toolsSelection), accounts: {} }),
        });
        if (!toolsRes.ok) throw new Error(await stepErrorText(toolsRes, tr("Could not switch on the patrol's tools")));
      }

      setPhase("schedule");
      const armStep = tr("Could not arm the patrol");
      const approvalMode =
        state.mode === "autonomous"
          ? "autonomous"
          : state.mode === "act"
            ? "auto"
            : "manual";
      const patrol = {
        title: savedTitle,
        prompt: prompt.trim(),
        cron: state.cron.trim(),
        timezone: (state.timezone || "").trim() || "UTC",
      };
      // Kept before the request goes out: if its answer is lost, or the page
      // reloads first, the patrol may be armed with no ID here to cancel it
      // by, and a rollback finds it by this instead.
      setCreated({ ...created.current, armed: patrolAsStored(patrol) });
      let sched;
      try {
        sched = await createSchedule(
          conversationId,
          {
            ...patrol,
            auto_approve: approvalMode !== "manual",
            approval_mode: approvalMode,
            // The chat is new, so the launch adds its patrol rather than
            // changing one set there from another tab in the meantime
            // (without this, the server updates a chat's patrol in place).
            allow_multiple: true,
          },
          armStep,
        );
      } catch (e: unknown) {
        // A refusal (a 4xx, or an ID the URL gate stopped before sending)
        // armed nothing. A 5xx may have come after the patrol was armed (the
        // approval mode failed to save, say), and no answer at all says
        // nothing, so both keep it to look for.
        if (e instanceof PatrolApiError && e.status < 500) setCreated({ ...created.current, armed: undefined });
        if (state.mode === "autonomous" && e instanceof PatrolApiError && e.status === 409) {
          invalidateMe();
          const cleaned = await backToPlan();
          if (cleaned) {
            setPendingRiskAction(() => () => void doLaunch(true));
          }
          return;
        }
        // 400 is the store refusing the schedule (ErrInvalidChatSchedule):
        // the browser judged it with its own zone database, which can differ
        // from the server's (patrolScheduleRules.ts).
        scheduleRefused = e instanceof PatrolApiError && e.status === 400;
        throw e instanceof PatrolApiError ? new Error(stepMessage(e.message, armStep)) : e;
      }
      const scheduleId = sched.schedule?.id ?? "";
      setCreated({ ...created.current, scheduleId });

      setPhase("first-run");
      // The patrol is armed from here on; a refused first run (a full queue,
      // say) is reported, not treated as a failed launch.
      let firstRun: LaunchState["firstRun"] = "skipped";
      if (scheduleId) {
        firstRun = await runScheduleNow(conversationId, scheduleId).then(
          (): LaunchState["firstRun"] => "running",
          (e: unknown): LaunchState["firstRun"] =>
            !(e instanceof PatrolApiError) ? "unknown" : e.status === 0 ? "skipped" : "refused",
        );
      }
      // Storage unavailable: nothing to clean up.
      removePref(progressItem(), "session");
      writePref(LAUNCHPAD_LAUNCHED_ITEM, "1");
      setCreated({ conversationId: "", scheduleId: "" });
      setLaunch({ phase: "done", conversationId, firstRun });
    } catch (e) {
      setLaunch({
        phase,
        error: errorMessage(e, tr("Launch failed.")),
        conversationId: created.current.conversationId || undefined,
        scheduleRefused: scheduleRefused || undefined,
      });
    }
  };

  // The server's reason for refusing a schedule, shown on Rhythm while that
  // schedule is still the one chosen.
  const [scheduleRefusal, setScheduleRefusal] = useState<{ cron: string; timezone: string; text: string } | null>(null);
  // Back to the plan: the rollback, then the step to fix. A refused schedule
  // is fixed on Rhythm; any other failure goes back to Launch, as before.
  // The step changes in the same render that closes the launch screen, so
  // the focus moves once, to Rhythm, not to Launch and then on to Rhythm.
  const goBackToPlan = async () => {
    const refusal = launch?.scheduleRefused ? (launch.error ?? "") : null;
    await backToPlan(
      refusal === null
        ? undefined
        : () => {
            setScheduleRefusal({ cron: state.cron, timezone: state.timezone, text: refusal });
            patch({ step: "schedule" });
          },
    );
  };

  // rollback undoes a half-finished launch before going back to the plan, so
  // a retry never leaves an orphaned chat — or an armed patrol — behind. The
  // schedule is cancelled first: on a deployment that soft-deletes
  // conversations, deleting the chat alone leaves its patrol armed until it
  // next fires (and on, if an administrator restores the chat before then).
  // Each step counts as done when the server confirms it, or says the thing
  // is already gone (404). Anything else keeps what is left in `created` and
  // shows an error, so Back to the plan (or closing) tries again rather than
  // forgetting a chat — or an armed patrol — it could not remove.
  // One rollback runs at a time, and while it runs the error screen's buttons
  // and the close do nothing (a close rolls back through here too): a second
  // Back or close would race the first, and Open the chat (openPatrol) would
  // hand over a chat the rollback may already be deleting. The buttons read
  // as disabled but keep the focus.
  const rollingBackRef = useRef(false);
  const [rollingBack, setRollingBack] = useState(false);
  // `then` runs once the rollback is done, with the launch screen's closing.
  const backToPlan = async (then?: () => void): Promise<boolean> => {
    if (rollingBackRef.current) return false;
    rollingBackRef.current = true;
    setRollingBack(true);
    try {
      return await rollBack(then);
    } finally {
      rollingBackRef.current = false;
      setRollingBack(false);
    }
  };
  const rollBack = async (then?: () => void): Promise<boolean> => {
    // An unknown create first: find the chat it may have made, or stay put.
    if (!(await resolvePendingCreate())) {
      setLaunch((cur) => ({
        ...(cur ?? { phase: "conversation" }),
        error: tr("Couldn’t confirm whether the patrol chat “{0}” was created. Check your connection and try again.", [created.current.pendingCreate?.body.title ?? ""]),
      }));
      return false;
    }
    const { conversationId, scheduleId, armed } = created.current;
    const settled = (res: Response | null) => res !== null && (res.ok || res.status === 404);
    if (conversationId) {
      // A chat the person has used is never rolled back: one with messages in
      // it, or with a patrol or timer in it that is not the launch's own
      // (isLaunchPatrol). The launch writes no message before its schedule is
      // armed, so a message means the person has used the chat (opened from
      // Chat or another tab while this launch sat unsettled, say after a
      // reload), or the patrol's first check ran; and it arms one patrol, so
      // any other was set by hand (or, with no ID to know it by, is the
      // launch's own changed by hand). Either way the chat is theirs now and
      // stays as it is, every patrol in it too (the launch's own included),
      // and the screen says so. A chat that cannot be read is not removed.
      const check = await checkChat(conversationId);
      // Should two patrols both match what the launch sent (no ID), one was
      // set by hand; whichever is not taken as the launch's counts as theirs,
      // so the chat is kept and neither is cancelled.
      const own = check?.schedules.find((s) => isLaunchPatrol(s, created.current));
      const theirs = !!check?.schedules.some((s) => s !== own);
      if (!check || check.used || theirs) {
        if (check) setCreated({ conversationId: "", scheduleId: "" });
        const name = check?.title || savedTitle;
        // Only the launch's own patrol is pointed at: one the person set
        // they know about, and is theirs to keep running.
        const ownOn = own?.status === "active";
        setLaunch((cur) => ({
          ...(cur ?? { phase: "conversation" }),
          error: !check
            ? scheduleId || armed
              ? tr("Couldn’t stop the half-launched patrol. Try again, or open the chat and remove it in Patrols & timers (More options → Patrol & schedule).")
              : tr("Couldn’t remove the half-created patrol chat. Try again, or open it and delete it from Chat.")
            : check.used
              ? ownOn
                ? tr("“{0}” has messages in it now, so it was kept, and its patrol is still on. Open the chat to pause it from the Patrol bar.", [name])
                : tr("“{0}” has messages in it now, so it was kept. You’ll find it in your Chat list.", [name])
              : ownOn
                ? tr("“{0}” now has a patrol or timer you set or changed yourself, so it was kept, and the patrol the launch armed is still on. Open the chat to pause it from the Patrol bar.", [name])
                : tr("“{0}” now has a patrol or timer you set or changed yourself, so it was kept. You’ll find it in your Chat list.", [name]),
          conversationId,
        }));
        return false;
      }
      // The launch's own patrol is cancelled by the ID the read found, which
      // covers one armed while its ID never reached the wizard. An id the URL
      // gate refuses is never sent; it counts as not settled.
      if (own) {
        const cancelled = await setScheduleAction(conversationId, own.id, "cancel").then(
          () => true,
          (e: unknown) => e instanceof PatrolApiError && e.status === 404,
        );
        if (!cancelled) {
          setLaunch((cur) => ({
            ...(cur ?? { phase: "schedule" }),
            error: tr("Couldn’t stop the half-launched patrol. Try again, or open the chat and remove it in Patrols & timers (More options → Patrol & schedule)."),
            conversationId,
          }));
          return false;
        }
        setCreated({ ...created.current, scheduleId: "", armed: undefined });
      }
      const chatUrl = conversationApiUrl(conversationId);
      const res = chatUrl ? await fetch(chatUrl, { method: "DELETE" }).catch(() => null) : null;
      if (!settled(res)) {
        setLaunch((cur) => ({
          ...(cur ?? { phase: "conversation" }),
          error: tr("Couldn’t remove the half-created patrol chat. Try again, or open it and delete it from Chat."),
          conversationId,
        }));
        return false;
      }
    }
    setCreated({ conversationId: "", scheduleId: "" });
    then?.();
    setLaunch(null);
    return true;
  };

  // While requests are in flight the dialog cannot be dismissed: closing it
  // would not stop the launch, only hide its outcome.
  // A launch or an AI draft in flight: closing would not stop either, only
  // hide its outcome (and a draft holds the one-per-user draft slot).
  const inFlight = drafting || (launch !== null && launch.phase !== "done" && !launch.error);
  const close = () => {
    if (inFlight || pendingRiskAction !== null) return;
    // Closing on a failed, half-created launch rolls it back first, exactly
    // as Back to the plan does — dismissal must not leave a chat (or an
    // armed patrol) behind.
    if (launch?.error && (created.current.conversationId || created.current.pendingCreate)) {
      // Close only once the rollback is confirmed; if it is not, the dialog
      // stays open on the error, which says what is left and how to retry.
      void backToPlan().then((ok) => {
        if (ok) onClose();
      });
      return;
    }
    onClose();
  };

  // Open the chat (on the error screen, also after a reload) hands the chat
  // to the person: the launch is settled, so neither Back, a close, nor the
  // recovery screen the next time the wizard opens can roll it back. It is
  // handed over as it is, with any patrol the launch armed still on, as a
  // chat opened from the Chat list would be. Its Patrol bar shows that
  // patrol and pauses it; the error copy already points there.
  const openPatrol = () => {
    if (rollingBackRef.current) return;
    const id = launch?.conversationId;
    if (id) setCreated({ conversationId: "", scheduleId: "" });
    onClose();
    if (id) navigate(`/chat?c=${encodeURIComponent(id)}`);
  };

  return (
    <DialogShell
      label={tr("Patrol Launchpad")}
      scrimLabel={tr("Close the Patrol Launchpad")}
      onDismiss={close}
      testId="patrol-launchpad"
      // On a phone it is a full-height sheet, like the Tools library.
      sheetOnPhone
      className="flex h-[100dvh] flex-col overflow-hidden sm:h-auto sm:max-h-[calc(100dvh-2rem)] sm:max-w-[46rem]"
    >
      <LaunchpadHeader headerRef={headerRef} stepIndex={stepIndex} launching={launch !== null} closable={!inFlight} onClose={close} />
      {launch ? (
        <LaunchProgress
          launch={launch}
          mode={state.mode}
          cadence={cadenceSentence}
          title={savedTitle}
          onOpen={openPatrol}
          onBack={() => void goBackToPlan()}
          busy={rollingBack}
        />
      ) : (
        <>
          <div ref={bodyRef} className="min-h-0 flex-1 overflow-y-auto px-5 pb-5 pt-4 sm:px-7" data-testid={`launchpad-step-${state.step}`}>
            {state.step === "why" ? <WhyStep readOnly={readOnly} /> : null}
            {state.step === "welcome" ? (
              <WelcomeStep
                connectors={connectors}
                connectorsFailed={loadError !== null}
                memories={memories}
                memoriesFailed={memoriesFailed}
                launchedBefore={launchedBefore()}
              />
            ) : null}
            {state.step === "tools" ? (
              <ToolsStep
                connectors={connectors}
                selected={selected}
                error={loadError}
                onToggle={(name) => {
                  const set = new Set(selected);
                  if (set.has(name)) set.delete(name);
                  else set.add(name);
                  patch({ selected: [...set] });
                }}
                onRefresh={() => void loadConnectors()}
              />
            ) : null}
            {state.step === "rules" ? (
              <RulesStep
                persona={state.persona}
                onPersona={(persona) => patch({ persona })}
                defaultPersona={defaultPersona}
                workspacePersonas={workspacePersonas}
                userPersonas={userPersonas}
                memories={memories}
                draft={ruleDraft}
                setDraft={setRuleDraft}
                busy={ruleBusy}
                setBusy={setRuleBusy}
                justAdded={rulesAdded}
                setJustAdded={setRulesAdded}
                onMemoriesChanged={() => void loadMemories()}
                onMemoryAdded={(mem) => {
                  setState((cur) => ({ ...cur, memoriesAdded: cur.memoriesAdded + 1 }));
                  // Into the roster now, not after the refresh: the AI draft
                  // must see it even if that refresh is slow or fails.
                  memoriesGen.current++;
                  setMemories((cur) => (cur ? withMemory(cur, mem) : cur));
                }}
              />
            ) : null}
            {state.step === "watch" ? (
              <WatchStep
                goals={state.goals}
                notes={state.notes}
                mode={state.mode}
                connectors={connectors === null ? null : connectors.filter((c) => selected.includes(c.name))}
                onGoals={(goals) => patch({ goals })}
                onNotes={(notes) => patch({ notes })}
                onMode={(mode) => {
                  if (mode === "autonomous" && state.mode !== "autonomous") {
                    setPendingRiskAction(() => () => patch({ mode: "autonomous" }));
                    return;
                  }
                  if (mode !== "autonomous") autonomousConfirmedRef.current = false;
                  patch({ mode });
                }}
              />
            ) : null}
            {state.step === "schedule" ? (
              <ScheduleStep
                cron={state.cron}
                timezone={state.timezone}
                onCron={(cron) => patch({ cron })}
                onTimezone={(timezone) => patch({ timezone })}
                custom={scheduleCustom}
                onCustom={setScheduleCustom}
                problem={scheduleProblem}
                refusal={
                  scheduleRefusal && scheduleRefusal.cron === state.cron && scheduleRefusal.timezone === state.timezone
                    ? scheduleRefusal.text
                    : undefined
                }
              />
            ) : null}
            {state.step === "launch" && scheduleProblem ? (
              // Rhythm lets no unusable schedule through, so this is progress
              // saved before these rules, or a verdict the clock has changed
              // since (the cadence check looks ahead from now).
              <p
                role="alert"
                className="mb-4 rounded-[var(--radius-md)] border border-[var(--color-danger-border)] px-3 py-2 text-[0.82rem] text-[var(--color-danger)] [overflow-wrap:anywhere]"
              >
                <span id={SCHEDULE_PROBLEM_ID}>{describePatrolScheduleProblem(scheduleProblem)}</span>{" "}
                <button
                  type="button"
                  className="text-[var(--color-link)] underline underline-offset-2"
                  onClick={() => patch({ step: "schedule" })}
                >
                  {tr("Change the rhythm")}
                </button>
              </p>
            ) : null}
            {state.step === "launch" ? (
              <LaunchStep
                title={title}
                prompt={prompt}
                summary={state.summary}
                persona={personaName(state.persona, defaultPersona, userPersonas)}
                tools={(connectors ?? []).filter((c) => selected.includes(c.name) && usable(c)).map(connectorLabel)}
                toolsUnknown={connectors === null ? (loadError !== null ? "failed" : "loading") : undefined}
                goals={state.goals}
                notes={state.notes}
                mode={state.mode}
                cadence={cadenceText}
                onEdit={(p) =>
                  patch(
                    p.title !== undefined
                      ? { title: p.title, titleEdited: true }
                      : { prompt: p.prompt ?? "", promptEdited: true, promptBasis: state.promptEdited ? state.promptBasis : template },
                  )
                }
                promptStale={promptStale}
                memoriesAdded={state.memoriesAdded}
                // Resets the instructions only: a name the person chose stays.
                onReset={() => patch({ promptEdited: false, prompt: "", promptBasis: "", summary: "" })}
                memoriesUnknown={memories === null}
                memoriesFailed={memoriesFailed}
                onRetryMemories={() => void loadMemories()}
                onRetryTools={() => void loadConnectors()}
                draftRequest={{
                  goals: PATROL_GOALS.filter((g) => state.goals.includes(g.id)).map((g) => `${g.title}: ${g.step}`),
                  notes: state.notes,
                  connectors: (connectors ?? [])
                    .filter((c) => selected.includes(c.name) && usable(c))
                    .map((c) => ({ name: connectorLabel(c), description: c.description ?? "" })),
                  // No memories: the server reads them itself, rendered as a
                  // patrol turn receives them (httpapi memoryContents).
                  cadence: cadenceText,
                  mode: state.mode,
                  persona: state.persona,
                }}
                drafting={drafting}
                setDrafting={setDrafting}
                onDrafted={(d) =>
                  patch({
                    title: d.title,
                    titleEdited: true,
                    prompt: d.prompt,
                    promptEdited: true,
                    promptBasis: template,
                    summary: d.summary,
                  })
                }
              />
            ) : null}
          </div>
          {/* max-[360px]: on the smallest phones the two buttons and their
              padding were wider than the screen, cutting the primary
              button's edge off. They get tighter padding and lose the
              decorative icon there; flex-wrap is the backstop for a longer
              translation. */}
          <div className="flex shrink-0 flex-wrap items-center justify-between gap-x-3 gap-y-2 border-t border-[var(--color-border)] bg-[var(--color-surface-2)] px-5 pb-[max(0.75rem,env(safe-area-inset-bottom))] pt-3 max-[360px]:gap-x-2 max-[360px]:px-3 max-[360px]:[&_button]:px-2.5 max-[360px]:[&_button_svg]:hidden sm:px-7 sm:pb-3 [&_button]:any-pointer-coarse:min-h-11">
            {stepIndex > 0 ? (
              <Button
                type="button"
                variant="secondary"
                onClick={() => go(-1)}
                // A draft in flight was asked for this plan; changing the plan
                // under it would let the stale reply land on the new one.
                disabled={drafting}
                data-testid="launchpad-back"
              >
                {tr("Back")}
              </Button>
            ) : (
              <Button type="button" variant="ghost" onClick={onClose}>
                {tr("Maybe later")}
              </Button>
            )}
            <span className="hidden text-xs text-[var(--color-text-muted)] sm:inline" data-testid="launchpad-step-counter">
        {rich("Step {0} of {1}", stepIndex + 1, STEPS.length)}
      </span>
            {readOnly ? (
              <Button type="button" variant="default" className="px-5" onClick={onClose} data-testid="launchpad-readonly-close">
                {tr("Got it")}
              </Button>
            ) : state.step === "launch" ? (
              <Button
                type="button"
                variant="default"
                className="px-5"
                onClick={() => void doLaunch()}
                disabled={drafting || !prompt.trim() || !state.cron.trim() || scheduleProblem !== null}
                aria-describedby={scheduleProblem ? SCHEDULE_PROBLEM_ID : undefined}
                title={drafting ? tr("Waiting for the assistant's draft") : undefined}
                data-testid="launchpad-launch"
              >
                <Icon name="zap" className="size-4" />
                {tr("Launch patrol")}
              </Button>
            ) : (
              <Button
                type="button"
                variant="default"
                className="px-5"
                onClick={() => go(1)}
                disabled={!canNext}
                aria-describedby={state.step === "schedule" && scheduleProblem ? SCHEDULE_PROBLEM_ID : undefined}
                data-testid="launchpad-next"
              >
                {state.step === "why" ? tr("Show me the plan") : state.step === "welcome" ? tr("Let’s go") : tr("Next\u0004step")}
                <Icon name="arrow-right" className="size-4" />
              </Button>
            )}
          </div>
        </>
      )}
      <AutonomousRiskModal
        open={pendingRiskAction !== null}
        onAccepted={() => {
          const nextAction = pendingRiskAction;
          setPendingRiskAction(null);
          autonomousConfirmedRef.current = true;
          invalidateMe();
          nextAction?.();
        }}
        onClose={() => setPendingRiskAction(null)}
      />
    </DialogShell>
  );
}

function launchedBefore(): boolean {
  return readPref(LAUNCHPAD_LAUNCHED_ITEM) === "1";
}

function personaName(ref: string, fallback: string, users: UserPersona[]): string {
  const name = ref || fallback;
  if (!name) return tr("Workspace default");
  const user = users.find((u) => u.ref === name);
  if (user) return user.display_name;
  return name.charAt(0).toUpperCase() + name.slice(1);
}

/* ── Chrome ─────────────────────────────────────────────────────────────── */

function LaunchpadHeader({
  headerRef,
  stepIndex,
  launching,
  closable,
  onClose,
}: {
  headerRef: React.RefObject<HTMLDivElement | null>;
  stepIndex: number;
  launching: boolean;
  closable: boolean;
  onClose: () => void;
}) {
  return (
    <div ref={headerRef} className="relative shrink-0 overflow-hidden border-b border-[var(--color-border)] px-5 pb-4 pt-[max(1.25rem,env(safe-area-inset-top))] sm:px-7 sm:pt-5">
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 bg-[radial-gradient(120%_140%_at_0%_0%,color-mix(in_srgb,var(--color-primary)_22%,transparent),transparent_60%),radial-gradient(90%_120%_at_100%_0%,color-mix(in_srgb,var(--color-accent)_18%,transparent),transparent_55%)]"
      />
      <div className="relative flex items-start justify-between gap-3">
        <div className="flex items-center gap-3">
          <span className="inline-flex size-10 shrink-0 items-center justify-center rounded-xl bg-[var(--color-primary-fill)] text-[var(--color-on-primary-fill)] shadow-[var(--shadow-md)]">
            <Icon name="sparkles" className="size-5" />
          </span>
          <div>
            <h2 className="text-lg font-semibold leading-tight text-[var(--color-text-primary)]">{tr("Patrol Launchpad")}</h2>
            <p className="hidden text-[0.82rem] text-[var(--color-text-secondary)] sm:block">
              {tr("Set up a new patrol step by step. Once launched, it lives in Chat.")}
            </p>
          </div>
        </div>
        <button
          type="button"
          aria-label={tr("Close the Patrol Launchpad")}
          onClick={onClose}
          disabled={!closable}
          title={closable ? undefined : tr("Launching — this takes a few seconds")}
          className="inline-flex size-8 any-pointer-coarse:size-11 shrink-0 items-center disabled:cursor-wait disabled:opacity-40 justify-center rounded-md text-[var(--color-text-muted)] transition hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
        >
          <Icon name="close" className="size-4" />
        </button>
      </div>
      {/* One column per step of STEPS. From sm up each step shows its name
          under its bar. An equal share of the bar is too narrow for some
          translated names ("Herramientas", "Monitoramento"), so a column is
          at least as wide as its name and the others share what is left, and
          the name is never cut off. The name keeps the room it takes in
          semibold, the weight of the current step, so the columns do not
          shift as the steps go by. */}
      <ol
        className="relative mt-4 grid gap-1.5"
        style={{ gridTemplateColumns: `repeat(${STEPS.length}, minmax(min-content, 1fr))` }}
        aria-label={tr("Launchpad steps")}
      >
        {STEPS.map((s, i) => {
          const done = launching || i < stepIndex;
          const current = !launching && i === stepIndex;
          return (
            <li key={s.id} className="min-w-0" aria-current={current ? "step" : undefined}>
              <div
                className={`h-1.5 rounded-full transition-colors duration-300 ${
                  done || current
                    ? "bg-[var(--color-primary-fill)]"
                    : "bg-[var(--color-border)]"
                } ${current ? "motion-safe:animate-pulse" : ""}`}
              />
              <span
                className={`mt-1.5 hidden items-center gap-1 text-[0.7rem] sm:flex ${
                  current ? "font-semibold text-[var(--color-text-primary)]" : "text-[var(--color-text-muted)]"
                }`}
              >
                <Icon name={done ? "check" : s.icon} className="size-3 shrink-0" />
                <span
                  data-label={s.label}
                  className="after:invisible after:block after:h-0 after:overflow-hidden after:font-semibold after:content-[attr(data-label)]"
                >
                  {s.label}
                </span>
              </span>
              <span className="sr-only sm:hidden">
                {s.label}
                {done ? tr(" (done)") : ""}
              </span>
            </li>
          );
        })}
      </ol>
    </div>
  );
}

// The step's heading is where the focus goes when the step comes on screen
// (VIEW_FOCUS): focusable by script only, so it is not a Tab stop.
function StepTitle({ kicker, title, children }: { kicker: string; title: string; children?: React.ReactNode }) {
  return (
    <div className="mb-4">
      <p className="text-[0.7rem] font-semibold uppercase tracking-[0.08em] text-[var(--color-link)]">{kicker}</p>
      <h3 tabIndex={-1} data-launchpad-focus="" className="mt-0.5 text-[1.15rem] font-semibold text-[var(--color-text-primary)] outline-none">
        {title}
      </h3>
      {children ? <div className="mt-1 text-[0.86rem] leading-relaxed text-[var(--color-text-secondary)]">{children}</div> : null}
    </div>
  );
}

const CARD =
  "rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface-2)]";

/* ── 0 · Why (the expanding mind) ───────────────────────────────────────── */

// The four rungs of the Expanding Brain meme: each pairs the real meme panel
// (MindArt) with a one-line quote of what you say to Fleet at that rung.
type MindRung = {
  title: string;
  quote: string;
  text: string;
};

const MIND_RUNGS: MindRung[] = [
  {
    title: tr("Chat with Fleet"),
    quote: tr("“What did we spend yesterday?”"),
    text: tr("You ask, it answers — then waits for you to ask again."),
  },
  {
    title: tr("Schedule reports"),
    quote: tr("“Email me pacing every Monday.”"),
    text: tr("Numbers arrive on time, but reading and deciding is still on you."),
  },
  {
    title: tr("Patrols that analyze and decide"),
    quote: tr("“Watch my deals. Tell me what’s broken and how to fix it.”"),
    text: tr("Checks your tools on a schedule and brings you findings, not spreadsheets."),
  },
  {
    title: tr("Let it act on your behalf"),
    quote: tr("“Fix the routine stuff while I sleep. Brief me over coffee.”"),
    text: tr("Routine fixes just happen — with every action logged for you."),
  },
];

function WhyStep({ readOnly }: { readOnly: boolean }) {
  return (
    <div>
      <StepTitle kicker={tr("Why patrol?")} title={tr("Where the real gains from AI come from")}>
        {tr("Most people stop at chat. Real leverage starts when Fleet watches your work — and fixes the routine stuff — on its own schedule.")}
      </StepTitle>
      <ol className="grid gap-2" aria-label={tr("The expanding mind of AI adoption")} data-testid="launchpad-mind">
        {MIND_RUNGS.map((r, i) => {
          const top = i === MIND_RUNGS.length - 1;
          return (
            <li
              key={r.title}
              className={`grid grid-cols-[4.5rem_1fr] items-center gap-3.5 overflow-hidden rounded-[var(--radius-lg)] border px-3 py-2 ${
                top
                  ? "border-[var(--color-primary)] bg-[radial-gradient(120%_160%_at_0%_50%,color-mix(in_srgb,var(--color-primary)_18%,transparent),transparent_70%)]"
                  : "border-[var(--color-border)] bg-[var(--color-surface-2)]"
              }`}
            >
              <span aria-hidden="true" className="flex justify-center">
                <MindArt level={(i + 1) as MindLevel} className="size-[4.5rem]" />
              </span>
              <span className="min-w-0">
                <span className="block text-[0.9rem] font-semibold text-[var(--color-text-primary)]">{r.title}</span>
                <q className="block text-[0.8rem] italic text-[var(--color-text-primary)] before:content-none after:content-none">
                  {r.quote}
                </q>
                <span className="block text-[0.76rem] text-[var(--color-text-secondary)]">{r.text}</span>
              </span>
            </li>
          );
        })}
      </ol>
      <div className={`${CARD} mt-3 px-3.5 py-2.5 text-[0.8rem] leading-relaxed text-[var(--color-text-secondary)]`}>
        <p className="flex flex-wrap items-center gap-1.5 text-[0.78rem]" data-testid="launchpad-trust-path">
          <span className="font-medium text-[var(--color-text-primary)]">{tr("Move up when you’re ready:")}</span>
          <span className="rounded-full border border-[var(--color-border)] px-2 py-0.5">{tr("Just report")}</span>
          <Icon name="arrow-right" className="size-3 text-[var(--color-text-muted)]" />
          <span className="rounded-full border border-[var(--color-primary)] px-2 py-0.5 text-[var(--color-text-primary)]">
            {tr("Suggest & ask")}
          </span>
          <Icon name="arrow-right" className="size-3 text-[var(--color-text-muted)]" />
          <span className="rounded-full border border-[var(--color-border)] px-2 py-0.5">{tr("⚡ Act for me")}</span>
          <Icon name="arrow-right" className="size-3 text-[var(--color-text-muted)]" />
          <span className="rounded-full border border-[var(--color-border)] px-2 py-0.5">{tr("Autonomous\u0004mode")}</span>
        </p>
        <p className="mt-1.5">
        {rich("Start with {0}. Once you trust its calls, flip on ⚡ Auto-approve in the Patrol bar any time. {1}", <strong className="text-[var(--color-text-primary)]">{tr("Suggest & ask")}</strong>, <a
            className="text-[var(--color-link)] underline underline-offset-2"
            href="/help/chat#in-chat-patrols-and-timers"
            target="_blank"
            rel="noopener"
          >
            {tr("How patrols work")}
          </a>)}
      </p>
      </div>
      {readOnly ? (
        <p
          role="status"
          className="mt-3 flex items-start gap-2 rounded-[var(--radius-md)] border border-[var(--color-warning-border)] px-3 py-2 text-[0.82rem] text-[var(--color-text-primary)]"
          data-testid="launchpad-readonly"
        >
          <Icon name="lock" className="mt-0.5 size-3.5 shrink-0 text-[var(--color-warning)]" />
          {tr("Your account is read-only, so you can’t save memories or start a patrol here. Ask an admin for member access, then come back to the Launchpad.")}
        </p>
      ) : null}
    </div>
  );
}

/* ── 1 · Welcome ────────────────────────────────────────────────────────── */

function WelcomeStep({
  connectors,
  connectorsFailed,
  memories,
  memoriesFailed,
  launchedBefore,
}: {
  connectors: LaunchpadConnector[] | null;
  connectorsFailed: boolean;
  memories: Memory[] | null;
  memoriesFailed: boolean;
  launchedBefore: boolean;
}) {
  const ready = connectors?.filter((c) => connectedTool(c)).length ?? null;
  // The steps still ahead, numbered and counted as the counter counts them
  // (planSteps): on "Step 2 of 7" the heading says "5 more steps" and the
  // list runs from 3 to 7. No time is promised: connecting a tool alone can
  // take longer than any figure we could put here.
  const flow = planSteps();
  return (
    <div>
      <StepTitle
        kicker={launchedBefore ? tr("Another patrol") : tr("Here’s the plan")}
        title={tCount(flow.length, "{0} more step", "{0} more steps")}
      >
        {rich("A {0} is a check the assistant runs on a schedule, using your connected tools. Each patrol has its own chat, and every run reports back there with what it found, what it recommends, and — if you let it — what it already fixed.", <strong className="text-[var(--color-text-primary)]">{tr("patrol")}</strong>)}
      </StepTitle>
      <ol className="grid gap-2">
        {flow.map((f) => (
          <li key={f.id} className={`${CARD} flex items-center gap-3 px-3.5 py-2.5`} data-testid="launchpad-plan-step" data-step={f.id}>
            <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg bg-[color-mix(in_srgb,var(--color-primary)_14%,transparent)] text-[var(--color-primary)]">
              <Icon name={f.icon} className="size-4" />
            </span>
            <div className="min-w-0">
              <p className="text-[0.88rem] font-medium text-[var(--color-text-primary)]">
                <span className="mr-1.5 text-[var(--color-text-muted)]">{f.number}.</span>
                {f.title}
              </p>
              <p className="text-[0.8rem] text-[var(--color-text-secondary)]">{f.text}</p>
            </div>
          </li>
        ))}
      </ol>
      <div className="mt-4 flex flex-wrap gap-2 text-[0.78rem]" data-testid="launchpad-readiness">
        <ReadyChip ok={(ready ?? 0) > 0} loading={ready === null && !connectorsFailed}>
          {ready === null
            ? connectorsFailed
              ? tr("Couldn’t check tools")
              : tr("Checking tools…")
            : tCount(ready, "{0} tool ready", "{0} tools ready")}
        </ReadyChip>
        <ReadyChip ok={(memories?.length ?? 0) > 0} loading={memories === null && !memoriesFailed}>
          {memories === null
            ? memoriesFailed
              ? tr("Couldn’t check memories")
              : tr("Checking memories…")
            : tCount(memories.length, "{0} memory saved", "{0} memories saved")}
        </ReadyChip>
      </div>
      <WhereItLives />
    </div>
  );
}

// WhereItLives answers the question the Launchpad otherwise invites: "where
// are my patrols?" Not here. This wizard only sets new ones up; each patrol is
// an ordinary chat that wakes on its schedule, so it lives in the Chat list,
// with the Patrol bar above the composer for Run now and Pause/Resume.
// (Removing a patrol is in Patrols & timers, not on the bar.)
//
// On Launch the text names the patrol, and a name (up to 80 characters) need
// not have a space to break at. The text is a min-w-0 box beside the icon, so
// the card's width sets where it wraps and the name breaks to fit, instead of
// the name setting the card's width.
function WhereItLives({ title }: { title?: string }) {
  const heading = <strong className="text-[var(--color-text-primary)]">{tr("Where does a patrol live?")}</strong>;
  const howItWorks = (
    <a
      className="text-[var(--color-link)] underline underline-offset-2"
      href="/help/chat#in-chat-patrols-and-timers"
      target="_blank"
      rel="noopener"
    >
      {tr("How patrols work")}
    </a>
  );
  return (
    <p
      className={`${CARD} mt-4 flex items-start gap-2.5 px-3.5 py-2.5 text-[0.8rem] leading-relaxed text-[var(--color-text-secondary)]`}
      data-testid="launchpad-where"
    >
      <Icon name="message" className="mt-0.5 size-4 shrink-0 text-[var(--color-primary)]" />
      <span className="min-w-0">
        {title
          ? rich("{0} In Chat. Each patrol is a chat that wakes up on its own schedule — after launch you’ll find it in your chat list as {1}, with the Patrol bar above the composer to run or pause it. This Launchpad only sets new patrols up. {2}", heading, <strong className="text-[var(--color-text-primary)]">{title}</strong>, howItWorks)
          : rich("{0} In Chat. Each patrol is a chat that wakes up on its own schedule — after launch you’ll find it in your chat list, with the Patrol bar above the composer to run or pause it. This Launchpad only sets new patrols up. {1}", heading, howItWorks)}
      </span>
    </p>
  );
}

function ReadyChip({ ok, loading, children }: { ok: boolean; loading: boolean; children: React.ReactNode }) {
  return (
    <span
      className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 ${
        ok
          ? "border-[color-mix(in_srgb,var(--color-success)_45%,var(--color-border))] text-[var(--color-text-primary)]"
          : "border-[var(--color-border)] text-[var(--color-text-secondary)]"
      }`}
    >
      <span
        aria-hidden="true"
        className={`size-1.5 rounded-full ${
          loading ? "bg-[var(--color-text-muted)]" : ok ? "bg-[var(--color-success)]" : "bg-[var(--color-warning)]"
        }`}
      />
      {children}
    </span>
  );
}

/* ── 2 · Tools ──────────────────────────────────────────────────────────── */

function ToolsStep({
  connectors,
  selected,
  error,
  onToggle,
  onRefresh,
}: {
  connectors: LaunchpadConnector[] | null;
  selected: string[];
  error: string | null;
  onToggle: (name: string) => void;
  onRefresh: () => void;
}) {
  const ready = (connectors ?? []).filter(usable);
  const setup = (connectors ?? []).filter((c) => c.status === "needs_setup");
  return (
    <div>
      <StepTitle kicker={tr("Your tools")} title={tr("Hook up your tools")}>
        {tr("A patrol can only look where it has access. Tick the tools this patrol should use — you can change them later from the chat’s Tools menu.")}
      </StepTitle>
      {error ? <p className="mb-3 text-[0.82rem] text-[var(--color-danger)]">{error}</p> : null}
      {connectors === null ? (
        error ? (
          // Never read: unknown, not "no tools are connected yet".
          <button type="button" className={btnClass({ sm: true })} onClick={onRefresh} data-testid="launchpad-tools-retry">
            <Icon name="refresh" className="size-3.5" />
            {tr("Try again")}
          </button>
        ) : (
          <p className="py-6 text-center text-[0.85rem] text-[var(--color-text-muted)]">{tr("Loading your tools…")}</p>
        )
      ) : (
        <>
          {ready.some(connectedTool) ? null : (
            <div className={`${CARD} mb-2 px-4 py-5 text-center text-[0.85rem] text-[var(--color-text-secondary)]`}>
              {tr("No tools are connected yet. Connect one below — the patrol can still use the assistant’s built-in tools meanwhile.")}
            </div>
          )}
          {ready.length === 0 ? null : (
            <ul className="grid gap-2 sm:grid-cols-2" aria-label={tr("Ready to use")}>
              {ready.map((c) => {
                const on = c.always_on || selected.includes(c.name);
                return (
                  <li key={c.name}>
                    <label
                      className={`flex h-full cursor-pointer items-start gap-3 rounded-[var(--radius-lg)] border px-3 py-2.5 transition ${
                        on
                          ? "border-[var(--color-primary)] bg-[color-mix(in_srgb,var(--color-primary)_8%,var(--color-surface-2))]"
                          : "border-[var(--color-border)] bg-[var(--color-surface-2)] hover:border-[var(--color-border-strong)]"
                      } ${c.always_on ? "cursor-default" : ""}`}
                    >
                      <input
                        type="checkbox"
                        className="mt-0.5 size-4 shrink-0 accent-[var(--color-primary)]"
                        checked={on}
                        disabled={c.always_on}
                        onChange={() => onToggle(c.name)}
                        data-testid={`launchpad-tool-${c.name}`}
                      />
                      <span className="min-w-0">
                        <span className="flex items-center gap-1.5 text-[0.88rem] font-medium text-[var(--color-text-primary)]">
                          <span className="truncate">{connectorLabel(c)}</span>
                          {c.always_on ? (
                            <span className="shrink-0 rounded-full bg-[var(--color-overlay-soft)] px-1.5 py-px text-[0.66rem] font-normal text-[var(--color-text-muted)]">
                              {tr("Always on")}
                            </span>
                          ) : null}
                        </span>
                        {c.description ? (
                          <span className="line-clamp-2 text-[0.78rem] text-[var(--color-text-secondary)]">{c.description}</span>
                        ) : null}
                      </span>
                    </label>
                  </li>
                );
              })}
            </ul>
          )}
          {setup.length > 0 ? (
            <div className="mt-4">
              <p className="mb-2 text-[0.78rem] font-semibold uppercase tracking-[0.06em] text-[var(--color-text-muted)]">
                {tr("Needs setup")}
              </p>
              <ul className="grid gap-1.5">
                {setup.map((c) => (
                  <li key={c.name} className={`${CARD} flex items-center justify-between gap-3 px-3 py-2`}>
                    <span className="min-w-0 truncate text-[0.85rem] text-[var(--color-text-secondary)]">{connectorLabel(c)}</span>
                    <a
                      href={`/settings/connections?connector=${encodeURIComponent(c.name)}`}
                      target="_blank"
                      rel="noopener"
                      className={btnClass({ sm: true, reveal: true })}
                    >
                      {tr("Set up")}
                      <Icon name="external-link" className="size-3" />
                    </a>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
          <div className="mt-4 flex flex-wrap items-center gap-2">
            <a href="/settings/connections" target="_blank" rel="noopener" className={btnClass({ sm: true, reveal: true })}>
              <Icon name="plus" className="size-3.5" />
              {tr("Connect another tool")}
              <Icon name="external-link" className="size-3" />
            </a>
            <button type="button" className={btnClass({ sm: true })} onClick={onRefresh}>
              <Icon name="refresh" className="size-3.5" />
              {tr("Refresh")}
            </button>
            <span className="text-[0.75rem] text-[var(--color-text-muted)]">{tr("Opens in a new tab; this list refreshes when you come back.")}</span>
          </div>
        </>
      )}
    </div>
  );
}

/* ── 3 · Ground rules ───────────────────────────────────────────────────── */

function RulesStep({
  persona,
  onPersona,
  defaultPersona,
  workspacePersonas,
  userPersonas,
  memories,
  draft,
  setDraft,
  busy,
  setBusy,
  justAdded,
  setJustAdded,
  onMemoriesChanged,
  onMemoryAdded,
}: {
  persona: string;
  onPersona: (p: string) => void;
  defaultPersona: string;
  workspacePersonas: string[];
  userPersonas: UserPersona[];
  memories: Memory[] | null;
  // Held by the Launchpad, so they outlast this step (see there).
  draft: string;
  setDraft: Dispatch<SetStateAction<string>>;
  busy: boolean;
  setBusy: (busy: boolean) => void;
  justAdded: string[];
  setJustAdded: Dispatch<SetStateAction<string[]>>;
  onMemoriesChanged: () => void;
  onMemoryAdded: (mem: Memory) => void;
}) {
  const [error, setError] = useState<string | null>(null);
  const others = workspacePersonas.filter((p) => p !== defaultPersona);

  const add = async (content: string) => {
    const text = content.trim();
    if (!text || busy) return;
    // Identical text is the same rule: never save it twice. This also makes a
    // retry after an unconfirmed save safe once the roster shows the first.
    const same = (m: Memory) => m.content.trim().toLowerCase() === text.toLowerCase();
    if ((memories ?? []).some(same)) {
      setDraft((cur) => (cur.trim() === text ? "" : cur));
      setError(tr("That one is already saved."));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const res = await fetch("/api/memories", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ content: text, kind: "constraint" }),
      }).catch(() => null);
      if (res && !res.ok) throw new Error(await stepErrorText(res, tr("Could not save that")));
      let savedId = res ? await res.json().then((d: { id?: string }) => d?.id ?? "").catch(() => "") : "";
      // No reply (or an unreadable one): the save may still have committed.
      // Look before inviting a retry, so it is never saved twice.
      if (!savedId) {
        savedId = await fetch("/api/memories", { cache: "no-store" })
          .then((r) => (r.ok ? (r.json() as Promise<{ memories?: Memory[] }>) : { memories: [] }))
          .then((d) => activeMemories(d.memories ?? []).find(same)?.id ?? "")
          .catch(() => "");
        if (!savedId) throw new Error(tr("Couldn’t confirm that was saved. Check your connection and try again."));
      }
      const mem = { id: savedId };
      // Pinned: a non-negotiable is never retired by the automatic
      // memory upkeep (it can still be edited or deleted in Settings).
      // Clear the box only if it still holds what was saved: the person may
      // already be typing (or have picked) their next rule.
      setDraft((cur) => (cur.trim() === text ? "" : cur));
      if (mem.id) {
        setJustAdded((cur) => [...cur, mem.id as string]);
        const pinRes = await fetch(`/api/memories/${encodeURIComponent(mem.id)}`, {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ pinned: true }),
        }).catch(() => null);
        // Into the roster as what the store now holds: pinned only once the
        // pin is confirmed, so its place in the order matches a turn's.
        onMemoryAdded({ id: mem.id, content: text, kind: "constraint", pinned: !!pinRes?.ok });
        // Saved but not pinned: say so, since an unpinned memory can be
        // retired by the automatic upkeep.
        if (!pinRes?.ok) {
          setError(tr("Saved, but it could not be pinned — pin it in Settings → Memories so it is never retired."));
        }
      }
      onMemoriesChanged();
    } catch (e) {
      setError(errorMessage(e, tr("Could not save that.")));
    } finally {
      setBusy(false);
    }
  };

  const existing = memories ?? [];
  const taken = new Set(existing.map((m) => m.content.trim().toLowerCase()));
  const suggestions = MEMORY_SUGGESTIONS.filter((s) => !taken.has(s.toLowerCase()));

  return (
    <div>
      <StepTitle kicker={tr("Ground rules")} title={tr("Set your ground rules")} />

      <section className={`${CARD} mb-4 px-4 py-3`} aria-labelledby="launchpad-persona-h">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h4 id="launchpad-persona-h" className="flex items-center gap-1.5 text-[0.9rem] font-semibold text-[var(--color-text-primary)]">
            <Icon name="persona" className="size-4 text-[var(--color-primary)]" />
            {tr("Who’s on watch")}
          </h4>
          <NativeSelect
            aria-label={tr("Persona for this patrol")}
            className="min-h-[2.2rem] w-auto py-1 text-[0.85rem]"
            value={persona}
            onChange={(e) => onPersona(e.target.value)}
            data-testid="launchpad-persona"
          >
            <NativeSelectOption value="">{defaultPersona ? tr("{0} (workspace default)", [cap(defaultPersona)]) : tr("Workspace default")}</NativeSelectOption>
            {others.map((p) => (
              <NativeSelectOption key={p} value={p}>
                {cap(p)}
              </NativeSelectOption>
            ))}
            {userPersonas.map((p) => (
              <NativeSelectOption key={p.ref} value={p.ref}>
                {p.display_name} {tr("(yours)")}
              </NativeSelectOption>
            ))}
          </NativeSelect>
        </div>
        <p className="mt-1.5 text-[0.8rem] leading-relaxed text-[var(--color-text-secondary)]">
        {rich("A persona shapes how the assistant thinks and writes. The workspace default is a great start; later you can build a {0} that decides the way you do in {1}.", <em>{tr("digital twin")}</em>, <a className="text-[var(--color-link)] underline underline-offset-2" href="/settings/personas" target="_blank" rel="noopener">
            {tr("Settings → Personas")}
          </a>)}
      </p>
      </section>

      <section aria-labelledby="launchpad-memories-h">
        <h4 id="launchpad-memories-h" className="flex items-center gap-1.5 text-[0.9rem] font-semibold text-[var(--color-text-primary)]">
          <Icon name="brain" className="size-4 text-[var(--color-primary)]" />
          {tr("Your non-negotiables")}
        </h4>
        <p className="mt-1 text-[0.8rem] leading-relaxed text-[var(--color-text-secondary)]">
        {rich("Saved as pinned memories: the assistant reads them in {0:every} chat, patrols included. Tap a suggestion or write your own.", (words) => <strong>{words}</strong>)}
      </p>
        <div className="mt-3 flex flex-wrap gap-1.5">
          {suggestions.map((s) => (
            <button
              key={s}
              type="button"
              onClick={() => setDraft(s)}
              className="rounded-full border border-dashed border-[var(--color-border-strong)] px-2.5 py-1 text-left text-[0.76rem] text-[var(--color-text-secondary)] transition hover:border-[var(--color-primary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            >
              + {s}
            </button>
          ))}
        </div>
        <form
          className="mt-3 flex gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            void add(draft);
          }}
        >
          <Input
            className={SETTINGS_INPUT}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            placeholder={tr("e.g. Never pause a campaign without asking me")}
            aria-label={tr("New non-negotiable")}
            maxLength={500}
            data-testid="launchpad-memory-input"
          />
          {/* aria-disabled, not disabled: a disabled button drops the focus
              it holds, and Save is pressed (busy) and then emptied (saved).
              add() ignores a press while there is nothing to save. */}
          <Button
            type="submit"
            variant="default"
            className="shrink-0"
            aria-disabled={busy || !draft.trim() || undefined}
            data-testid="launchpad-memory-add"
          >
            {busy ? tr("Saving…") : tr("Save")}
          </Button>
        </form>
        {error ? <p className="mt-2 text-[0.8rem] text-[var(--color-danger)]">{error}</p> : null}
        {existing.length > 0 ? (
          <ul className="mt-3 grid gap-1.5" aria-label={tr("Saved memories")} data-testid="launchpad-memories">
            {existing.slice(0, 8).map((m) => (
              <li key={m.id} className="flex items-start gap-2 text-[0.82rem] text-[var(--color-text-secondary)]">
                <Icon
                  name="check"
                  className={`mt-0.5 size-3.5 shrink-0 ${justAdded.includes(m.id) ? "text-[var(--color-success)]" : "text-[var(--color-text-muted)]"}`}
                />
                <span className="min-w-0">{m.content}</span>
              </li>
            ))}
            {existing.length > 8 ? (
              <li className="text-[0.78rem] text-[var(--color-text-muted)]">
        {rich("…and {0} more in {1}", existing.length - 8, <a className="text-[var(--color-link)] underline underline-offset-2" href="/settings/memories" target="_blank" rel="noopener">
                  {tr("Settings → Memories")}
                </a>)}
      </li>
            ) : null}
          </ul>
        ) : null}
      </section>
    </div>
  );
}

function cap(s: string): string {
  return s ? s.charAt(0).toUpperCase() + s.slice(1) : s;
}

/* ── 4 · Watch list ─────────────────────────────────────────────────────── */

function WatchStep({
  goals,
  notes,
  mode,
  connectors,
  onGoals,
  onNotes,
  onMode,
}: {
  goals: string[];
  notes: string;
  mode: PatrolMode;
  // null: the catalog has not been read (yet, or it failed), so no card can
  // say which tool it uses or that it needs one.
  connectors: LaunchpadConnector[] | null;
  onGoals: (g: string[]) => void;
  onNotes: (n: string) => void;
  onMode: (m: PatrolMode) => void;
}) {
  const toggle = (id: string) => onGoals(goals.includes(id) ? goals.filter((g) => g !== id) : [...goals, id]);
  return (
    <div>
      <StepTitle kicker={tr("Watch list")} title={tr("What should it keep an eye on?")}>
        {tr("Pick everything you check by hand today. Tools that fit each check are shown — pick it anyway if none do, and the patrol will tell you what it needs.")}
      </StepTitle>
      <ul className="grid gap-2 sm:grid-cols-2" aria-label={tr("Things to watch")}>
        {PATROL_GOALS.map((g) => {
          const on = goals.includes(g.id);
          const using = connectors ? matchingConnectors(g, connectors) : [];
          return (
            <li key={g.id}>
              <button
                type="button"
                aria-pressed={on}
                onClick={() => toggle(g.id)}
                data-testid={`launchpad-goal-${g.id}`}
                className={`flex h-full w-full items-start gap-3 rounded-[var(--radius-lg)] border px-3 py-2.5 text-left transition focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] ${
                  on
                    ? "border-[var(--color-primary)] bg-[color-mix(in_srgb,var(--color-primary)_9%,var(--color-surface-2))]"
                    : "border-[var(--color-border)] bg-[var(--color-surface-2)] hover:border-[var(--color-border-strong)]"
                }`}
              >
                <span
                  className={`inline-flex size-8 shrink-0 items-center justify-center rounded-lg transition ${
                    on
                      ? "bg-[var(--color-primary-fill)] text-[var(--color-on-primary-fill)]"
                      : "bg-[color-mix(in_srgb,var(--color-primary)_12%,transparent)] text-[var(--color-primary)]"
                  }`}
                >
                  <Icon name={on ? "check" : g.icon} className="size-4" />
                </span>
                <span className="min-w-0">
                  <span className="block text-[0.88rem] font-medium text-[var(--color-text-primary)]">{g.title}</span>
                  <span className="block text-[0.78rem] text-[var(--color-text-secondary)]">{g.blurb}</span>
                  {connectors ? (
                    <span className="mt-1 block text-[0.72rem] text-[var(--color-text-secondary)]">
                      {using.length > 0 ? tr("Uses {0}", [using.map(connectorLabel).slice(0, 3).join(", ")]) : tr("Needs {0}", [g.needs])}
                    </span>
                  ) : null}
                </span>
              </button>
            </li>
          );
        })}
      </ul>
      <label className="mt-4 block">
        <span className="text-[0.85rem] font-medium text-[var(--color-text-primary)]">{tr("Anything else?")}</span>
        <Textarea
          className={`${SETTINGS_INPUT} mt-1.5 min-h-[4.5rem] resize-y`}
          value={notes}
          onChange={(e) => onNotes(e.target.value)}
          placeholder={tr("e.g. Pay extra attention to the Acme CTV deals, and tell me if any client email has gone unanswered for a day.")}
          maxLength={2000}
          data-testid="launchpad-notes"
        />
      </label>
      <fieldset className="mt-4">
        <legend className="text-[0.85rem] font-medium text-[var(--color-text-primary)]">{tr("How hands-on should it be?")}</legend>
        <div className="mt-2 grid gap-2 sm:grid-cols-2">
          {MODE_OPTIONS.map((m) => (
            <label
              key={m.id}
              className={`flex cursor-pointer flex-col gap-0.5 rounded-[var(--radius-lg)] border px-3 py-2.5 transition ${
                mode === m.id
                  ? "border-[var(--color-primary)] bg-[color-mix(in_srgb,var(--color-primary)_9%,var(--color-surface-2))]"
                  : "border-[var(--color-border)] bg-[var(--color-surface-2)] hover:border-[var(--color-border-strong)]"
              }`}
            >
              <span className="flex items-center gap-2 text-[0.86rem] font-medium text-[var(--color-text-primary)]">
                <input
                  type="radio"
                  name="launchpad-mode"
                  value={m.id}
                  checked={mode === m.id}
                  onChange={() => onMode(m.id)}
                  className="accent-[var(--color-primary)]"
                  data-testid={`launchpad-mode-${m.id}`}
                />
                {m.title}
              </span>
              <span className="text-[0.76rem] text-[var(--color-text-secondary)]">{m.blurb}</span>
            </label>
          ))}
        </div>
        <p className="mt-2 flex items-start gap-1.5 text-[0.78rem] leading-relaxed text-[var(--color-text-secondary)]" data-testid="launchpad-mode-nudge">
          <Icon name="info" className="mt-0.5 size-3.5 shrink-0 text-[var(--color-text-muted)]" />
          {mode === "autonomous"
            ? tr("Full autonomy is on. Every action is logged with a receipt card, and you can step back to Manual or Auto-approve any time from the chat composer or Patrol bar.")
            : mode === "act"
              ? tr("Bold — and you can always step back: turn ⚡ Auto-approve off in the Patrol bar and it goes back to asking first.")
              : tr("Most people start here and graduate: once its recommendations keep being right, turn on ⚡ Auto-approve in the Patrol bar and let it act.")}
        </p>
      </fieldset>
    </div>
  );
}

/* ── 5 · Schedule ───────────────────────────────────────────────────────── */

// The line naming what is wrong with the schedule, which a blocked Next or
// Launch points its aria-describedby at.
const SCHEDULE_PROBLEM_ID = "launchpad-schedule-problem";

function ScheduleStep({
  cron,
  timezone,
  onCron,
  onTimezone,
  problem,
  refusal,
  custom: customChosen,
  onCustom,
}: {
  cron: string;
  timezone: string;
  onCron: (c: string) => void;
  onTimezone: (t: string) => void;
  problem: PatrolScheduleProblem | null;
  /** Why the server refused this schedule at the last launch, if it did. */
  refusal?: string;
  /** Whether the custom builder was chosen (null: not yet), kept by the
   *  Launchpad across Next and Back. */
  custom: boolean | null;
  onCustom: (custom: boolean) => void;
}) {
  // Not chosen yet: the step opens the builder for a schedule that is none
  // of the presets, as it finds it when it first shows, and keeps that while
  // the schedule is edited (it may pass through a preset on the way).
  const [atFirstShow] = useState(() => !CADENCE_PRESETS.some((p) => p.cron === cron.trim()));
  const custom = customChosen ?? atFirstShow;
  useEffect(() => {
    if (customChosen === null) onCustom(atFirstShow);
  }, [customChosen, atFirstShow, onCustom]);
  const setCustom = (next: boolean | ((cur: boolean) => boolean)) =>
    onCustom(typeof next === "function" ? next(custom) : next);
  const checked = custom ? -1 : CADENCE_PRESETS.findIndex((p) => p.cron === cron.trim());
  // "Change time zone" swaps the line it sits in for the full picker, which
  // would leave the focus nowhere: it goes to the picker's time zone field,
  // the thing the person asked to change. Not to a text field when pressed
  // by touch: that would open the on-screen keyboard unasked (the step's
  // heading takes the focus then).
  const pickerRef = useRef<HTMLDivElement | null>(null);
  const zoneFocusPending = useRef(false);
  useLayoutEffect(() => {
    if (!custom || !zoneFocusPending.current) return;
    zoneFocusPending.current = false;
    const zone = pickerRef.current?.querySelector<HTMLElement>(
      '[data-testid="launchpad-schedule-timezone"], [data-testid="launchpad-schedule-timezone-custom"]',
    );
    if (zone?.matches("input") && openedByTouch()) return;
    zone?.focus();
  }, [custom]);
  return (
    <div>
      <StepTitle kicker={tr("Rhythm")} title={tr("How often should it patrol?")}>
        {tr("The first check runs the moment you launch. After that it wakes on this rhythm and reports back in the same chat.")}
      </StepTitle>
      {refusal ? (
        // The step opens on this refusal rather than its heading (VIEW_FOCUS
        // "first"), so it is read in full, not cut off by the heading.
        <p
          role="alert"
          tabIndex={-1}
          data-launchpad-focus="first"
          data-testid="launchpad-schedule-refusal"
          className="mb-3 rounded-[var(--radius-md)] outline-none border border-[var(--color-danger-border)] px-3 py-2 text-[0.82rem] text-[var(--color-danger)] [overflow-wrap:anywhere]"
        >
          {refusal}
        </p>
      ) : null}
      <div className="grid gap-2 sm:grid-cols-3" role="radiogroup" aria-label={tr("Patrol rhythm")}>
        {CADENCE_PRESETS.map((p, i) => {
          const on = !custom && cron.trim() === p.cron;
          return (
            <button
              key={p.id}
              type="button"
              role="radio"
              aria-checked={on}
              tabIndex={radioTabIndex(i, checked)}
              onKeyDown={onRadioGroupKeyDown}
              onClick={() => {
                setCustom(false);
                onCron(p.cron);
              }}
              data-testid={`launchpad-cadence-${p.id}`}
              className={`rounded-[var(--radius-lg)] border px-3 py-2.5 text-left transition focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] ${
                on
                  ? "border-[var(--color-primary)] bg-[color-mix(in_srgb,var(--color-primary)_9%,var(--color-surface-2))]"
                  : "border-[var(--color-border)] bg-[var(--color-surface-2)] hover:border-[var(--color-border-strong)]"
              }`}
            >
              <span className="block text-[0.86rem] font-medium text-[var(--color-text-primary)]">{p.label}</span>
              <span className="block text-[0.75rem] text-[var(--color-text-secondary)]">{p.hint}</span>
            </button>
          );
        })}
      </div>
      <div className="mt-3">
        <button
          type="button"
          aria-expanded={custom}
          onClick={() => {
            // Leaving custom mode must leave a preset selected: otherwise no
            // card is ticked yet the custom schedule would still launch.
            if (custom && !CADENCE_PRESETS.some((p) => p.cron === cron.trim())) onCron(CADENCE_PRESETS[0].cron);
            setCustom((c) => !c);
          }}
          className={btnClass({ sm: true, reveal: true })}
          data-testid="launchpad-cadence-custom"
        >
          <Icon name="calendar" className="size-3.5" />
          {custom ? tr("Use a preset") : tr("Custom schedule")}
        </button>
      </div>
      <div ref={pickerRef} className={`${CARD} mt-3 px-4 py-3`}>
        {custom ? (
          <PatrolSchedulePicker
            cron={cron}
            timezone={timezone}
            onChangeCron={onCron}
            onChangeTimezone={onTimezone}
            testIdPrefix="launchpad-schedule"
            problemId={SCHEDULE_PROBLEM_ID}
            problem={problem}
          />
        ) : (
          <p className="text-[0.82rem] text-[var(--color-text-secondary)] [overflow-wrap:anywhere]">
            <Icon name="clock" className="mr-1.5 inline size-3.5 align-[-2px] text-[var(--color-primary)]" />
            {describeCronExpression(cron) || cron} · {timezone || "UTC"}
            <button
              type="button"
              className="ml-2 text-[var(--color-link)] underline underline-offset-2"
              onClick={() => {
                zoneFocusPending.current = true;
                setCustom(true);
              }}
            >
              {tr("Change time zone")}
            </button>
            {/* A preset is always a valid schedule; a custom zone kept from
                before is not always a valid zone. */}
            {problem ? (
              <span id={SCHEDULE_PROBLEM_ID} className="mt-1 block text-[var(--color-danger)]">
                {describePatrolScheduleProblem(problem)}
              </span>
            ) : null}
          </p>
        )}
      </div>
    </div>
  );
}

/* ── 6 · Review & launch ────────────────────────────────────────────────── */

type DraftRequest = {
  goals: string[];
  notes: string;
  connectors: { name: string; description: string }[];
  cadence: string;
  mode: PatrolMode;
  persona: string;
};

function LaunchStep({
  title,
  prompt,
  summary,
  persona,
  tools,
  toolsUnknown,
  goals,
  notes,
  mode,
  cadence,
  onEdit,
  onReset,
  promptStale,
  memoriesAdded,
  memoriesUnknown,
  memoriesFailed,
  onRetryMemories,
  onRetryTools,
  draftRequest,
  onDrafted,
  drafting,
  setDrafting,
}: {
  title: string;
  prompt: string;
  summary: string;
  persona: string;
  tools: string[];
  // The catalog has not been read (yet, or it failed): the patrol gets the
  // server's default tools, which the summary must not call "built-in only",
  // and the AI draft waits, because it is told which tools the patrol has.
  toolsUnknown?: "loading" | "failed";
  goals: string[];
  notes: string;
  mode: PatrolMode;
  cadence: string;
  onEdit: (p: { title?: string; prompt?: string }) => void;
  onReset: () => void;
  promptStale: boolean;
  memoriesAdded: number;
  // The memory roster is not loaded (yet, or it failed): the AI draft waits,
  // because it is told the memories so it does not contradict them.
  memoriesUnknown: boolean;
  memoriesFailed: boolean;
  onRetryMemories: () => void;
  onRetryTools: () => void;
  draftRequest: DraftRequest;
  onDrafted: (d: { title: string; prompt: string; summary: string }) => void;
  // Owned by the parent so Launch waits for a draft in flight.
  drafting: boolean;
  setDrafting: (v: boolean) => void;
}) {
  const [draftError, setDraftError] = useState<string | null>(null);
  const draftRef = useRef<HTMLButtonElement | null>(null);
  const promptRef = useRef<HTMLTextAreaElement | null>(null);
  // Try again under a failed memories or tools load: once they load, its
  // notice goes, and the focus goes on to Draft it with AI, which they were
  // holding up.
  const memoriesPaused = memoriesFailed && memoriesUnknown;
  const toolsPaused = toolsUnknown === "failed";
  const draftPaused = memoriesPaused || toolsPaused;
  const draftWaits = memoriesUnknown || toolsUnknown !== undefined;
  const retriedLoad = useRef(false);
  useLayoutEffect(() => {
    if (draftPaused || !retriedLoad.current) return;
    retriedLoad.current = false;
    const active = document.activeElement;
    if (!active || active === document.body) draftRef.current?.focus();
  }, [draftPaused]);
  const launchLabel = <strong className="text-[var(--color-text-primary)]">{tr("Launch patrol")}</strong>;
  const watching = PATROL_GOALS.filter((g) => goals.includes(g.id)).map((g) => g.title);
  if (notes.trim()) watching.push(tr("Your extra notes"));

  const draftWithAI = async () => {
    if (drafting || draftWaits) return;
    setDrafting(true);
    setDraftError(null);
    try {
      const res = await fetch("/api/patrol-draft", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(draftRequest),
      }).catch(() => null);
      // No answer at all: the browser's own words ("Failed to fetch") are
      // English and say nothing to the person.
      if (!res) throw new Error(tr("Couldn’t ask the assistant for a draft. Check your connection and try again."));
      if (!res.ok) throw new Error(await draftRefusal(res));
      // A reply that is not JSON would show the browser's parse error.
      const d = (await res.json().catch(() => null)) as { title?: string; prompt?: string; summary?: string } | null;
      if (!d) throw new Error(tr("The assistant could not draft this patrol."));
      if (!d.prompt?.trim()) throw new Error(tr("The assistant returned an empty draft."));
      onDrafted({ title: d.title?.trim() || title, prompt: d.prompt.trim(), summary: d.summary?.trim() ?? "" });
    } catch (e) {
      setDraftError(
        tr("{0} Your template draft is still here — it works as-is.", [asSentence(errorMessage(e, tr("The assistant could not draft this patrol.")))]),
      );
    } finally {
      setDrafting(false);
    }
  };

  const rows: { icon: string; label: string; value: string }[] = [
    { icon: "persona", label: tr("On watch"), value: persona },
    {
      icon: "plug",
      label: tr("Tools"),
      value:
        toolsUnknown === "failed"
          ? tr("Couldn’t check your tools")
          : toolsUnknown === "loading"
            ? tr("Checking tools…")
            : tools.length
              ? tools.join(", ")
              : tr("Built-in tools only"),
    },
    { icon: "target", label: tr("Watching"), value: watching.join(" · ") || "—" },
    { icon: "clock", label: tr("Rhythm"), value: cadence },
    { icon: "shield", label: tr("Hands-on"), value: MODE_OPTIONS.find((m) => m.id === mode)?.title ?? mode },
  ];

  return (
    <div>
      <StepTitle kicker={tr("Final check")} title={tr("Ready for launch")}>
        {memoriesAdded === 0
          ? rich("Check the plan, polish the instructions if you like, then launch. The patrol and its chat are only created when you press {0}.", launchLabel)
          : richCount(
            memoriesAdded,
            "Check the plan, polish the instructions if you like, then launch. The patrol and its chat are only created when you press {0} — the non-negotiable you saved on Ground rules is already in your memories.",
            "Check the plan, polish the instructions if you like, then launch. The patrol and its chat are only created when you press {0} — the {1} non-negotiables you saved on Ground rules are already in your memories.",
            launchLabel,
            memoriesAdded,
          )}
      </StepTitle>
      <WhereItLives title={title.trim() || tr("My patrol")} />
      <div className="h-3" aria-hidden="true" />
      {/* One label column for every row (subgrid): 5.5rem, or as wide as the
          longest word of a label if that is wider, so a translated label
          ("Herramientas") is never broken inside the word, and the values
          still line up. */}
      <dl
        className={`${CARD} grid grid-cols-[1.25rem_minmax(5.5rem,min-content)_minmax(0,1fr)] gap-2 px-4 py-3`}
        data-testid="launchpad-summary"
      >
        {rows.map((r) => (
          <div key={r.label} className="col-span-full grid grid-cols-subgrid items-start text-[0.83rem]">
            <Icon name={r.icon} className="mt-0.5 size-3.5 text-[var(--color-primary)]" />
            <dt className="text-[var(--color-text-muted)]">{r.label}</dt>
            <dd className="min-w-0 text-[var(--color-text-primary)]">{r.value}</dd>
          </div>
        ))}
      </dl>

      <div className="mt-4 flex flex-wrap items-center justify-between gap-2">
        <label htmlFor="launchpad-title" className="text-[0.85rem] font-medium text-[var(--color-text-primary)]">
          {tr("Patrol name")}
        </label>
      </div>
      <Input
        id="launchpad-title"
        className={`${SETTINGS_INPUT} mt-1.5`}
        value={title}
        maxLength={80}
        onChange={(e) => onEdit({ title: e.target.value })}
        // Read-only while the assistant drafts: its reply replaces both
        // fields, and an edit made meanwhile would be silently lost.
        readOnly={drafting}
        aria-busy={drafting}
        data-testid="launchpad-title"
      />

      <div className="mt-4 flex flex-wrap items-center justify-between gap-2">
        <label htmlFor="launchpad-prompt" className="text-[0.85rem] font-medium text-[var(--color-text-primary)]">
          {tr("What it does each run")}
        </label>
        <div className="flex items-center gap-1.5">
          <Button type="button" variant="ghost" size="sm" onClick={onReset} disabled={drafting}>
            {tr("Reset to template")}
          </Button>
          {/* aria-disabled, not disabled: pressed, it is busy drafting, and a
              disabled button would drop the focus it holds. No hover look
              while it is (not-aria-disabled:hover, the aria twin of the
              app's enabled:hover); still hoverable for its title. */}
          <button
            ref={draftRef}
            type="button"
            onClick={() => void draftWithAI()}
            aria-disabled={drafting || draftWaits || undefined}
            title={
              memoriesUnknown
                ? tr("Waiting for your memories, so the draft cannot contradict them")
                : toolsUnknown
                  ? tr("Waiting for your tools, so the draft uses the ones this patrol has")
                  : undefined
            }
            data-testid="launchpad-draft-ai"
            className="inline-flex items-center gap-1.5 rounded-[var(--radius-md)] border border-[color-mix(in_srgb,var(--color-primary)_55%,var(--color-border))] bg-[color-mix(in_srgb,var(--color-primary)_12%,var(--color-surface-1))] px-3 py-[0.3rem] text-[0.78rem] font-medium text-[var(--color-text-primary)] transition not-aria-disabled:hover:border-[var(--color-primary)] not-aria-disabled:hover:bg-[color-mix(in_srgb,var(--color-primary)_20%,var(--color-surface-1))] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] aria-disabled:cursor-wait aria-disabled:opacity-70"
          >
            <Icon name="sparkles" className={`size-3.5 text-[var(--color-primary)] ${drafting ? "motion-safe:animate-spin" : ""}`} />
            {drafting ? tr("Drafting…") : tr("Draft it with AI")}
          </button>
        </div>
      </div>
      {summary ? (
        <p className="mt-2 flex items-start gap-1.5 rounded-[var(--radius-md)] bg-[color-mix(in_srgb,var(--color-primary)_8%,transparent)] px-3 py-2 text-[0.8rem] text-[var(--color-text-primary)]" data-testid="launchpad-ai-summary">
          <Icon name="sparkles" className="mt-0.5 size-3.5 shrink-0 text-[var(--color-primary)]" />
          <span className="min-w-0">{summary}</span>
        </p>
      ) : null}
      {memoriesPaused ? (
        <p className="mt-2 text-[0.78rem] text-[var(--color-text-secondary)]" data-testid="launchpad-memories-failed">
          {rich("Couldn’t load your memories, so {0} is paused (it must not contradict them).", <strong>{tr("Draft it with AI")}</strong>)}{" "}
          <button
            type="button"
            className="text-[var(--color-link)] underline underline-offset-2"
            onClick={() => {
              retriedLoad.current = true;
              onRetryMemories();
            }}
          >
            {tr("Try again")}
          </button>
        </p>
      ) : null}
      {toolsPaused ? (
        <p className="mt-2 text-[0.78rem] text-[var(--color-text-secondary)]" data-testid="launchpad-draft-tools-failed">
          {rich("Couldn’t check your tools, so {0} is paused (it must know which tools this patrol can use).", <strong>{tr("Draft it with AI")}</strong>)}{" "}
          <button
            type="button"
            className="text-[var(--color-link)] underline underline-offset-2"
            onClick={() => {
              retriedLoad.current = true;
              onRetryTools();
            }}
          >
            {tr("Try again")}
          </button>
        </p>
      ) : null}
      {promptStale ? (
        <p
          role="status"
          className="mt-2 flex flex-wrap items-center gap-2 rounded-[var(--radius-md)] border border-[var(--color-warning-border)] px-3 py-2 text-[0.8rem] text-[var(--color-text-primary)]"
          data-testid="launchpad-prompt-stale"
        >
          <Icon name="alert-triangle" className="size-3.5 shrink-0 text-[var(--color-warning)]" />
          {tr("You changed the plan after these instructions were written — they may not match it any more.")}
          <button
            type="button"
            className="text-[var(--color-link)] underline underline-offset-2"
            onClick={() => {
              // This notice goes once the instructions are rewritten; the
              // focus goes to them first, rather than with it. Not by touch:
              // that would open the on-screen keyboard unasked.
              if (!openedByTouch()) promptRef.current?.focus();
              onReset();
            }}
          >
            {tr("Rewrite from the plan")}
          </button>
        </p>
      ) : null}
      {draftError ? (
        <p role="alert" className="mt-2 text-[0.8rem] text-[var(--color-danger)]">
          {draftError}
        </p>
      ) : null}
      <Textarea
        ref={promptRef}
        id="launchpad-prompt"
        className={`${SETTINGS_INPUT} mt-1.5 min-h-[13rem] resize-y font-[family-name:var(--font-code-ui)] text-[0.8rem] leading-relaxed ${drafting ? "opacity-60" : ""}`}
        value={prompt}
        onChange={(e) => onEdit({ prompt: e.target.value })}
        readOnly={drafting}
        aria-busy={drafting}
        data-testid="launchpad-prompt"
      />
      <p className="mt-1.5 text-[0.75rem] text-[var(--color-text-muted)]">
        {tr("This is the message the assistant receives every time the patrol wakes. To change it later, just ask in the patrol’s chat.")}
      </p>
    </div>
  );
}

/* ── Launch progress & success ──────────────────────────────────────────── */

function LaunchProgress({
  launch,
  mode,
  cadence,
  title,
  onOpen,
  onBack,
  busy,
}: {
  launch: LaunchState;
  mode: PatrolMode;
  cadence: string;
  title: string;
  onOpen: () => void;
  onBack: () => void;
  // A rollback is running: Back and Open the chat wait for it.
  busy: boolean;
}) {
  const done = launch.phase === "done";
  const at = done ? LAUNCH_PHASES.length : LAUNCH_PHASES.findIndex((p) => p.id === launch.phase);
  const openRef = useRef<HTMLButtonElement | null>(null);
  useEffect(() => {
    if (done) openRef.current?.focus();
  }, [done]);
  const name = <strong className="text-[var(--color-text-primary)]">{title}</strong>;
  // A centred column sizes each block to its text, and a word with no space
  // in it (the patrol's name, a server's reason) counts whole: one wider than
  // the dialog made its block wider too, cut off on both sides. So each block
  // of text is at most as wide as the column (max-w-full, w-full), the long
  // word breaks to fit, and buttons that do not fit side by side wrap.
  return (
    // Until the patrol is live, the screen itself takes the focus: what was
    // focused before (Launch patrol, the step) is gone, and its buttons only
    // appear on an error, which announces itself (role="alert"). Once it is
    // live, Watch it work does.
    <div
      className="flex min-h-[22rem] flex-1 flex-col items-center justify-center gap-5 px-6 py-8 text-center outline-none"
      data-testid="launchpad-launching"
      aria-live="polite"
      tabIndex={-1}
      data-launchpad-focus={done ? undefined : ""}
    >
      {done ? (
        <>
          <div className="relative">
            <span aria-hidden="true" className="absolute inset-0 rounded-full bg-[color-mix(in_srgb,var(--color-success)_35%,transparent)] motion-safe:animate-ping" />
            <span className="relative inline-flex size-16 items-center justify-center rounded-full bg-[var(--color-success)] text-[var(--color-bg)] shadow-[var(--shadow-md)]">
              <Icon name="check" className="size-8" />
            </span>
          </div>
          <div className="max-w-full">
            <h3 className="text-xl font-semibold text-[var(--color-text-primary)]" data-testid="launchpad-done">
              {tr("Your patrol is live")}
            </h3>
            <p className="mx-auto mt-1.5 max-w-md text-[0.88rem] leading-relaxed text-[var(--color-text-secondary)]">
        {rich("{0} After that it reports back {1}. You’ll find it in your Chat list: pause it from the Patrol bar above the composer, remove it in Patrols & timers (More options → Patrol & schedule), or ask in the chat to change it.", launch.firstRun === "running" ? (
                rich("{0} is running its first check right now.", name)
              ) : launch.firstRun === "unknown" ? (
                <span data-testid="launchpad-first-run-unknown">
                  {rich("{0} is armed. We couldn’t confirm its first check started — open the chat to see whether it is running before you press {1}.", name, <strong>{tr("Run now")}</strong>)}
                </span>
              ) : (
                <span data-testid="launchpad-first-run-refused">
                  {rich("{0} is armed, but its first check could not start right now — press {1} in the Patrol bar, or it runs at its next scheduled time.", name, <strong>{tr("Run now")}</strong>)}
                </span>
              ), cadence)}
      </p>
            {mode !== "act" && mode !== "autonomous" ? (
              <p className="mx-auto mt-3 max-w-md rounded-[var(--radius-md)] border border-dashed border-[var(--color-border-strong)] px-3 py-2 text-[0.8rem] text-[var(--color-text-secondary)]">
        {rich("{0} when its calls keep being right, switch on ⚡ Auto-approve in the Patrol bar and let it act for you.", <strong className="text-[var(--color-text-primary)]">{tr("Next rung of the ladder:")}</strong>)}
      </p>
            ) : null}
          </div>
          <Button ref={openRef} type="button" variant="default" className="px-5" onClick={onOpen} data-testid="launchpad-open" data-launchpad-focus="">
            {tr("Watch it work")}
            <Icon name="arrow-right" className="size-4" />
          </Button>
        </>
      ) : (
        <>
          <ol className="grid w-full max-w-sm gap-2.5 text-left">
            {LAUNCH_PHASES.map((p, i) => {
              const state = launch.error && i === at ? "error" : i < at ? "done" : i === at ? "active" : "todo";
              return (
                <li key={p.id} className="flex items-center gap-3 text-[0.9rem]">
                  <span
                    className={`inline-flex size-6 shrink-0 items-center justify-center rounded-full border ${
                      state === "done"
                        ? "border-[var(--color-success)] bg-[var(--color-success)] text-[var(--color-bg)]"
                        : state === "active"
                          ? "border-[var(--color-primary)] text-[var(--color-primary)]"
                          : state === "error"
                            ? "border-[var(--color-danger)] text-[var(--color-danger)]"
                            : "border-[var(--color-border)] text-[var(--color-text-muted)]"
                    }`}
                  >
                    {state === "done" ? (
                      <Icon name="check" className="size-3.5" />
                    ) : state === "error" ? (
                      <Icon name="alert-triangle" className="size-3.5" />
                    ) : state === "active" ? (
                      <span className="size-2 rounded-full bg-[var(--color-primary-fill)] motion-safe:animate-pulse" />
                    ) : null}
                  </span>
                  <span className={state === "todo" ? "text-[var(--color-text-muted)]" : "text-[var(--color-text-primary)]"}>{p.label}</span>
                </li>
              );
            })}
          </ol>
          {launch.error ? (
            <div className="w-full max-w-md">
              <p role="alert" className="text-[0.85rem] text-[var(--color-danger)]">
                {launch.error}
              </p>
              <div className="mt-3 flex flex-wrap justify-center gap-2">
                <Button type="button" variant="secondary" onClick={onBack} aria-disabled={busy || undefined} data-testid="launchpad-back-to-plan">
                  {tr("Back to the plan")}
                </Button>
                {launch.conversationId ? (
                  <Button type="button" variant="default" onClick={onOpen} aria-disabled={busy || undefined}>
                    {tr("Open the chat")}
                  </Button>
                ) : null}
              </div>
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}

export default PatrolLaunchpad;
