# ADR-0139: An update checks the client bundle first, and a rollback puts it back

- **Status:** Accepted
- **Date:** 2026-12-30
- **Deciders:** fleet maintainers
- **Amends:** [ADR-0100](0100-signed-release-artifacts.md) (decision 6),
  [ADR-0123](0123-a-release-rollback-undoes-the-new-releases-migrations.md)
  (the rollback also takes back the client bundle)
- **Design note:** [docs/RELEASE-ARTIFACTS.md](../RELEASE-ARTIFACTS.md#the-client-bundle)

## Context

`fleet update` pulled the client bundle into the folder the service reads and
then only looked for removed variable names. A bundle commit the server cannot
load, an unknown manifest key for example, passed. The new release did not come
up, the install rolled the binary and the database back, and the previous
release did not come up either, because the bundle stayed. The box was down
until someone moved the checkout by hand.

## Decision

1. **The new release is asked before the commit is live.** The commit is
   fetched, laid out in a private copy of the checkout (local edits and
   untracked files included) and given to `fleet validate-config --boot-bundle`
   of the release being installed. That verb covers every step between process
   start and serving that a bundle can make fail, with the service's own
   environment, and nothing else: no database, image or API key check, which
   no other bundle commit would repair. It is read-only, runs nothing from the
   bundle and prints no value.
2. **A refused commit is not taken.** The update names the commit and the
   reason, keeps the bundle the box runs, installs the release and exits 3, as
   for a failed pull.
3. **The bundle in place is asked about too**, however it got there. When the
   new release does not start with it, the update stops before installing.
4. **A rollback puts the bundle back before the previous binary starts.**
   `fleet update` records the bundle before touching it: the commit and branch
   of a checkout, the content of a generic copy, the sandbox image and its
   stamps, the connector requirements stamp. The install keeps the record
   beside `fleet.prev` as `fleet.prev.bundle`. The automatic rollback uses it,
   and so does `fleet release rollback`, which records what it leaves, so a
   second one returns to it. A run that stops between the pull and the install
   puts the bundle back as well, and so does a reinstall of the live release
   that does not come up with a new commit (exit 11).
5. **What a person did is left alone.** A checkout with local edits, a checkout
   that is not where the update left it, and a bundle the service no longer
   loads stay, with the reason and the command to do it by hand. The rollback
   of the binary goes on.

## Consequences

- The sandbox image of the previous bundle stays on disk until the next
  update, under an extra tag (`localhost/fleet-sandbox-held`).
- LLM providers that cannot be built from the files may be configured in the
  admin UI, which the check does not read. It says so, and refuses a new
  commit over it only when the bundle in place does not have the same gap.
- A rollback run by a release from before this ADR does not move the bundle.
- An env file the update repointed at the staged generic copy (#1655) is not
  repointed back.
- A Kubernetes install has no `update.sh` and is not covered: the bundle is
  part of an image there, and `helm rollback` returns to the earlier one.

## Alternatives considered

- **Pull first, check in place, move back on failure.** The running service
  re-reads the folder (hot reload, sandbox mounts), so it would see the commit.
- **`git worktree add` or `git archive`.** The first writes into the checkout's
  `.git`; both leave out local edits and untracked files, which the service
  loads.
- **Plain `validate-config`.** Its blocking list holds faults of the box.
