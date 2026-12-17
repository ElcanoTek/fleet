# Skills (#513, phase 1)

fleet runs [Agent Skills](https://github.com/anthropics/skills): self-contained
folders under the client bundle's `skills/` dir, each a `SKILL.md` (YAML
frontmatter `name` + `description`, then instructions) that may bundle scripts
and reference files. Skills are **bundle-owned** — they ship in the operator's
client-config bundle (`FLEET_CLIENT_CONFIG_DIR`), are validated at load
(`internal/clientconfig/skills.go`), and are bind-mounted **read-only** into the
per-turn sandbox, so a skill's bundled scripts run inside the same governed
sandbox as everything else. fleet has no bespoke skill executor: skills are just
files the agent reads and runs with `bash`/`run_python`.

## Three-tier progressive disclosure

1. **Level 1 — roster.** Only each skill's name + description + path go in the
   system prompt (`internal/agent/prompt.go`), so a big skill library costs a
   few lines of context.
2. **Level 2 — instructions.** The agent reads `skills/<name>/SKILL.md` on
   demand when a task matches (or when explicitly invoked, below).
3. **Level 3 — resources.** Bundled scripts / reference files under
   `skills/<name>/` are read or executed on demand, in the sandbox.

## Browse: `GET /skills`

The chat server exposes the roster (auth + member gated, like `/personas`):

```json
{
  "skills": [ { "name": "example-skill", "description": "…" } ],
  "shared_skills": [ { "name": "team-skill", "description": "…", "source": "workspace", "shared_by": "u@x.com" } ],
  "user_skills": [ { "name": "my-skill", "description": "…", "source": "user" } ]
}
```

Nil-safe: a server without a bundle (or a bundle without a `skills/` dir)
returns `{"skills":[]}` (plus `shared_skills` and the caller's active `user_skills` when present). The web app proxies it at `/api/skills` and fetches it
at startup (and refreshes it after saving a skill from Chat) to drive the composer `/` autocomplete over both the bundle roster and the caller's active personal skills. Like personas/protocols,
the roster is re-read from disk per request, so an operator editing a skill in
place is picked up without a restart.

## Explicit invocation: `/skill-name`

Start a chat message with `/<skill-name>` to invoke a skill explicitly instead
of relying on relevance. The rule is deterministic and strict
(`matchSkillInvocation` in `internal/httpapi/skills.go`):

- The `/` must be the **first character** of the message.
- The token runs to the first whitespace (or end of message) and is compared
  **exactly, case-sensitively** against the bundle's skill names. Arguments
  after the token are fine: `/research-report on topic X` invokes
  `research-report`.
- An unknown `/token` gets **no block and no error** — a leading slash is
  common in normal text (paths like `/etc/hosts`, whose token `etc/hosts` can
  never be a skill name), so only exact skill-name matches trigger. The message
  sends as plain text.

A matched invocation appends a block to the user message before the run:

```
[Skill invoked: <name>]
The user explicitly invoked the skill "<name>". Read `skills/<name>/SKILL.md`
now and follow its instructions for this request; …
```

**Run-log honesty:** the block is appended to the *persisted* user message, so
the conversation transcript itself records which skill was invoked and what the
agent was told to do — that is how "show which skill loaded in the run" is
satisfied. There is no separate skill-invocation event or log stream, and no
guarantee beyond the instruction itself that the model actually reads the
SKILL.md (it reliably does, but it is a prompt-level contract, not an enforced
one).

In the web composer, typing `/` at the start of the message opens a small
autocomplete popover over the bundle roster and the caller's active personal skills (prefix filter, ↑/↓ + Enter/Tab to
complete to `/name `, Esc to dismiss). The popover is a typing aid only — the
server is the authority on what matches.

## Skills through compaction

A skill's instructions reach the model as the result of the call that read
its `SKILL.md` (level 2 above), so they sit in the middle of the history.
Compaction keeps only the pinned first message and the recent tail verbatim;
before this, a long turn that compacted after its read kept a summary that only
named the skill and carried on from the model's own idea of the task. A
Choozle deal-quality-check turn (2026-12-01) compacted twice after its last
read of `user-skills/deal-quality-check/SKILL.md`, built its files with the
wrong labels, layout and scoring, and still said it had followed the skill.

