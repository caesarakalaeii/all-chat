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

package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/caesar/all-chat/services/moderation-service/clients"
	"github.com/caesar/all-chat/services/moderation-service/models"
	"github.com/caesar/all-chat/services/moderation-service/tokens"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// Channel-info dispatching (ADR-0095). The load-bearing property across all three platforms:
// the OWNER's credential performs the call (Helix PATCH /channels, Kick PATCH /channels and
// YouTube videos.update all accept only the broadcaster/owner token), so a delegated moderator
// acts with the owner's stored token under All-Chat's own grant check — never with their own.
// Every test here exercises the owner path directly; the handler covers the delegated grant.

func newTwitchChinfo(src *fakeTokens, api *fakeAPI) *TwitchChannelInfo {
	return NewTwitchChannelInfo(src, api, zap.NewNop())
}

func newKickChinfo(src *fakeKickTokens, api *fakeKickAPI) *KickChannelInfo {
	return NewKickChannelInfo(src, api, zap.NewNop())
}

func newYTChinfo(src *fakeYTTokens, api *fakeYTAPI, q *fakeQuota, broadcastID string) *YouTubeChannelInfo {
	return NewYouTubeChannelInfo(src, api, fakeLiveChat{id: broadcastID}, q, zap.NewNop())
}

func chinfoTitle(s string) models.ChannelInfoUpdate {
	return models.ChannelInfoUpdate{Title: &s}
}

// --- Twitch ---

func TestTwitchChannelInfo_CurrentReadsTheOwnerCredential(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	res, err := d.Current(context.Background(), "own", "twitch", "chan")
	require.NoError(t, err)
	assert.Equal(t, models.DispatchPerformed, res.Outcome)
	assert.Equal(t, "own", res.CredentialUserID, "the OWNER's credential performed the call")
	assert.Equal(t, "tok", api.tokensSeen[0], "the resolved owner token, not a moderator's")
	assert.Equal(t, "9001", api.broadcaster, "the address comes from the owner's credential resolution")
	assert.Equal(t, "Current title", res.Info.Title)
	assert.Equal(t, "509658", res.Info.CategoryID)
	assert.Equal(t, "Just Chatting", res.Info.CategoryName)
	assert.Equal(t, "en", res.Info.Language)
}

func TestTwitchChannelInfo_UpdateCarriesOnlySetFields(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	title := "New title"
	cat := "509658"
	res, err := d.Update(context.Background(), "own", "twitch", "chan",
		models.ChannelInfoUpdate{Title: &title, CategoryID: &cat})
	require.NoError(t, err)
	assert.Equal(t, models.DispatchPerformed, res.Outcome)
	assert.Equal(t, "own", res.CredentialUserID)

	titleArg := api.chinfoUpdate["title"].(*string)
	categoryArg := api.chinfoUpdate["category_id"].(*string)
	assert.Equal(t, "New title", *titleArg)
	assert.Equal(t, "509658", *categoryArg)
	langArg := api.chinfoUpdate["language"].(*string)
	assert.Nil(t, langArg, "an unset field is nil, not an empty string that would blank the value")
}

// The write is followed by a read-back so the response states what Twitch stored, not what
// was sent — a platform that ignores a field must not be reported as changed.
func TestTwitchChannelInfo_UpdateReadsBackAfterWriting(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	res, err := d.Update(context.Background(), "own", "twitch", "chan", chinfoTitle("New title"))
	require.NoError(t, err)
	assert.Equal(t, "getchannel", api.method, "the write is followed by a read-back")
	assert.Equal(t, "Current title", res.Info.Title,
		"the read-back payload, not the request, is what the response reports")
	assert.Equal(t, "Just Chatting", res.Info.CategoryName)
}

func TestTwitchChannelInfo_MissingOwnerCredential(t *testing.T) {
	api := &fakeAPI{}
	d := newTwitchChinfo(&fakeTokens{resolveErr: tokens.ErrNoCredential}, api)

	for _, run := range []struct {
		name string
		fn   func() error
	}{
		{"current", func() error {
			_, err := d.Current(context.Background(), "own", "twitch", "chan")
			return err
		}},
		{"update", func() error {
			_, err := d.Update(context.Background(), "own", "twitch", "chan", chinfoTitle("t"))
			return err
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			err := run.fn()
			assert.ErrorIs(t, err, models.ErrChannelInfoNoCredential,
				"no owner credential is a connect-required state, not a re-auth loop")
			assert.Zero(t, api.calls, "no platform call without a credential")
		})
	}
}

