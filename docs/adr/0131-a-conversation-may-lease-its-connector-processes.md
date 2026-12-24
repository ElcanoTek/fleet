# ADR-0131: A conversation may lease its connector processes between turns

- **Status:** Accepted
- **Date:** 2026-12-24
- **Deciders:** fleet maintainers
- **Relates to:** [ADR-0042](0042-child-side-mcp-scope-authorization.md),
  [ADR-0087](0087-interactive-mcp-scopes-carry-the-signed-in-user.md)
- **Design note:** [`MCP-CONCURRENCY.md`](../MCP-CONCURRENCY.md)

## Context

Each chat turn opens its own broker scope, which started every selected stdio
connector and killed it at the end. That isolation was simple, but each turn
paid the start-up time and memory again. A connector process holds one account's
credentials and one person's identity in its environment, so keeping it longer
is a security decision.

## Decision

The credential-owning child may keep a chat scope's stdio processes for the
**same conversation's** next turn.

- **The key is everything the process can reach**: conversation, user,
  workspace, server and account, a SHA-256 of the whole spawn definition
  (command, arguments, directory, resolved environment), and the bundle
  generation. A process is never shared across users or conversations. The
  digest stays in the child's memory and is not logged.
- **A lease is exclusive.** One scope holds a process at a time.
- **A process is leased, never a permission.** ADR-0042 is unchanged: every
  scope builds a new authorizer from the child's own bundle and the turn's
  policy, and every call passes it. The conversation id the parent sends selects
  a process and authorizes nothing.
- **Only chat turns.** A scope with a task id or a remote overlay that carries a
  conversation id is refused. Approved cards send none.
- **It ends** on idle timeout, least-recently-used eviction at a cap, reload,
  credential change, conversation deletion, crash or failed health check, and
  broker shutdown.
- **On by default**, bounded by `FLEET_MCP_LEASE_IDLE_SECONDS` (300) and
  `FLEET_MCP_LEASE_MAX_SERVERS` (24); `0` in either turns it off.

## Consequences

- A turn that follows another within the idle time does not start its connectors.
- A connector's in-memory state can now outlive a turn, inside one conversation.
- Credentials stay in a connector process's environment for up to the idle time
  after a turn, on the host side, where the broker holds them already.
- The cap limits warm processes, not demand: turns running at once may exceed it.

## Alternatives considered

- **One shared process per server.** Cheaper, but it would mix users' identities
  and workspaces in one environment.
- **Keeping the whole scope open.** It would keep the first turn's authorizer,
  so a permission removed between turns would still hold.