Now every compaction, reactive or proactive, chat or scheduled
(`internal/agentcore/skill_reattach.go`):

- **Appends each skill file's full text to its summary**, for every
  `skills/<name>/SKILL.md` or `user-skills/<name>/SKILL.md` that the
  summarized-away messages read by its workspace-relative path, as the roster
  names it, with any directory name the bundle loader admits (a file
  elsewhere that is merely named like one, such as `repo/skills/x/SKILL.md`,
  is not a skill), under a `[skill instructions kept through
  compaction]` marker that tells the model the skill wins where the summary
  differs. The framing is length-delimited (each copy's header gives its
  length in bytes, and the block ends with a trailer giving its own), so a
  skill that quotes the marker or a fence line cannot end or hide a copy. A
  file the kept messages still show in full is not copied.
- **Copies only whole files**: a `view_file` of the path from offset 0 that
  the tool did not cut, or a bash command that is only `cat <path>` and
  succeeded. Any other read (a compound command, `run_python`, a paged read,
  a result the output limit or an elision shortened) is kept as a line telling
  the model to read the file again, never as a partial copy. Caps: 64 KB a
  file, 8 copies a summary, and 128 KB a summary or 10% of the active
  model's context window (at about 3 bytes a token) if smaller, newest first.
  The budget covers the whole block, framing and re-read lines included:
  a file past it gets a re-read line while those fit, and any further files
  are counted in one closing line that tells the model to check its skill
  list. That count carries into every later summary.
  Re-read lines sit among the copies in the order the files were read and do
  not count toward the caps, so repeated compactions keep the same copies.
- **Carries copies forward.** The text rides in the summary message, so the
  persisted `CompactionRecord` replays it (a resumed turn and later turns see
  what the model saw), and a later compaction recovers it from the summary it
  drops. The summarizer sees only a line naming the files, not their text,
  and its prompt tells it not to restate a skill's rules. Window-compaction
  thrash protection (`windowCompactionFutile`) does not count carried skill
  text as gain.
- **Keeps skill reads out of elision.** Stale-result elision leaves a call
  that read a skill file whole (up to 64 KB), since a preview of a skill reads
  as the whole skill.
- **Says so in the chat.** The `fleet.context_compacted` event carries
  `kept_skills` (paths) and `CompactionRecord.Skills` persists them; the
  chat's "Older context was summarized to make room" note shows the latest
  summary's count and the skills it kept in full (an elision leaves the list
  as it is), and is rebuilt the same way from the turn's records on reload.

Not covered: **Summarize earlier messages** (the manual, between-turns summary
in `internal/agent/summarize.go`) does not copy skills; the next turn starts
with the skill roster in its system prompt and reads the skill again. A skill's
level-3 reference files are not copied either.

## Security posture (unchanged)

A skill can ship code that executes in the sandbox; the bundle is a
trusted-but-reviewable supply chain, and a skill is only as trustworthy as the
bundle it ships in. Explicit invocation does not change that: it selects among
skills the operator already shipped.

A skill's `allowed-tools` frontmatter is parsed and **surfaced** — the skills
library UI and `GET /skills` show a skill's declared tools next to it, so an
operator reviewing the supply chain can see the contract each skill claims —
but it is **not** enforced as an authorization boundary. The real boundaries
remain the sandbox, the MCP tool allowlists, and the critical-tool approval
gate. This is deliberate, not a gap:

- **There is no "active skill" to gate on.** Skills are read on-demand
  mid-turn — the model reads a `SKILL.md` by path when it seems relevant, may
  read several, and may follow one only partially. There is no
  activate/deactivate event, so "which skill's `allowed-tools` applies to this
  tool call?" has no honest answer. (Contrast personas, which are selected once
  per turn and therefore *can* carry a hard per-turn tool allowlist.)
- **A skill can never exceed the turn's existing capabilities.** Enforcing
  `allowed-tools` could only ever *narrow* an already-authorized set, so it
  can't stop anything the sandbox / MCP allowlist / approval gate don't already
  stop.
