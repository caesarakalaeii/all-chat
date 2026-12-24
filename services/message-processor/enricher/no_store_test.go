// This file is part of All-Chat.
// Copyright (C) 2026 caesarakalaeii
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.

package enricher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/caesar/all-chat/services/message-processor/cache"
	"github.com/caesar/all-chat/services/message-processor/models"
)

// A chatter who objected to being recorded (ADR-0096) leaves nothing in any
// per-user cache and triggers no lookup about them, but keeps a username color.
func TestNoStoreChatterLeavesNoCacheEntry(t *testing.T) {
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rc.Close() })
	lookups := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		lookups++
		w.Write([]byte(`{"access_token":"t","data":[{"profile_image_url":"https://example/a.png"}]}`))
	}))
	t.Cleanup(srv.Close)

	avatars := NewAvatarEnricher(rc, "id", "secret", zap.NewNop())
	avatars.tokenURL, avatars.helixUsersURL = srv.URL, srv.URL
	pronouns := newPronounEnricherWithURL(rc, zap.NewNop(), srv.URL, nil)
	known := newTestEnricher(t, mr, noGradientDB(func(_, _ string) (string, *string, error) {
		return "viewer-1", ptr("#123456"), nil
	}))
	unknown := newTestEnricher(t, mr, noGradientDB(func(_, _ string) (string, *string, error) {
		return "", nil, pgx.ErrNoRows
	}))

	for _, platform := range []string{"twitch", "tiktok"} {
		for _, identity := range []*ViewerBadgeEnricher{known, unknown} {
			store := &mockEmoteCacheStore{getErr: cache.ErrCacheMiss}
			client := &mockEmoteServiceClient{emotes: []EmoteServiceEmote{{Code: "KEKW", Provider: "7tv", URL: "https://example"}}}
			msg := &models.UnifiedChatMessage{
				Platform:  platform,
				ChannelID: "channel",
				User:      models.UserInfo{ID: "42", Username: "objector", NoStore: true},
				Message:   models.MessageInfo{Text: "KEKW"},
				Metadata:  map[string]interface{}{},
			}
			if platform == "tiktok" {
				msg.User.AvatarURL = srv.URL + "/avatar.webp"
			}

			ctx := context.Background()
			for _, err := range []error{
				avatars.Enrich(ctx, msg),
				NewEnricher(client, store, zap.NewNop()).Enrich(ctx, msg),
				identity.Enrich(ctx, msg),
				pronouns.Enrich(ctx, msg, true),
			} {
				if err != nil {
					t.Fatal(err)
				}
			}

			if keys := mr.Keys(); len(keys) != 0 {
				t.Errorf("%s: cached %v, want nothing", platform, keys)
			}
			if store.userCalls != 0 || client.lastUserID != "" {
				t.Errorf("%s: emotes looked up per user (%d cache calls, id %q)", platform, store.userCalls, client.lastUserID)
			}
			if len(msg.Message.Emotes) != 1 {
				t.Errorf("%s: channel emotes missing", platform)
			}
			if msg.User.AutoColor == "" {
				t.Errorf("%s: no fallback color", platform)
			}
			if identity == known && msg.User.Color != "#123456" {
				t.Errorf("%s: color = %q, want the viewer's own", platform, msg.User.Color)
			}
		}
	}
	if lookups != 0 {
		t.Errorf("%d outbound lookups about the chatter, want 0", lookups)
	}
}
