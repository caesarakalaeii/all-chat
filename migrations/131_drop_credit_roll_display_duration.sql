-- Migration: 131_drop_credit_roll_display_duration
-- Description: The credit roll no longer has a minimum cycle length.
--   display_duration_seconds made a short roll hold its last screen until the
--   duration was up (default 120 s), so streamers saw it stand still for
--   minutes before it started over. The roll now restarts after one pass plus
--   restart_delay_seconds (migration 124), and nothing reads this column.
--
-- Idempotent: the migration runner re-applies every migration on each pod start.

ALTER TABLE credit_roll_configs
    DROP COLUMN IF EXISTS display_duration_seconds;