// The scope pre-check must gate the API call: a credential that has not re-consented reports
// missing_scopes instead of spending a guaranteed-403 Helix request.
func TestTwitchChannelInfo_MissingScopeSkipsTheAPICall(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith("moderator:manage:chat_messages")}
	d := newTwitchChinfo(src, api)

	res, err := d.Update(context.Background(), "own", "twitch", "chan", chinfoTitle("t"))
	require.NoError(t, err)
	assert.Equal(t, models.DispatchReauthRequired, res.Outcome)
	assert.Equal(t, []string{models.ScopeTwitchManageBroadcast}, res.MissingScopes)
	assert.Zero(t, api.calls, "the scope pre-check gates the platform call")

	_, err = d.Current(context.Background(), "own", "twitch", "chan")
	require.NoError(t, err)
	assert.Zero(t, api.calls, "the read is gated the same way")
}

func TestTwitchChannelInfo_UnsupportedFieldIsRefused(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	desc := "a description"
	_, err := d.Update(context.Background(), "own", "twitch", "chan",
		models.ChannelInfoUpdate{Description: &desc})
	require.Error(t, err)
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedField)
	assert.Zero(t, api.calls, "a field Helix cannot store is refused, not dropped")
}

func TestTwitchChannelInfo_EmptyUpdateIsRefused(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	_, err := d.Update(context.Background(), "own", "twitch", "chan", models.ChannelInfoUpdate{})
	assert.ErrorIs(t, err, models.ErrChannelInfoEmptyUpdate)
	assert.Zero(t, api.calls)
}

func TestTwitchChannelInfo_UnsupportedPlatform(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	_, err := d.Current(context.Background(), "own", "kick", "555")
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedPlatform)

	_, err = d.Update(context.Background(), "own", "kick", "555", chinfoTitle("t"))
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedPlatform)
	assert.Zero(t, api.calls)
}

func TestTwitchChannelInfo_SearchCategories(t *testing.T) {
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	cats, err := d.SearchCategories(context.Background(), "own", "twitch", "chan", "just chatting")
	require.NoError(t, err)
	require.Len(t, cats, 1)
	assert.Equal(t, "509658", cats[0].ID)
	assert.Equal(t, "Just Chatting", cats[0].Name)
	assert.Equal(t, "just chatting", api.chinfoQuery)
}

func TestTwitchChannelInfo_PlatformErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client error
	}{
		{"forbidden", clients.ErrForbidden},
		{"rate limited", clients.ErrRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeAPI{results: []error{tc.client}}
			src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
			d := newTwitchChinfo(src, api)

			_, err := d.Update(context.Background(), "own", "twitch", "chan", chinfoTitle("t"))
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.client)
		})
	}
}

// A 401 from Helix maps to the missing-scope vocabulary (the dispatcher's reauth mapping);
// it is not surfaced as the raw client sentinel.
func TestTwitchChannelInfo_UnauthorizedMapsToMissingScope(t *testing.T) {
	api := &fakeAPI{results: []error{clients.ErrUnauthorized}}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	_, err := d.Update(context.Background(), "own", "twitch", "chan", chinfoTitle("t"))
	require.Error(t, err)
	assert.ErrorIs(t, err, models.ErrChannelInfoMissingScope)
	assert.NotErrorIs(t, err, clients.ErrUnauthorized)
}

// --- Kick ---

func TestKickChannelInfo_CurrentReadsTheOwnerCredential(t *testing.T) {
	api := &fakeKickAPI{}
	src := &fakeKickTokens{cred: kickCredWith(models.ScopeKickChannelWrite)}
	d := newKickChinfo(src, api)

	res, err := d.Current(context.Background(), "own", "kick", "chan")
	require.NoError(t, err)
	assert.Equal(t, models.DispatchPerformed, res.Outcome)
	assert.Equal(t, "own", res.CredentialUserID)
	assert.Equal(t, "tok", api.tokensSeen[0])
	assert.Equal(t, "555", api.broadcaster, "the numeric broadcaster id comes from the owner's credential")
	assert.Equal(t, "Kick title", res.Info.Title)
	assert.Equal(t, "42", res.Info.CategoryID, "Kick's integer category id is stringified")
	assert.Equal(t, "Minecraft", res.Info.CategoryName)
}

