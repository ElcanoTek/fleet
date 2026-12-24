# MCP concurrency and warm connector processes

How many calls one MCP server handles at once, how a run connects to its
servers, and how long a chat's connector processes live. The security decision
behind warm processes is
[ADR-0131](adr/0131-a-conversation-may-lease-its-connector-processes.md).

## HTTP servers: calls overlap

A call to an HTTP MCP server used to hold that server's lock for its whole
length, so four one-second calls took four seconds. Calls now hold the lock
**shared**. A reload or close takes it **exclusively**: it waits for the calls
in flight, and calls that arrive after it wait behind it. Waiting always
respects the caller's context, and a call that gives up while waiting is
reported as not sent.

There is no manifest key for this and no limit per server beyond the run's own.

## stdio servers: `max_concurrent_calls`

A stdio server is sent up to **four calls at once** by default. Its manifest
entry can change the number, or opt out with `1`:

```yaml
mcp_servers:
  - name: reports_mcp
    command: python3
    args: ["mcp/reports.py"]
    max_concurrent_calls: 1   # 1-16; absent = 4; 1 = one call at a time
```

- JSON-RPC lets a client send a request before the last one is answered, so a
  server that handles one request at a time still works: the others wait in its
  input. It gains nothing, though, and a waiting call's time limit is already
  running. Declare `1` for such a server when its calls are slow.
- Declare `1` for a server that starts calls in parallel but is not safe to (it
  shares state between calls without a lock, for example).
- `1` keeps the old transport exactly: one call at a time, the process replaced
  when a call is cancelled, and stderr attributed to the call.
- A reload treats an omitted key and `4` as the same server. Changing either to
  `1`, or back, restarts it.
- Allowed values are 1 to 16. Anything else, or the key on an HTTP server, fails
  the manifest load, so `fleet validate-config` reports it.
- Named-account variants inherit it; each variant is its own process with its
  own limit. An Agent Plugin server cannot set it, so it always has the default.
- A bundle can use the key only once a fleet that knows it is deployed. Older
  releases reject the manifest.

Unless the value is 1, one reader matches each answer to its call by JSON-RPC id,
in whatever order answers arrive.

- **A cancelled call** sends `notifications/cancelled` and stops waiting. The
  other calls go on, and the late answer is dropped. The call keeps counting
  against the limit until that answer arrives or the process is replaced,
  because the server may still be working on it. A server that never answers a
  cancelled call therefore has one place fewer until the next call finds no
  other in flight, or every place is taken this way: fleet then restarts it.
- **A crash** or a closed stdout fails every call in flight. A call that had been
  sent is reported as *outcome unknown* and never sent again by fleet. The
  process is restarted once, however many calls saw it die.
- **stderr** is logged for the connector (scrubbed as before) but with no
  conversation or turn id: with several calls running there is no telling which
  one wrote a line. A server set to `1` keeps its per-call attribution.

## Scheduled runs connect concurrently

A scheduled run used to connect to its servers one by one, so that they could
share one retry allowance. First attempts are now concurrent, as in chat.
Servers whose attempt failed in a way worth retrying are then retried **one at a
time, in selection order**, so the allowance is spent as before. The tool list
keeps its selection order whatever finishes first, which keeps prompt caching
stable.

## Warm processes for a conversation

Every chat turn used to start its stdio connectors cold and kill them at the
end. The broker now keeps them for the conversation's next turn.

| Variable | Default | Meaning |
|---|---|---|
| `FLEET_MCP_LEASE_IDLE_SECONDS` | `300` | How long a process stays warm after a turn. `0` turns this off. |
| `FLEET_MCP_LEASE_MAX_SERVERS` | `24` | Most stdio connector processes chat turns keep, in use and warm together. `0` turns this off. |

A process is reused only by a scope with the same conversation, user, workspace,
server and account, credentials and command line, and bundle generation. It is
held by one scope at a time; a second scope open at the same moment starts its
own.

A warm process ends when:

- it has been idle for the limit above;
- room is needed, least recently used first. A process **in use** is never ended
  for this, so many chats at once can exceed the limit until their turns end;
- the bundle is reloaded, or the server's credentials change;
- its conversation is deleted;
- it died, still has an abandoned call, or does not answer a ping within a
  second when the next turn wants it.

**Permissions are not kept.** Each turn's authorizer is built fresh from the
bundle and that turn's policy, and checks every call.

### What a connector author should know

State a server keeps in memory now lasts from one turn to the next **within one
conversation**. A server that must start clean every turn needs these variables
set to `0`; there is no per-server switch.

### Not covered

- Scheduled runs, approved cards and hosted (remote) connectors start as before.
- In-process mode without the broker is unchanged.
- A deployment's memory use can rise between turns, by up to the limit's number
  of idle connector processes. It is the start-up cost of each turn that falls.
