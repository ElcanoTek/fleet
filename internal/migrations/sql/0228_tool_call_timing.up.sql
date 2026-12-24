-- 0228_tool_call_timing: the tool-call ledger can show which calls overlapped.
--
-- started_at was the TURN's start on every row, so a turn's calls all looked
-- simultaneous. New rows carry the call's own start there (still unix
-- seconds, which the index and the audit filter use), and:
--
--   started_at_ms    the same instant in unix milliseconds, because parallel
--                    calls overlap within a second. [started_at_ms,
--                    started_at_ms + duration_ms] is when the tool ran.
--   queue_wait_ms    how long the call waited before that: for the earlier
--                    calls of its step, and for its MCP server.
--   inner_tool_name  for a tool_call, the tool it ran.
--
-- NULL means not measured: the row predates this migration, or the call never
-- reached a tool. Nullable with no default, so the table is not rewritten.
ALTER TABLE chat.tool_call_log ADD COLUMN IF NOT EXISTS started_at_ms BIGINT;
ALTER TABLE chat.tool_call_log ADD COLUMN IF NOT EXISTS queue_wait_ms BIGINT;
ALTER TABLE chat.tool_call_log ADD COLUMN IF NOT EXISTS inner_tool_name TEXT;
