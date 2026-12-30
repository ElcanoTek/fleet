-- 0230_patrol_run_results: what became of a patrol run, not only that it was
-- delivered (docs/PATROL-ALERTS.md).
--
-- sched.chat_schedule_runs records a fire when its turn is queued.
-- chat_schedule_run_results records how that turn ended, one row per queued
-- run, keyed by the input the run was queued as. It is its own table because
-- the two writes race: the scheduler settles the fire (its run row) while the
-- chat side may already be running, or have finished, the turn. A run with no
-- row here is one from before this migration, or one that never started.
--
--   result  running while the turn runs; waiting while it is back in the queue
--           because it could not start; then succeeded, problem (the turn
--           finished, but a connector it uses was left out), failed, stopped
--           (a person pressed Stop) or interrupted (the server restarted)
--   cause   why, one of models.PatrolCause*; '' when there is nothing to say
--   detail  the names of the connectors a problem is about, never the
--           provider's own text
--   alert   the alert this run raised: '' for none
--   start_failed_seconds  how long the run has been failing to start, without
--           the time it waited for an agent slot or behind another turn
CREATE TABLE IF NOT EXISTS sched.chat_schedule_run_results (
    input_id     TEXT PRIMARY KEY,
    schedule_id  TEXT NOT NULL REFERENCES sched.chat_schedules(id) ON DELETE CASCADE,
    trigger_kind TEXT NOT NULL
        CONSTRAINT chat_schedule_run_results_trigger_check
        CHECK (trigger_kind IN ('schedule', 'manual')),
    turn_id      TEXT NOT NULL DEFAULT '',
    result       TEXT NOT NULL
        CONSTRAINT chat_schedule_run_results_result_check
        CHECK (result IN ('running', 'waiting', 'succeeded', 'problem', 'failed', 'stopped', 'interrupted')),
    cause        TEXT NOT NULL DEFAULT '',
    detail       TEXT NOT NULL DEFAULT '',
    alert        TEXT NOT NULL DEFAULT ''
        CONSTRAINT chat_schedule_run_results_alert_check
        CHECK (alert IN ('', 'problem', 'failure', 'paused')),
    start_failed_seconds BIGINT NOT NULL DEFAULT 0,
    started_at   BIGINT NOT NULL,
    finished_at  BIGINT
);
CREATE INDEX IF NOT EXISTS idx_chat_schedule_run_results_schedule
    ON sched.chat_schedule_run_results (schedule_id, started_at DESC);
-- The boot pass that closes the runs a restart cut off.
CREATE INDEX IF NOT EXISTS idx_chat_schedule_run_results_running
    ON sched.chat_schedule_run_results (input_id)
    WHERE result = 'running';

-- The schedule's own summary: how its last run that says something ended
-- (last_*), the failed scheduled runs in a row (failure_streak, of which
-- failure_streak_lasting were not temporary, since failure_streak_since),
-- what its person has been told in this streak (alert_level: 0 nothing, 1 a
-- problem, 2 a failure, 3 the pause) and whether they have looked
-- (alert_unseen), and why fleet paused it (pause_reason, '' when a person
-- did).
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS last_result TEXT NOT NULL DEFAULT '';
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS last_cause TEXT NOT NULL DEFAULT '';
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS last_detail TEXT NOT NULL DEFAULT '';
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS last_result_at BIGINT;
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS failure_streak INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS failure_streak_lasting INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS failure_streak_since BIGINT;
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS alert_level INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS alert_unseen BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS pause_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE sched.chat_schedules ADD COLUMN IF NOT EXISTS pause_cause TEXT NOT NULL DEFAULT '';

-- Settings → General → Patrol alerts: turns the browser and email alerts off
-- for one person. What the app itself shows stays.
ALTER TABLE chat.user_approval_alert_prefs
    ADD COLUMN IF NOT EXISTS patrol_alerts_muted BOOLEAN NOT NULL DEFAULT FALSE;
