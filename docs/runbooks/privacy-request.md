# Handle a privacy request from a chatter

For people without an All-Chat account who ask what we store, want it deleted, or object to
being recorded. Account holders and signed-in viewers can delete their data themselves
(ADR-0088). We have one month to answer (Art. 12(3) GDPR).

Never put the person's username or IDs in an issue, a pull request or a commit.

## 1. Check who is asking

Before excluding or deleting, have them prove that they control the account, for example by
adding a word we choose to their channel bio. Compare the platform user ID with the one the
platform reports for that username: the exclusion works on the ID.

## 2. Exclude first, then delete

If they object to being recorded, insert the exclusion (ADR-0096) and wait two minutes, so
that every service has loaded it before you delete.

```sql
INSERT INTO retention_exclusions (platform, platform_user_id) VALUES ('twitch', '<id>');
```

Set `exclude_engagement` to `FALSE` if they want to keep votes and points by chat.

## 3. Find what we hold

```sql
SELECT 'alerts', count(*) FROM alert_events WHERE platform = 'twitch' AND user_id = '<id>'
UNION ALL SELECT 'viewer', count(*) FROM viewer_platform_identities WHERE platform = 'twitch' AND platform_user_id = '<id>'
UNION ALL SELECT 'session', count(*) FROM viewer_sessions WHERE platform = 'twitch' AND platform_user_id = '<id>'
UNION ALL SELECT 'moderation', count(*) FROM moderation_actions WHERE platform = 'twitch' AND target_user_id = '<id>'
UNION ALL SELECT 'ban', count(*) FROM banned_platform_ids WHERE platform = 'twitch' AND platform_id = '<id>';
```

A `session` means they have signed in; tell them what deleting it affects. The moderation log
and bans stay (Section 6 of the privacy policy). Logs and traces expire after 7 days and
backups after at most 60.

## 4. Delete

The retention sweeper deletes the alerts of an excluded account within 15 minutes. Without an
exclusion, delete them by hand. Deleting the viewer takes votes, predictions, points and every
other platform linked to that viewer with it:

```sql
BEGIN;
DELETE FROM alert_events WHERE platform = 'twitch' AND user_id = '<id>';
DELETE FROM viewer_sessions WHERE platform = 'twitch' AND platform_user_id = '<id>';
DELETE FROM viewers WHERE id IN (SELECT viewer_id FROM viewer_platform_identities
  WHERE platform = 'twitch' AND platform_user_id = '<id>');
COMMIT;
```

Leaderboards live in Redis. Run this in the shell of the Redis master:

```sh
M='twitch:<id>'
for P in 'overlay:*:leaderboard:*' 'session:leaderboard:*'; do
  redis-cli --scan --pattern "$P" | while read -r K; do
    case "$(redis-cli type "$K")" in
      zset) redis-cli zrem "$K" "$M" ;;
      hash) redis-cli hdel "$K" "$M" ;;
    esac
  done
done
```

Avatar, pronoun, emote and identity caches expire by themselves, at the latest 48 hours after
the exclusion took effect. `session:event:*` (full raid and mystery gift messages) expires after 48 hours.
