-- Undoes 0230: the results, the streaks and the mute go; every schedule and
-- its run history stay (a patrol fleet paused stays paused). Safe to run
-- again.
ALTER TABLE chat.user_approval_alert_prefs DROP COLUMN IF EXISTS patrol_alerts_muted;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS pause_cause;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS pause_reason;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS alert_unseen;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS alert_level;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS failure_streak_since;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS failure_streak_lasting;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS failure_streak;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS last_result_at;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS last_detail;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS last_cause;
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS last_result;
DROP TABLE IF EXISTS sched.chat_schedule_run_results;
