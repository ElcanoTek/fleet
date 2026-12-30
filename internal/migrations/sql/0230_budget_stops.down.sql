-- Undoes 0230: every budget goes back to stopping new tasks only, a held chat
-- input is an ordinary queued one again, and a slot a budget skipped keeps its
-- history row with no reason. Safe to run again.
DROP INDEX IF EXISTS sched.idx_task_iterations_created_by_key;
DROP INDEX IF EXISTS sched.idx_task_iterations_created_by;
DROP INDEX IF EXISTS chat.idx_turn_metrics_user_key;
DROP INDEX IF EXISTS chat.idx_chat_input_queue_budget_held;
ALTER TABLE chat.chat_input_queue DROP COLUMN IF EXISTS budget_held_until;
UPDATE sched.chat_schedule_runs SET reason = '' WHERE reason = 'budget';
ALTER TABLE sched.chat_schedule_runs DROP CONSTRAINT IF EXISTS chat_schedule_runs_reason_check;
ALTER TABLE sched.chat_schedule_runs ADD CONSTRAINT chat_schedule_runs_reason_check
    CHECK (reason IN ('', 'patrol_in_flight', 'approval_pending', 'queue_full'));
ALTER TABLE sched.budgets DROP COLUMN IF EXISTS stop_alert_at;
ALTER TABLE sched.budgets DROP COLUMN IF EXISTS stop_alert_window_start;
ALTER TABLE sched.budgets DROP COLUMN IF EXISTS stops;
