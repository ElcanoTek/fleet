# Ordered parallel tool calls

## Why

A model often makes several tool calls in one step. Bundles list the MCP tools
that are safe to overlap in `agent_policy.parallel_safe_tools`, but most MCP
tools are reached through the `tool_call` bridge
([TOOL-DISCLOSURE.md](TOOL-DISCLOSURE.md)), which was itself a serial tool. So
those declarations did nothing, and a step's reads ran one after another.

Marking the bridge parallel is not enough, and would be wrong. Fantasy starts
parallel calls on goroutines but does not make a later serial call wait for
them: a download and the `run_python` that reads the file could overlap, and two
writes through the bridge could swap places.

## What shipped

`toolOrder` (`internal/agentcore/tool_order.go`) gives every call of a step a
ticket in the order the model made it, before any of them is dispatched. The
outermost dispatch wrapper waits for its turn before the tool starts:

- a **parallel-safe** call waits only for earlier **unsafe** calls;
- an **unsafe** call waits for **every** earlier call, and every later call
  waits for it.

So `read read write write read` runs the first two reads together, then each
write alone and in order, then the last read. This covers native tools too.

A call is safe only when the tool it **really** runs is. For `tool_call` that is
the inner tool, resolved by the same function that dispatches it. It must be
declared parallel-safe (`parallel_safe_tools` for an MCP tool, the `Parallel`
flag for a native one), and must not be a critical or approval-gated tool. A
name that does not resolve, or arguments that do not parse, are unsafe.

## What cannot go wrong

- **A panic** releases the ticket: the release is deferred around the tool.
- **A cancelled call** stops waiting at once and is refused as not run; the
  calls behind it are not held up by it, but still wait for whatever is running.
- **More parallel calls than workers.** Fantasy runs five parallel calls at a
  time and dispatches in ticket order, so the lowest unfinished ticket always
  has a worker and nothing left to wait for.
- **A call that never runs** (invalid input, provider-executed) takes no ticket,
  or gives it up when its result is reported.

## Limits

- Order is kept within one step of one run. Steps were already sequential, and
  two conversations are independent.
- Overlap on one MCP server also needs the server to allow it: see
  [MCP-CONCURRENCY.md](MCP-CONCURRENCY.md).
- A tool wrongly listed in `parallel_safe_tools` can now overlap through the
  bridge, as it already could when called directly. That list is the bundle's
  promise.

Waits are visible per call as `queue_wait_ms` ([TOOL-TIMING.md](TOOL-TIMING.md)).