- **The list is author-controlled.** It is written by the same party you would
  need to defend against, so treating a self-declared list as a security
  boundary would be theater. Surfacing it for human review is the honest use.

**Parsing is non-strict, and that extends to the value's shape.**
`allowed-tools` accepts both forms the standard permits — a YAML list
(`[Read, Grep]`) and a scalar (`"Read, Grep"` or `"Read Grep"`) — and an
unrecognized third shape costs the *field*, not the skill: the declared list is
left absent and the skill still loads. Since the field is surfaced for review
and never enforced, dropping a whole skill from the roster over a shape fleet
does not understand would trade a working skill for a review annotation.

**Portability note:** skills imported from Claude Code declare tools by *its*
names (`Read`, `Grep`, `Bash`), which differ from fleet's (`read_file`,
`bash`, `run_python`). fleet surfaces the declared names verbatim and does not
lint them against its own tool namespace — an imported skill's `allowed-tools`
is informational here regardless of naming.

If enforceable least-privilege for *trusted* skills is ever required, the clean
design is a separate explicit "run this one skill" mode with a real
platform-set active skill (where `effective_tools = baseline ∩ allowed-tools`),
not a gate retrofitted onto ambient read-on-demand skills — and that would
warrant its own ADR.

## Built-in skills pack + library UI

Fleet embeds eight generally-useful skills in the binary
(`internal/clientconfig/builtin_skills/`): `data-profiler` (stdlib-only
profiler script), `bento-slides` (vendored single-file Bento deck app, a
document splice helper, and a browserless PDF export —
[BENTO-PDF-EXPORT.md](BENTO-PDF-EXPORT.md)), `browserbase` (hosted-browser
session handoff, paired with the Browserbase connector and the
`browserbase_live_view` tool — [BROWSERBASE.md](BROWSERBASE.md)),
`fleet-guide` (fleet's own user guides, so the assistant can answer "how do I
use this?" from the same text `/help` renders —
[USER-GUIDES.md](USER-GUIDES.md)), `web-research-brief`,
`code-review-checklist`, `release-notes`, `executive-report`. Every bundle
inherits them by default — the skills analogue of the built-in MCP directory.

Skills are real files the sandbox bind-mounts, so inheritance works by
**materialization**: `clientconfig.Load` syncs the bundle's `skills/` and the
embedded pack into a merged on-disk dir (under `$FLEET_DATA_DIR/skills-merged/`,
keyed by bundle path, never world-writable `/tmp`; bundle wins a name
collision, loudly) and points
`Bundle.SkillsDir` at it. Every consumer — prompt roster, sandbox mounts,
workspace symlinks, `/skills`, taskrun (mount only, see below) — picks the
pack up unchanged.
`Skills()` resyncs from sources on read, preserving the edit-a-skill-in-place
live-reload contract; `ValidateSkills` runs against the bundle's own dir
(`Bundle.BundleSkillsDir`). Workspace symlinks honor the registered dirs
(`tools.SetSupportingDocDirs`, wired at boot) rather than only the legacy
`$CWD/<name>` convention.

**Where the roster is actually surfaced.** Bundle and built-in skills are
discoverable in **interactive chat turns**, which build their prompt through
`internal/agent/prompt.go` (section 5b). Scheduled runs and
`fleet task run` compose their prompt in `internal/scheduledrun` instead, which
emits the owner's *user-authored* skills but **no bundle-skill roster** — so a
scheduled task will not discover a built-in skill on its own. The merged dir is
still bind-mounted into those runs, but the relative `skills/<name>/…` path does
not resolve there either: the workspace `skills` symlink is planted by
`EnsureWorkspaceDir` (per-conversation) and a forced working dir has no
supporting-doc read exception. Treat bundle skills as an interactive-chat
capability; a scheduled task that needs one should inline the instructions in its
prompt.

