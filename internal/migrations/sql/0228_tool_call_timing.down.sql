-- Undoes 0228: the per-call timing detail goes; every ledger row stays. Safe to
-- run again.
ALTER TABLE chat.tool_call_log DROP COLUMN IF EXISTS inner_tool_name;
ALTER TABLE chat.tool_call_log DROP COLUMN IF EXISTS queue_wait_ms;
ALTER TABLE chat.tool_call_log DROP COLUMN IF EXISTS started_at_ms;