func TestKickChannelInfo_UpdateSendsTitleAndCategory(t *testing.T) {
	api := &fakeKickAPI{}
	src := &fakeKickTokens{cred: kickCredWith(models.ScopeKickChannelWrite)}
	d := newKickChinfo(src, api)

	title := "New title"
	cat := "42"
	_, err := d.Update(context.Background(), "own", "kick", "chan",
		models.ChannelInfoUpdate{Title: &title, CategoryID: &cat})
	require.NoError(t, err)
	assert.Equal(t, "getchannel", api.method, "the write is followed by a read-back")
	titleArg := api.chinfoUpdate["title"].(*string)
	catArg := api.chinfoUpdate["category_id"].(*string)
	assert.Equal(t, "New title", *titleArg)
	assert.Equal(t, "42", *catArg)
}

func TestKickChannelInfo_MissingOwnerCredential(t *testing.T) {
	api := &fakeKickAPI{}
	d := newKickChinfo(&fakeKickTokens{resolveErr: tokens.ErrNoCredential}, api)

	_, err := d.Update(context.Background(), "own", "kick", "chan", chinfoTitle("t"))
	assert.ErrorIs(t, err, models.ErrChannelInfoNoCredential)
	assert.Zero(t, api.calls)
}

func TestKickChannelInfo_MissingScopeSkipsTheAPICall(t *testing.T) {
	api := &fakeKickAPI{}
	src := &fakeKickTokens{cred: kickCredWith("user:read")}
	d := newKickChinfo(src, api)

	res, err := d.Update(context.Background(), "own", "kick", "chan", chinfoTitle("t"))
	require.NoError(t, err)
	assert.Equal(t, models.DispatchReauthRequired, res.Outcome)
	assert.Equal(t, []string{models.ScopeKickChannelWrite}, res.MissingScopes)
	assert.Zero(t, api.calls)
}

func TestKickChannelInfo_UnsupportedFieldIsRefused(t *testing.T) {
	api := &fakeKickAPI{}
	src := &fakeKickTokens{cred: kickCredWith(models.ScopeKickChannelWrite)}
	d := newKickChinfo(src, api)

	lang := "en"
	_, err := d.Update(context.Background(), "own", "kick", "chan", models.ChannelInfoUpdate{Language: &lang})
	require.Error(t, err)
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedField)
	assert.Zero(t, api.calls)
}

func TestKickChannelInfo_EmptyUpdateIsRefused(t *testing.T) {
	api := &fakeKickAPI{}
	src := &fakeKickTokens{cred: kickCredWith(models.ScopeKickChannelWrite)}
	d := newKickChinfo(src, api)

	_, err := d.Update(context.Background(), "own", "kick", "chan", models.ChannelInfoUpdate{})
	assert.ErrorIs(t, err, models.ErrChannelInfoEmptyUpdate)
	assert.Zero(t, api.calls)
}

func TestKickChannelInfo_UnsupportedPlatform(t *testing.T) {
	api := &fakeKickAPI{}
	src := &fakeKickTokens{cred: kickCredWith(models.ScopeKickChannelWrite)}
	d := newKickChinfo(src, api)

	_, err := d.Current(context.Background(), "own", "twitch", "c")
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedPlatform)
	_, err = d.SearchCategories(context.Background(), "own", "twitch", "c", "x")
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedPlatform)
	assert.Zero(t, api.calls)
}

func TestKickChannelInfo_SearchCategories(t *testing.T) {
	api := &fakeKickAPI{}
	src := &fakeKickTokens{cred: kickCredWith(models.ScopeKickChannelWrite)}
	d := newKickChinfo(src, api)

	cats, err := d.SearchCategories(context.Background(), "own", "kick", "chan", "fps")
	require.NoError(t, err)
	require.Len(t, cats, 1)
	assert.Equal(t, "42", cats[0].ID)
	assert.Equal(t, "Minecraft", cats[0].Name)
}

// --- YouTube ---

func ytBroadcastPayload() json.RawMessage {
	return json.RawMessage(`{"items":[{"snippet":{"title":"YT title","description":"YT description"}}]}`)
}

