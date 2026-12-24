-- 0225_auto_save_preferences_default_on: default auto_save_preferences to TRUE
-- (with inline Undo in chat; ADR-0128). Existing rows keep their explicit value.
ALTER TABLE chat.user_memory_prefs
    ALTER COLUMN auto_save_preferences SET DEFAULT TRUE;
