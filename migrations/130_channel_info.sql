-- All-Chat Migration 130: channel-info editing (stream title/category, ADR-0095)
-- Migration: 130
--
-- Two independent things:
--
-- 1. Registers the 'channel_info' feature gate (ADR-0008) for switching stream title,
--    category and per-platform extras from the moderation view (ADR-0095). Seeded
--    is_premium=TRUE: the writes run with the STREAMER's credential, so the feature is
--    keyed on the overlay OWNER's entitlement, exactly like moderation/delegation.
--
-- 2. Adds overlay_moderators.channel_info: the per-grant opt-in that lets a delegated
--    moderator perform those writes. It is a separate COLUMN, deliberately not an entry
--    in `actions`: DelegatableActions feeds the moderator's OWN consent screen
--    (ModerationScopesForActions), and no platform offers a delegated channel-editing
--    scope — a moderator's own credential cannot perform this at all (ADR-0095).
--    Default FALSE = off, so a fresh grant never silently gains branding control.
--
-- IDEMPOTENCY: every service runs the full migration set on each pod restart, hence
-- IF NOT EXISTS / ON CONFLICT DO NOTHING (the row's flags are owned by the admin
-- toggle thereafter and must not be reset by a re-run).

BEGIN;

INSERT INTO feature_gates (feature_key, is_premium, description)
VALUES (
    'channel_info',
    TRUE,
    'Switching stream title, category and more from the moderation view (ADR-0095) — runs with the streamer''s own credential, so keyed on the overlay OWNER''s entitlement'
)
ON CONFLICT (feature_key) DO NOTHING;

ALTER TABLE overlay_moderators
    ADD COLUMN IF NOT EXISTS channel_info BOOLEAN NOT NULL DEFAULT FALSE;

COMMENT ON COLUMN overlay_moderators.channel_info IS
    'Per-grant opt-in for stream-info editing (ADR-0095). The moderator performs the platform write with the STREAMER''s stored credential — no platform offers a delegated channel-editing scope — so this flag is All-Chat''s only per-moderator authority for it. Deliberately NOT in actions: it must never reach the moderator''s own consent screen. Default FALSE.';

COMMIT;
