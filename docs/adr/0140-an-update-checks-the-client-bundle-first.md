# ADR-0140: An update checks the client bundle first, and a rollback puts it back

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
   fetched, laid out in a private copy of the checkout (local edits, untracked
   files and, where git moves them with it, submodules included) and given to `fleet validate-config --boot-bundle`
   of the release being installed. That verb covers every step between process
   start and serving that a bundle can make fail, with the service's own
   environment, and nothing else: no database, image or API key check, which
   no other bundle commit would repair. It is read-only, runs nothing from the
   bundle and prints no value. The copy is judged as if it were in the
   checkout's place: symlinks and manifest paths that lead into the checkout
   read the copy, and those that leave it start from there.
2. **A refused commit is not taken, and only a certain no refuses.** What can
   depend on something the check does not know is a warning, and the update goes
   on: a problem another environment variable could repair on a box where
   systemd does not run fleet from a unit that says where its variables come
   from, LLM providers that cannot be built from the files (the admin UI may
   have one), a directory outside the bundle that leads back into the checkout,
   a check that did not run. On a certain no the update names the commit and the
   reason, keeps the bundle the box runs, installs the release and exits 3, as
   for a failed pull or a pin that cannot be checked out.
3. **The bundle in place is asked about too**, however it got there. When the
   new release does not start with it, the update stops before installing.
4. **A rollback puts the bundle back before the previous binary starts.**
   `fleet update` records the bundle before touching it: the commit and branch
   of a checkout, the content of a generic copy, the sandbox image and its
   stamps, the connector requirements stamp, and the commit of every submodule. The install
   keeps the record
   beside `fleet.prev` as `fleet.prev.bundle`. The automatic rollback uses it,
   and so does `fleet release rollback`, which records what it leaves, so a
   second one returns to it. A run that stops between the pull and the install
   puts the bundle back as well, and so does a reinstall of the live release
   that does not come up with a new commit (exit 11).
   An interrupt (Ctrl-C, SIGTERM) does not stop it: it runs in process groups
   of its own, and `fleet update` waits for it. A terminal that closes does not
   stop an install or a rollback either.
5. **Each step can be the last.** The record is in the update's state directory
   until the install has taken it over, so after a kill or a power loss the next
   update goes on with it: its rollback goes to the bundle from before both.
   That holds only while the box cannot have run on the newer commit: fleet moved
   the checkout (git's reflog names it), and systemd says that the service has
   not become ready since. Otherwise, and in doubt, the bundle in place is the
   one to go back to. A rollback writes what it is about to swap to
   `fleet.rollback.pending` and keeps it until the service is ready or has
   failed to be: until then running it again finishes it, afterwards it goes the
   other way. An update that comes in between takes the previous binary, its
   database versions and its bundle from there. A record names, by digest, the
   binary it belongs to, and is not used for another one.
6. **What a person did is left alone.** The checkout stays as it is, with the
   reason and the way to do it by hand, when a tracked file is edited in it
   or in a submodule that would move, when the move would overwrite a file git
   does not track (ignored ones too), when it is at a commit the update did not
   put there, or when the service no longer loads it. The rollback of the binary
   goes on. The command it prints stops at such a file or edit too, so running
   it unread loses nothing. On the way forward git refuses a commit for the same files
   (`--no-overwrite-ignore`), which `git pull` does not do for ignored ones.

## Consequences

- The sandbox image of the previous bundle stays on disk until the next
  update, under an extra tag (`localhost/fleet-sandbox-held`).
- A commit the check cannot judge goes live as before this ADR, and what
  remains is the readiness gate and the rollback, which takes it back. A box
  without a systemd unit has no such gate.
- LLM providers left to the admin UI are a warning on the commit that does it
  and not on later ones.
- Without a systemd unit nothing says when the service became ready, so the
  update after a killed one takes the bundle in place as the one to go back to.
- Between a kill or power loss and the next update the previous release can be
  started on the new bundle.
- A rollback run by a release from before this ADR does not move the bundle.
- An update that points the service at the staged generic copy instead of the
  directory it loaded (#1655) notes that copy before it does. The env file is
  not pointed back; a rollback puts the previous generic bundle into the copy,
  from the old directory while that is unchanged, else from the previous binary.
- A Kubernetes install has no `update.sh` and is not covered: the bundle is
  part of an image there, and `helm rollback` returns to the earlier one.

## Alternatives considered

- **Pull first, check in place, move back on failure.** The running service
  re-reads the folder (hot reload, sandbox mounts), so it would see the commit.
- **`git worktree add` or `git archive`.** The first writes into the checkout's
  `.git`; both leave out local edits and untracked files, which the service
  loads.
- **The copy at the checkout's own path, in a private mount namespace.** It needs
  no path rewritten, but an unprivileged container refuses it, so the rewriting
  would be needed as the fallback anyway. And the check runs rootless Podman to
  ask about a runtime: started in there first, Podman's own long-lived process
  could keep the copy mounted for the service's later sandboxes.
- **Plain `validate-config`.** Its blocking list holds faults of the box.
- **Hold every commit the check does not approve.** A box whose variables come
  from its supervisor, or whose providers are in the admin UI, would stop
  getting bundle commits, for a fault that is not there.
