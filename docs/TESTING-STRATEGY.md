# Testing strategy

[`TESTING.md`](TESTING.md) is the map of the CI lanes: what each job runs and
how to reproduce it. This page is the reasoning behind them: what each layer of
tests can prove, where a new test belongs, and the rules a test has to follow
to be worth its runtime. Read it before adding a test; update it when the shape
of the suite changes.

## The aim

A green `CI gate` should mean the change works, and a red one should name what
broke, in minutes. That gives three properties to protect, in this order:

1. **A test can fail.** A test that cannot fail costs runtime and buys false
   confidence. Each rule below exists because a fleet test once passed over
   the bug it was written to catch.
2. **A failure points at its cause.** The cheapest layer that can see a defect
   is the one that should catch it. A browser test that catches a JSON field
   rename is a slow and vague way to learn something a unit test could have
   said in a line.
3. **The gate stays fast.** The critical path is the slowest lane, not the sum
   of all lanes. A test is cheap when it runs in parallel with something
   slower, and expensive when it lengthens the slowest lane.

## The layers

| Layer | Where | What it proves | Cost |
| --- | --- | --- | --- |
| **Unit** | `go test` packages; `web/` vitest | A decision is right: a parser, a policy, a reducer, a formatter. Pure logic, no I/O. | Milliseconds. This should be most tests. |
| **Integration** | `go test` against real Postgres (`internal/store`, `httpapi`, `sched/*`, `runner`); the governed loop against the fake LLM (`internal/agent`, `internal/taskrun`), with the host-mode sandbox | Components work together with their real dependencies: persistence, leases, governance, the turn loop. | Seconds. Postgres packages run serialized per database (see `scripts/go-test.sh`). |
| **Contract** | `testdata/contracts/`, `cmd/fleet` OpenAPI drift tests | Two processes agree on the bytes between them, checked from both sides without starting either. | Milliseconds per side. |
| **Browser, mocked** | `web/e2e/mocked` (Playwright, every `/api/*` intercepted) | The UI behaves: a click, a render, a state transition, against a deterministic backend. | About 1 s per test against one shared Next server. |
| **Live** | `web/e2e/live` and the always-on sandbox invariants in `e2e-live` | The real stack fits together: real Postgres, Go server, rootless-podman sandbox and Next build. Only the LLM is faked. | Minutes to boot. Keep it to journeys no lower layer can see. |
| **Drift** (scheduled, never a gate) | `e2e-canary.yml`, `mcp-catalog-smoke.yml`, the scheduled scans, `benchmark.yml` | Things outside our control still behave: a real model, third-party MCP servers, new CVEs, throughput. | Real money or network. |

### Where does my test go?

Pick the first layer that can see the defect:

- **A decision in one function or module** → unit.
- **Behavior that depends on the database, the turn loop, or governance**
  (ceilings, audit, approvals) → integration. Drive `Manager.RunTurn` with
  `internal/fakellm`, not a mock of it, and use a real Postgres through the
  DSNs in `TESTING.md`.
- **Two processes exchanging data** (the chat event stream, an HTTP API, a
  webhook) → a contract. Don't test the boundary in a browser.
- **What the user sees and does in the UI** → mocked browser.
- **Only what needs every real piece at once** → live. Examples: the sandbox
  really executing, a Stop that really ends the server-side turn, file tools
  and bash sharing one workspace. If a lower layer could catch the bug, the
  live test is redundant.

## Contracts

When two processes talk, each side's tests used to hand-write the other side:
the web hook's tests typed SSE frames, and the TUI's tests typed SSE frames.
Those copies drift silently. The mocked chat stream had long since lost most
of the `turn.completed` fields the server really sends, and nothing noticed.

A contract replaces the hand-written copies with **one recording of the real
producer**, replayed by every consumer:

```
   internal/agent TestChatStreamContract     internal/httpapi TestChatStreamWireFraming
   (real Manager.RunTurn, scripted fake LLM)  (real turnBuffer + Attach)
                  │ records (-update)               │ records the preamble (-update) and
                  ▼                                 │ checks each turn goes on the wire
   testdata/contracts/chat-stream/*.sse  ◄──────────┘ byte for byte
   testdata/contracts/chat-stream-preamble.sse
                  │  consumers replay preamble + turn
     ┌────────────┼──────────────┬─────────────────┐
  web useTurnStream  chattui       acp translator    mocked Playwright
  (vitest replay)   Client.Stream  (Go replay)       chat.spec
```

