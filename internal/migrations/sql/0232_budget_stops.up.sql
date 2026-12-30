-- 0232_budget_stops: a budget says what its hard limit stops
-- (docs/BUDGETS.md).
--
--   stops  new_tasks   only the creation of new tasks is refused
--          everything  new chat turns, patrol and timer slots, the next run
--                      of a recurring task and the runs other work starts are
--                      refused too
--
-- Every budget that exists when this runs keeps what it did (new_tasks); the
-- application writes everything for a new one. stop_alert_* is the marker of
-- the one message a window sends its person when work of theirs was held
-- while nobody was watching, as soft_alert_* is for the soft limit.
ALTER TABLE sched.budgets ADD COLUMN IF NOT EXISTS stops TEXT NOT NULL DEFAULT 'new_tasks'
    CONSTRAINT budgets_stops_check CHECK (stops IN ('new_tasks', 'everything'));
ALTER TABLE sched.budgets ADD COLUMN IF NOT EXISTS stop_alert_window_start TIMESTAMPTZ;
ALTER TABLE sched.budgets ADD COLUMN IF NOT EXISTS stop_alert_at TIMESTAMPTZ;

-- A skipped patrol slot can now say the budget skipped it.
ALTER TABLE sched.chat_schedule_runs DROP CONSTRAINT IF EXISTS chat_schedule_runs_reason_check;
ALTER TABLE sched.chat_schedule_runs ADD CONSTRAINT chat_schedule_runs_reason_check
    CHECK (reason IN ('', 'patrol_in_flight', 'approval_pending', 'queue_full', 'budget'));

-- A queued chat input a budget holds: the time (Unix seconds) its window ends,
-- NULL when nothing holds it. The row stays queued and in its place; it is not
-- claimed until fleet finds the budget open again and sets this to 0, which
-- marks a released row that has not run yet.
ALTER TABLE chat.chat_input_queue ADD COLUMN IF NOT EXISTS budget_held_until BIGINT;
CREATE INDEX IF NOT EXISTS idx_chat_input_queue_budget_held
    ON chat.chat_input_queue (user_email, position)
    WHERE state = 'queued' AND budget_held_until IS NOT NULL;

-- A budget with "everything" is checked at every chat message, so one
-- person's or key's spend in a window is read by index instead of by
-- aggregating everyone's. The turn_metrics key is the form a budget names an
-- account in: rows can hold an email in other capitals.
CREATE INDEX IF NOT EXISTS idx_turn_metrics_user_key
    ON chat.turn_metrics (lower(btrim(user_email)), completed_at)
    INCLUDE (cost_usd, prompt_tokens, completion_tokens);
CREATE INDEX IF NOT EXISTS idx_task_iterations_created_by
    ON sched.task_iterations (created_by, started_at);
CREATE INDEX IF NOT EXISTS idx_task_iterations_created_by_key
    ON sched.task_iterations (created_by_key_id, started_at)
    WHERE created_by_key_id IS NOT NULL;
