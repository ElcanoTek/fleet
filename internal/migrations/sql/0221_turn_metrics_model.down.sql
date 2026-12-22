-- Undoes 0221: the per-turn model goes, and the usage report names a chat
-- turn's model by its conversation's current model again. Safe to run again.
ALTER TABLE chat.turn_metrics DROP COLUMN IF EXISTS model;