**On the kubernetes sandbox backend the same tree is staged into the workspace
claim.** A sandbox pod mounts only the workspace claim, and the merged tree
under the control plane's data dir is something no pod mounts and no sandbox
image can carry (its name is derived from the bundle path, and it is rebuilt
at boot from the binary's pack, the plugins and the bundle). So at boot fleet
re-materializes the complete tree — pack, plugin skills, bundle `skills/` —
at `<workspace root>/skills` inside the claim and points `SkillsDir` there;
every pod mounts that directory read-only (a `subPath` of the claim, like the
shared file library), the fileop anchor resolves reads under it and refuses
writes, and `Skills()` resyncs it on read, so `skills/<name>/SKILL.md`
resolves for the file tools, bash and python exactly as on podman. No image
bake and no `bundle_docs_in_image` declaration is involved for skills;
`skills_builtin: false` is a taste decision on both backends. Design and the
tamper-resistance argument:
[ADR-0055](adr/0055-kubernetes-skills-staged-into-the-workspace-claim.md);
operator view:
[DEPLOYMENT-KUBERNETES.md](DEPLOYMENT-KUBERNETES.md#skills-inside-a-sandbox-pod).

Manifest knobs (mirroring the MCP directory):

```yaml
skills_builtin: false      # opt out of the built-in pack entirely
skills_hidden: [name, …]   # drop individual built-in skills
```

**Library UI**: Settings → Skills (account menu, next to Connections; visible
from both the chat and Operations Center shells) — searchable roster with
Workspace/Built-in provenance badges and a full SKILL.md read view backed by
`GET /skills/{name}` (names resolve against the loaded roster, never raw
paths).

## Skills from Agent Plugins (#1166)

A skill can also arrive inside an [Agent Plugin](AGENT-PLUGINS.md) — the
portable `plugin.json` + `skills/` + `mcp.json` package under the bundle's
`plugins/` dir. Plugin skills are parsed by the same `ReadSkills` and land in
the same merged tree, so everything on this page applies to them unchanged: the
roster handle is `skills/<name>/SKILL.md`, `/name` invocation works, and
`allowed-tools` is surfaced, never enforced. Precedence is bundle `skills/` >
plugin (first by plugin name) > built-in pack; `GET /skills` reports
`source: "plugin"` plus `plugin: "<name>"` so the library can badge provenance.

## User-authored skills (the builder & self-service Workspace pack — phase 2, shipped)

Settings → Skills gains a **"Your skills"** builder: create, edit,
enable/disable, share to the workspace, and delete personal skills (name +
one-line description + markdown instructions), and Chat's **"Save as
workflow…"** dialog can save a distilled conversation either to the Prompt
Library or directly as a personal or workspace-shared Agent Skill. They are
DB-owned (`user_skills`, migrations 033 and 081), private by default
(`visibility = 'private'`), and reach runs by **workspace materialization**:
before a chat turn, the caller's own ACTIVE skills are written into the
conversation workspace (`user-skills/<name>/SKILL.md`, regenerated from the DB
fields and cleaned up when a skill is renamed/disabled/deleted, including when
the effective roster becomes empty) and listed in a "Your user's skills" prompt
roster section. Active personal skills also appear in `GET /skills` under
`user_skills` so they show up in the composer's `/` autocomplete alongside
bundle skills, and `/name` invocation matches active user skills (taking
precedence when a user customizes a bundle skill of the same name) before
falling back to bundle/built-in names.

**Self-service Workspace sharing with recipient opt-in (`visibility = 'workspace'`)**:
when a user marks an active skill as shared with the workspace (`Share with
workspace` on the row or in the builder/Save-as-workflow dialog, bounded by
`MaxWorkspaceSharedSkills = 100` distinct shared skill names), it is published
to `GET /skills` under `shared_skills` (`source: "workspace"`,
`shared_by: "<email>"`) and surfaced in **Settings → Skills → Workspace skills**.
Teammates' shared skills are **never** auto-injected into another user's prompt
or workspace without consent: a teammate inspects the skill in the Workspace
pack and clicks **Add to my skills** to create an active private copy in their
own `user_skills` roster. The one exception is the next paragraph.

**On for everyone (`enabled_for_all`, migration 0215)**: an admin can switch
one of their own active workspace-shared skills on for the whole workspace
(**Turn on for everyone** on the row in **Settings → Skills**). From then on
every user's chat turns load it from the admin's row, exactly as they load the
user's own skills: materialized under `user-skills/<name>/SKILL.md`, listed in
the prompt roster, offered in the composer's `/` menu and matched by `/name`.
Nobody has to click **Add to my skills**, and because it is the owner's row and
not a copy, an edit by the owner reaches everyone on their next turn. What
keeps this from being "any teammate can put instructions into everyone's
chats":

- **Only an admin can switch it on.** `PUT /user-skills/{id}` with
  `enabled_for_all: true` from anyone else is refused with 403 before anything
  is written. `enabled_for_all: false` is the owner's to send whatever their
  role is; leaving the field out keeps the current value.
- **The owner has to be an admin on every turn, not just when they pressed the
  button.** `enabledForAllSkills` (internal/httpapi/user_skills.go) drops a row
  whose owner is no longer an admin or whose account is disabled, so a demoted
  admin's skill leaves everyone's chats at once with no cleanup step. A deleted
  account's skills are deleted with it (docs/IDENTITY.md).
- **The agent cannot change it by itself.** `propose_skill` stages a proposed
  revision that the owner has to approve, as for any other skill.
- **The row has to stay active and workspace-shared.** Unsharing clears the
  flag (sharing it again does not bring it back); disabling keeps the flag but
  takes the skill out of every turn until it is enabled again.

A user's own active skill of the same name wins over one that is on for
everyone, the same way it customizes a bundle skill. Where two admins each
turned on a skill of one name, the most recently updated is used. In
`GET /skills` such a skill carries `enabled_for_all: true` under
`shared_skills`, and the Workspace skills list shows an **On for everyone**
badge in place of **Add to my skills** (**Clone & edit** stays).

Not shipped, on purpose: a per-user off switch (a user who does not want it
makes their own skill of that name), and scheduled tasks. A scheduled run
inlines full skill bodies into its system prompt, so adding every
on-for-everyone skill to every user's tasks would change the cost and the
behaviour of tasks that already run; tasks keep using their owner's own skills
only. Chat patrols are chat turns and do get them.

**Scheduled tasks load the owner's active skills too**: the runner resolves the
task owner (`task.CreatedBy` → chat email, the same resolution the remote-MCP
overlay uses) and inlines the owner's ACTIVE skills into the run's system
prompt (full bodies, under a 24KB total budget with LOUD truncation — headless
runs have no per-conversation workspace to materialize files into, and per-user
files in the shared workspace root would be readable by other users' runs).

Remaining scope notes:

- No bundled scripts on user skills (SKILL.md only); anything executable a
  user skill describes still runs under the ordinary sandbox + tool policy.
- Deployment-wide auto-enabled bundle skills (active for every user without
  per-user opt-in) remain an operator action: copy the SKILL.md into the
  bundle's `skills/` dir.

## Agent-drafted proposals (phase 3, shipped)

The `propose_skill` native tool ("save from run") is registered in BOTH modes
under a lockstep rule (the same one `propose_note` followed until ADR-0111
removed the admin notes): the tool exists iff a `SkillProposer` is wired, and the call is intercepted at the policy boundary
(`checkSkillProposal`) — the tool body never executes; the staging IS the
effect. A proposal lands as a `proposed` builder skill for the OWNER
(interactive: the turn's user; scheduled: the task owner), completely inert —
never materialized, never invocable, never inlined — until the owner approves
it on the Skills page ("Proposed by agent" badge → Approve, or Delete to
reject). Nothing can move a skill back to `proposed`; only the agent path
creates that state. Same trust posture as memory proposals: the agent
suggests, the human decides.

## Original phase plan (phases 2/3 above are now shipped; kept for history)

Per the maintainer's phasing comment on #513:

- **Phase 2 — user-authored / project-scoped skills.** Create/edit skills
  in-app, stored as **DB-staged proposals** (or a staged artifact area), *not*
  written directly into the operator-owned client bundle. Ties into project
  scoping (Projects/Spaces, #509).
- **Phase 3 — "save from run".** Capturing a run as a proposed skill with
  diff/review/**approval**, then optional **export to a bundle repo by an
  operator**. Agent-authored skill writes require approval by default in
  enterprise mode and should be eval-gated before becoming active for
  scheduled tasks.

Phase 1 (this document) is read-only over the bundle: browse + explicit
invocation + transcript-visible loading. There is no write path of any kind.
