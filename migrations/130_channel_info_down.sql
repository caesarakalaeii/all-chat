-- All-Chat Migration 130 (down): channel-info editing (ADR-0095)
--
-- Reverses 130_channel_info.sql. Safe to run if either piece is absent.
--
-- With the gate row gone the gate cache fails closed, so the endpoints answer
-- "requires premium" until the row is re-seeded. Grants keep the column until it is
-- dropped; dropping it discards the per-moderator opt-ins, which is what a down
-- migration of an opt-in flag means.

BEGIN;

DELETE FROM feature_gates WHERE feature_key = 'channel_info';

ALTER TABLE overlay_moderators
    DROP COLUMN IF EXISTS channel_info;

COMMIT;