- **Producer side.** `internal/agent/stream_contract_test.go` runs each
  scripted turn (an answer, a tool loop with a success, a non-zero exit and a
  tool error, a provider refusal, a cancelled turn, a turn stopped while the
  first of three tool calls ran, a turn fleet started itself after an
  approval card was settled) through the real
  `Manager.RunTurn` and compares the stream byte for byte with the recording.
  Only run-to-run noise is normalized (durations and the workspace path),
  with placeholders the producer could really emit. Any other change fails,
  and the failure shows the diff. Scripts avoid platform-dependent output (a
  failing command is `test -e`, which prints nothing, not an `ls` error in the
  host's locale).
- **Wire side.** `internal/httpapi/stream_contract_test.go` pushes every
  recording through the real `turnBuffer` and `Attach` and requires the bytes
  on the wire to be exactly the recorded preamble followed by the recording.
  The preamble (the synthetic `fleet.capabilities` frame `Attach` writes ahead
  of every turn) is itself recorded from the real writer. So what consumers
  replay is what production sends, not what the recorder thinks it sends:
  this test is how an HTML-escaping difference in an early normalization was
  caught.
- **Consumer side.** Every consumer replays every recording and checks what it
  shows against an oracle derived from the recording itself
  (`internal/contracttest.Expect`, and its TypeScript twin in
  `useTurnStream.contract.test.ts`): the final text, each tool call and how it
  ended, and the terminal state. The web side also declares the events and
  field types it reads (`CONSUMED`), and the fields it reads when present
  (`OPTIONAL`: a by-reference card's `card`, a not-run call's `not_run`). A
  renamed or retyped field, or an event the web has never handled, fails
  there even after the recordings are regenerated.
- **Mutation-checked.** Renaming `is_err` in a recording fails the web field
  check. A hook that stops honoring `is_err` fails the web replay. A
  translator that stops honoring it fails the ACP replay.

**Changing the protocol**, in order:

1. Change the producer. `TestChatStreamContract` (or, for the stream
   preamble, `TestChatStreamWireFraming`) fails with the new stream.
2. Regenerate:
   `go test -tags fleet_host_executor ./internal/agent -run TestChatStreamContract -update`
   (and `./internal/httpapi -run TestChatStreamWireFraming -update` for the
   preamble). The package goes before `-update`: `go test` cannot tell the
   flag is boolean and would take the next word as its value.
3. Run the consumers (`make test`, `cd web && npx vitest run`). The replays
   that fail are the consumers that need updating. Update each one, and the
   web `CONSUMED` list.
4. Review the recording diff in the PR. It is the protocol change, written
   down.

**Adding a scenario**: add it to `contractScenarios()` and run step 2. Every
consumer picks it up automatically. A recording with no scenario fails the
producer test, so recordings cannot outlive their source.

**Patrol schedule rules.** The web forms refuse a recurring patrol's
schedule before anything is created, with a port of the server's checks
(`web/src/app/shared/lib/patrolScheduleRules.ts`). The server's own verdicts
are the recording: `internal/store` `TestPatrolScheduleRulesContract` runs
each case (a cron, a zone and a fixed instant, since the cadence check looks
ahead from now) through `validateAndComputeNextCron` and writes
`testdata/contracts/patrol-schedule-rules.json`: accepted, or the rule it
breaks. `patrolScheduleRules.contract.test.ts` requires the port to give the
same verdict, for the same rule, on every case. The server's message is
recorded beside each rule and checked by the producer: it is all fleet's own
words (`cronParseRefusal` words a cron expression the parser refused, never
the parser's or Go's text). scripts `TestScheduleRefusalsAreKnownMessages`
and `errors.test.ts` require every recorded refusal to read wholly in
Spanish and Portuguese. Regenerate with
`go test -tags fleet_host_executor ./internal/store -run TestPatrolScheduleRulesContract -update`.
The recording uses only zones every host has; how the browser's and the
host's zone databases can still disagree is in
[`CHAT-PATROLS.md`](CHAT-PATROLS.md).

**Task recurrence rules.** The Operations Center's task form checks a
background task's cron recurrence with the same port
(`checkTaskRecurrence`), because the task server reads the same grammar:
it has no floor between runs, keeps a `CRON_TZ=` prefix in the
recurrence, where the prefix's zone wins over the task's own, and refuses a
first run more than five years away, as it does any scheduled time.
`internal/sched/handlers` `TestTaskRecurrenceRulesContract` records the task
create path's verdict and message for each case in
`testdata/contracts/task-recurrence-rules.json` (and runs each through
`validateTaskCreate` itself, so the recording cannot drift from it);
`taskRecurrenceRules.contract.test.ts` requires the form to agree on every
case, and the same two translation checks cover every recorded refusal.
Regenerate with
`go test -tags fleet_host_executor ./internal/sched/handlers -run TestTaskRecurrenceRulesContract -update`.

**Not covered yet.** The `httpapi` envelope frames (`conversation`,
`user.message`, `history.persisted`) are emitted by the chat handler into the
same buffer, around the recorded turn, and are not in the recordings; the
replays give consumers the conversation id through the
`X-Fleet-Conversation-Id` header, as production also does. Recording them
needs a Postgres-backed `httpapi` harness. Turns
with approvals or reasoning need fake-LLM scripting that does not
exist yet. Until then those frames are still hand-written in the specs that
need them. The orchestrator HTTP API has its own contract:
`docs/openapi.yaml` is generated from the router and its route catalog
(`TestOpenAPIGenerated`), and `cmd/fleet`'s other OpenAPI tests check route
parity, schema drift and permission enforcement against it
([`HTTP-CONTRACTS.md`](HTTP-CONTRACTS.md)).

## Rules for a test that can fail

Each rule comes from a real fleet test that once passed while proving nothing.

- **Assert the effect, not the summary.** A live spec once checked only the
  assistant's closing message, but that message renders even when a tool
  failed (the bash guard refused the command and the turn still "completed").
  Assert each tool's real output.
- **A wait that times out is a bug, not a slow test.** A `remotemcp` test held
  a mutex its own fake server needed, so every request hung for 30s and the
  "the key is refused" check passed on the timeout. Its runtime was a flat
  30.00s on every run. Pin the failure you mean (match the refusal text), and
  treat a duration that sits on a round number as a smell.
- **Never assert on wall-clock time.** Assert the decision (retry, give up,
  deliver), and shorten production timings through the test-only knobs
  described in `TESTING.md`. A test that would pass "eventually" needs a bound
  well below any watchdog that could make it pass on its own. The live Stop
  spec waits 15s for the follow-up reply, because without Stop no reply comes
  within 20s.
- **Prove the guard can fire.** When a test exists to catch a regression,
  break the code once locally and watch it fail. The PR that adds it says so.
- **Keep the oracle independent of the code under test.** `internal/cron` checks
  its scheduler against a brute-force walk. The contract replays parse the
  recordings with their own small parser, not the app's. A test that computes
  its expectation with the function under test can only agree with it.
- **Race tests need concurrency, not volume.** A handful of goroutines is
  enough for the race detector to see an unsynchronized write. Dozens of
  goroutines copying large payloads only make `-race` slow. To shake out
  rarer interleavings, use `-count`.
- **A skip must be loud where it matters.** Container tests self-skip without
  rootless podman. The always-on lane that must run them (`e2e-live`) greps for
  `--- PASS` and fails on any `--- SKIP`. A new must-run test needs the same
  treatment.
- **A Postgres-backed test gets a database of its own — never a shared one**
  (see [Database tests](#database-tests)).
- **Don't hand-write the other side of a process boundary.** Use a contract
  recording. Where none exists yet, say so in the spec.

## Keeping the gate fast

The critical path is the `-race` Go lane. What keeps it short:

- `scripts/go-test.sh` is one `go test` at full package parallelism: every
  DB test has a database of its own, so no package waits for another, and DB
  tests call `t.Parallel()` where they can.
- Each Go lane keeps its own build cache, saved from `main`. A PR compiles
  only what it changed.
- Heavy jobs run side by side, not chained. Grype builds its own image instead
  of waiting on `e2e-live`.

Before adding a slow test, check which lane it lands in. A 5s parallel test
costs the gate little. A 5s *serial* test (one that cannot call `t.Parallel()`:
`t.Setenv`, a package-global override) adds to its package's critical path —
`internal/httpapi` is the slowest DB package, `internal/agentcore` the slowest under `-race`. So does a 5s step in `e2e-live`.

## Database tests

Every Postgres-backed test gets **a database of its own**, cloned from a
migrated template and dropped when the test ends (`internal/testdb`, #2049 M2,
[TEST-DATABASES.md](TEST-DATABASES.md)). Never share one: no package-level
store, no fixture that wipes tables, no advisory lock to take turns.

- **Use `internal/testdb/fleetdb`** — `fleetdb.New(t)` is a one-database fleet
  (schemas `chat`, `core` and `sched`, the production layout); `.Chat(t)`,
  `.SchedDB(t)`, `.ChatDSN()`, `.SchedDSN()` and `.DSN` (what `DATABASE_URL`
  holds) open or name its stores. `fleetdb.Chat(t)` / `fleetdb.SchedDB(t)` are
  the one-liners. Only `internal/store` and `internal/sched/db` — which
  `fleetdb` imports — clone the same template with
  `testdb.New(t, onedb.Spec)`.
- **Scratch databases:** `testdb.Empty(t)` (a migration-runner or
  restore-target test), `testdb.LegacyPair(t)` (the legacy two-database layout,
  until it is removed), `testdb.Reserve(t)` (a name the code under test
  creates). Never `CREATE DATABASE` under a fixed name.
- **The package's `TestMain` calls `testdb.Run(m)`** (clones made ahead,
  drops off the critical path, nothing left behind); `scripts/` checks it.
- **Call `t.Parallel()`** unless the test uses `t.Setenv`/`t.Chdir` or
  overrides package-global state (a timing knob, `agentcore.Configure*`,
  `log.SetOutput`). Go runs every serial test before the parallel ones, so a
  serial test's override never leaks into a parallel one.
- **Skips:** a DB test skips only when `FLEET_TEST_DATABASE_URL` is unset; any
  connect, privilege, clone or migration error fails it (#2019).
- **Do not read the DSN variables yourself.** `scripts/go_test_script_test.go`
  fails a test file outside `internal/testdb` that reads `DATABASE_URL` or
  `"FLEET_TEST_DATABASE_URL"`, takes `pg_advisory_lock(1)` or truncates. A CLI
  verb that resolves the deployment's DSNs gets the fixture through the
  environment (`t.Setenv("DATABASE_URL", d.DSN)`); one that takes a DSN flag
  gets `d.ChatDSN()` / `d.SchedDSN()`.
