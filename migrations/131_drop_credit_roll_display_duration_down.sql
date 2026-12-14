-- Migration: 131_drop_credit_roll_display_duration (down)
-- Description: Restore the credit roll's display duration with its old default.

ALTER TABLE credit_roll_configs
    ADD COLUMN IF NOT EXISTS display_duration_seconds INTEGER DEFAULT 120;
