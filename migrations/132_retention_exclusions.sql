-- Migration: 132_retention_exclusions
-- Description: Platform accounts whose owner objected to being recorded
--   (Art. 21 GDPR, ADR-0096). alert-processor, message-processor and
--   engagement-service load this table and skip their writes for a listed
--   account; retention-sweeper deletes alert_events that exist already.
--
--   exclude_engagement = FALSE limits the exclusion to the alert log and the
--   leaderboards, for someone who still wants votes and points by chat.
--
--   No foreign keys: a listed account usually has no row anywhere else, and the
--   objection must outlive an account or viewer deletion.
--
-- Idempotent: the migration runner re-applies every migration on each pod start.

CREATE TABLE IF NOT EXISTS retention_exclusions (
    platform           VARCHAR(20)  NOT NULL,
    platform_user_id   VARCHAR(255) NOT NULL,
    exclude_engagement BOOLEAN      NOT NULL DEFAULT TRUE,
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    PRIMARY KEY (platform, platform_user_id)
);
