-- 0226_reasoning_tokens: the spend records keep a turn's or run's hidden
-- reasoning tokens.
--
-- Providers report how much of a completion was hidden thinking, and fleet
-- parsed it and dropped it, so a 300K-token completion could not be told apart
-- from a 300K-token answer. reasoning_tokens is that count. It is a SUBSET of
-- completion_tokens on the same row, never an addition to it.
--
-- NULL means the row predates this migration (not measured); a new row always
-- writes a number, 0 when the provider reported none. Nullable with no default,
-- so neither table is rewritten.
ALTER TABLE chat.turn_metrics ADD COLUMN IF NOT EXISTS reasoning_tokens BIGINT;
ALTER TABLE sched.task_iterations ADD COLUMN IF NOT EXISTS reasoning_tokens BIGINT;
