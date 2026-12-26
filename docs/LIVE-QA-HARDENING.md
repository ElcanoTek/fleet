# Live QA hardening: figures, email approvals, the font cache

Four faults found by using a development box through the web, the terminal and
scheduled tasks (2026-12-26).

## What shipped

**Python figures show in the reply.** `run_python` tells the model that
`plt.show()` and `display(fig)` figures appear in the chat by themselves, but
they were drawn only inside **Show details**, which is off for most people.
`MessageFigures` (`web/src/app/chat/ui/MessageFigures.tsx`) now draws a turn's
`image_files` in the reply, always. Each file is drawn once: not again under the
expanded Python output, and not when the reply's markdown already embeds that
path. A figure a branched chat did not receive shows as a locked name, as it
would in markdown.

**The web email card shows no server paths.** Attachments and inline
attachments read as a file name, plus the path inside the workspace when the
file is in a subfolder (`out/report.csv`). An absolute path outside a workspace
shows its file name only. The row's tooltip follows the same rule.

**Terminal email cards are short.** In the interactive `fleet chat`, an email
card replaces an HTML body over 300 characters with `[HTML body, N chars —
preview on web UI]`, cuts other long text to 200 characters, and drops the
workspace prefix from paths. `/approvals full [id]` prints everything.
Terminal reviews no longer write `<`, `>` and `&` as `\u003c`-style escapes. The
arguments that execute are never changed, and approval still requires a complete
snapshot.

**Fontconfig can write its cache.** WeasyPrint printed `No writable cache
directories` on every PDF. The cause was the mount, not the environment: the
`.cache` tmpfs belonged to container root with mode 0755, because podman copies
the mode of the image directory beneath it. The mount now sets `mode=1777`.
`XDG_CACHE_HOME=/home/sandbox/.cache` is set as well, on both backends. The
image is unchanged, so this ships with the binary.

## Deviations

- **`XDG_CACHE_HOME` alone does not fix the warning.** Tried first, in the real
  image: the output was identical. The mode is the fix.
- **Only email cards are shortened.** The request read as any string over 300
  characters. For a shell command, a scheduled prompt or a page to deploy, the
  hidden tail is what the review is for, and existing tests pin that it prints.
  Recipients, subject and attachments of an email are never cut either.
- **One-shot review stays complete.** `fleet chat --approve` and one-shot turns
  print the full arguments to stderr: there is no later command to ask for them.

## Deferred

- The `.ipython` tmpfs has the same root-owned 0755 mode. Nothing was reported
  against it, so it is unchanged.
- The Kubernetes backend gets the variable, not a mode: an `emptyDir` is already
  writable by the sandbox user. That was not checked on a live cluster.
- `TestPoolContainer_TimedOutPythonIsReplacedWithinTheRun` fails now and then, on
  `main` as well: the host timer and the in-container bridge get the same
  deadline, and when the bridge answers first the call reports a Python timeout
  and the container is not retired. Found while testing this change, not fixed
  by it.
- A figure path embedded by markdown reference (`![a][ref]`) is not recognised as
  a repeat and would show twice.

## Verification

- `ChatTranscript.figures.test.tsx`, `ApprovalCards.email.test.tsx`.
- `internal/chattui/email_card_test.go`.
- `TestContainerRunArgs_PinsHardeningAndQuotaFlags` and `TestK8sPodSpecHardening`
  pin the flags. `TestContainerPython_FontconfigCacheIsWritable` renders a PDF
  through the real podman backend and requires an empty stderr.