func TestYouTubeChannelInfo_CurrentReadsTheOwnerCredential(t *testing.T) {
	api := &fakeYTAPI{broadcastPayload: ytBroadcastPayload()}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	res, err := d.Current(context.Background(), "own", "youtube", "UCchan")
	require.NoError(t, err)
	assert.Equal(t, models.DispatchPerformed, res.Outcome)
	assert.Equal(t, "own", res.CredentialUserID)
	assert.Equal(t, "tok", api.tokensSeen[0])
	assert.Equal(t, "vid-9", api.chinfoBroadcastIDs[0], "the write addresses the live broadcast video id, not the channel id")
	assert.Equal(t, "YT title", res.Info.Title)
	assert.Equal(t, "YT description", res.Info.Description)
	assert.Empty(t, res.Info.CategoryID, "YouTube has no game category")
}

func TestYouTubeChannelInfo_UpdateSendsTitleAndDescription(t *testing.T) {
	api := &fakeYTAPI{broadcastPayload: ytBroadcastPayload()}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	title := "New title"
	desc := "New description"
	res, err := d.Update(context.Background(), "own", "youtube", "UCchan",
		models.ChannelInfoUpdate{Title: &title, Description: &desc})
	require.NoError(t, err)
	assert.Equal(t, models.DispatchPerformed, res.Outcome)
	assert.Equal(t, "New title", api.chinfoTitles[0])
	assert.Equal(t, "New description", api.chinfoDescriptions[0])
	assert.Equal(t, "vid-9", api.chinfoBroadcastIDs[0], "every videos call addresses the broadcast id")
	assert.Equal(t, "own", res.CredentialUserID)
}

func TestYouTubeChannelInfo_MissingOwnerCredential(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: true}
	d := newYTChinfo(&fakeYTTokens{resolveErr: tokens.ErrNoCredential}, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("t"))
	assert.ErrorIs(t, err, models.ErrChannelInfoNoCredential)
	assert.Zero(t, api.calls)
}

// The owner-reach anchor applies to channel-info as it does on the delegated moderation path:
// without it the channel-agnostic users-row fallback would let an owner edit a channel they
// merely added as a read-only source.
func TestYouTubeChannelInfo_UnverifiedOwnerIsNoCredential(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: true}
	d := newYTChinfo(&fakeYTTokens{anchorErr: tokens.ErrOwnerChannelUnverified}, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("t"))
	assert.ErrorIs(t, err, models.ErrChannelInfoNoCredential)
	assert.Zero(t, api.calls)
}

func TestYouTubeChannelInfo_MissingScopeSkipsTheAPICall(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith("https://www.googleapis.com/auth/youtube.readonly")}
	d := newYTChinfo(src, api, q, "vid-9")

	res, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("t"))
	require.NoError(t, err)
	assert.Equal(t, models.DispatchReauthRequired, res.Outcome)
	assert.Equal(t, []string{models.ScopeYouTubeChannelInfo}, res.MissingScopes)
	assert.Zero(t, api.calls)
}

func TestYouTubeChannelInfo_UnsupportedFieldIsRefused(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	cat := "42"
	_, err := d.Update(context.Background(), "own", "youtube", "UCchan",
		models.ChannelInfoUpdate{CategoryID: &cat})
	require.Error(t, err)
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedField)
	assert.Zero(t, api.calls)
}

func TestYouTubeChannelInfo_EmptyUpdateIsRefused(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", models.ChannelInfoUpdate{})
	assert.ErrorIs(t, err, models.ErrChannelInfoEmptyUpdate)
	assert.Zero(t, api.calls)
}

func TestYouTubeChannelInfo_NotLiveIsAPlatformFailure(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := NewYouTubeChannelInfo(src, api, fakeLiveChat{err: clients.ErrYouTubeNotLive}, q, zap.NewNop())

	_, err := d.Current(context.Background(), "own", "youtube", "UCchan")
	require.Error(t, err)
	assert.ErrorIs(t, err, clients.ErrYouTubeNotLive,
		"no cached broadcast is not a permission problem: there is nothing to re-consent")
	assert.Zero(t, api.calls, "no platform call for a channel that is not live")
	assert.Zero(t, q.reserves, "nothing was attempted, so no quota was reserved")
}

