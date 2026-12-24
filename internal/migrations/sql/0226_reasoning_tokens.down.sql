-- Undoes 0226: the per-turn and per-iteration reasoning counts go; every spend
-- row stays. Safe to run again.
ALTER TABLE sched.task_iterations DROP COLUMN IF EXISTS reasoning_tokens;
ALTER TABLE chat.turn_metrics DROP COLUMN IF EXISTS reasoning_tokens;
