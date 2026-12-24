-- Undoes 0227: every patrol goes back to one behaviour. Safe to run again.
ALTER TABLE sched.chat_schedules DROP COLUMN IF EXISTS full_history;