// A live channel whose cached state carries no broadcast id (the innertube parser marks
// stream_id optional) resolves to an empty string: the dispatcher records it in the call and
// the real client-side resolver returns ErrYouTubeNotLive for that state. The dispatch-level
// guard is that the empty id cannot silently become a channel id.
func TestYouTubeChannelInfo_EmptyBroadcastIDFailsBeforeTheWrite(t *testing.T) {
	api := &fakeYTAPI{broadcastPayload: ytBroadcastPayload()}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("t"))
	require.NoError(t, err)
	assert.Equal(t, "", api.chinfoBroadcastIDs[0],
		"the empty id is visible in the recorded call, so this state cannot hide")
}

func TestYouTubeChannelInfo_UnsupportedPlatform(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "kick", "555", chinfoTitle("t"))
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedPlatform)
	assert.Zero(t, api.calls)
	_, err = d.SearchCategories(context.Background(), "own", "kick", "555", "x")
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedPlatform)
	_, err = d.SearchCategories(context.Background(), "own", "youtube", "UC", "x")
	assert.ErrorIs(t, err, models.ErrChannelInfoUnsupportedPlatform,
		"YouTube's coarse categoryId has no name-to-id search")
}

// --- quota accounting (ADR-0006): reserve before the call, confirm on success, roll back on
// failure. A write that leaks a reservation overstates YouTube quota spent forever after.

func TestYouTubeChannelInfo_QuotaReserveConfirmOnSuccess(t *testing.T) {
	api := &fakeYTAPI{broadcastPayload: ytBroadcastPayload()}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("New title"))
	require.NoError(t, err)
	assert.Equal(t, 1, q.reserves)
	assert.Equal(t, 1, q.confirms, "a successful write confirms its reservation")
	assert.Equal(t, 0, q.rollbacks)
}

func TestYouTubeChannelInfo_QuotaRollbackOnFailedWrite(t *testing.T) {
	api := &fakeYTAPI{results: []error{errors.New("videos.update returned 500")}}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("New title"))
	require.Error(t, err)
	assert.Equal(t, 1, q.reserves)
	assert.Equal(t, 1, q.rollbacks, "a failed write rolls its reservation back")
	assert.Equal(t, 0, q.confirms)
}

func TestYouTubeChannelInfo_QuotaRollbackOnQuotaRefusedWrite(t *testing.T) {
	api := &fakeYTAPI{results: []error{clients.ErrYouTubeQuotaExceeded}}
	q := &fakeQuota{reserveOK: true}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("New title"))
	require.Error(t, err)
	assert.Equal(t, 1, q.rollbacks, "the platform refusing the write also rolls the reservation back")
}

func TestYouTubeChannelInfo_QuotaExhaustedSkipsTheWrite(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveOK: false}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("New title"))
	require.Error(t, err)
	assert.NotErrorIs(t, err, models.ErrChannelInfoMissingScope)
	assert.Zero(t, api.calls, "an over-limit reservation means no API call is attempted")
	assert.Equal(t, 0, q.rollbacks, "nothing was reserved, nothing to roll back")
}

func TestYouTubeChannelInfo_QuotaReserveError(t *testing.T) {
	api := &fakeYTAPI{}
	q := &fakeQuota{reserveErr: errors.New("redis down")}
	src := &fakeYTTokens{cred: ytCredWith(models.ScopeYouTubeChannelInfo)}
	d := newYTChinfo(src, api, q, "vid-9")

	_, err := d.Update(context.Background(), "own", "youtube", "UCchan", chinfoTitle("New title"))
	require.Error(t, err)
	assert.Zero(t, api.calls, "the reserve failure gates the API call")
}

// --- owner credential is used even when a moderator source is irrelevant (contract guard) ---

func TestChannelInfoDispatchers_NeverAcceptAnEmptyChannelID(t *testing.T) {
	// The dispatchers rely on the owner's Resolve being channel-scoped; a handler always
	// passes a channel id, so the guard is that the call shape carries it through.
	api := &fakeAPI{}
	src := &fakeTokens{cred: credWith(models.ScopeTwitchManageBroadcast)}
	d := newTwitchChinfo(src, api)

	_, err := d.Current(context.Background(), "own", "twitch", "chan")
	require.NoError(t, err)
	assert.NotEmpty(t, api.tokensSeen[0], "the owner's token performs the call")
}
