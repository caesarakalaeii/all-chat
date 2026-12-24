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

package models

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequiredChannelInfoScope(t *testing.T) {
	assert.Equal(t, ScopeTwitchManageBroadcast, RequiredChannelInfoScope("twitch"))
	assert.Equal(t, ScopeKickChannelWrite, RequiredChannelInfoScope("kick"))
	assert.Equal(t, ScopeYouTubeChannelInfo, RequiredChannelInfoScope("youtube"))
	assert.Empty(t, RequiredChannelInfoScope("tiktok"), "an unsupported platform has no scope to request")
	assert.Empty(t, RequiredChannelInfoScope("discord"))
	assert.Empty(t, RequiredChannelInfoScope(""))
}

// The capability decision keys on exactly one scope per platform: a token holding every
// moderation scope but not channel:manage:broadcast must still be refused.
func TestCanEditChannelInfoForScopes_RequiresTheWriteScope(t *testing.T) {
	twitchModerationScopes := []string{"moderator:manage:chat_messages", "moderator:manage:banned_users"}

	assert.True(t, CanEditChannelInfoForScopes("twitch", []string{ScopeTwitchManageBroadcast}))
	assert.True(t, CanEditChannelInfoForScopes("twitch", append(twitchModerationScopes, ScopeTwitchManageBroadcast)))
	assert.False(t, CanEditChannelInfoForScopes("twitch", twitchModerationScopes),
		"moderation scopes alone do not allow editing the broadcast")
	assert.False(t, CanEditChannelInfoForScopes("twitch", nil))
	assert.False(t, CanEditChannelInfoForScopes("twitch", []string{ScopeKickChannelWrite}),
		"another platform's channel scope is not twitch's")

	assert.True(t, CanEditChannelInfoForScopes("kick", []string{"user:read", ScopeKickChannelWrite}))
	assert.False(t, CanEditChannelInfoForScopes("kick", []string{"user:read"}))

	assert.True(t, CanEditChannelInfoForScopes("youtube", []string{ScopeYouTubeChannelInfo}))
	assert.False(t, CanEditChannelInfoForScopes("youtube", []string{"https://www.googleapis.com/auth/youtube.readonly"}))

	// Unsupported platforms are always false, whatever scopes are held — a checker that
	// returned true there would advertise a write no endpoint can perform.
	assert.False(t, CanEditChannelInfoForScopes("tiktok", []string{"anything"}))
	assert.False(t, CanEditChannelInfoForScopes("discord", nil))
}

// ChannelInfoSupportsField is the per-platform field gate. Each platform's list encodes
// what its endpoint can actually store; a platform-specific dispatcher repeats the check,
// so these two must never drift apart.
func TestChannelInfoSupportsField_PerPlatform(t *testing.T) {
	assert.Equal(t,
		[]ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldCategory, ChannelInfoFieldLanguage},
		ChannelInfoFields("twitch"))
	assert.Equal(t,
		[]ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldCategory},
		ChannelInfoFields("kick"))
	assert.Equal(t,
		[]ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldDescription},
		ChannelInfoFields("youtube"))

	assert.True(t, ChannelInfoSupportsField("twitch", ChannelInfoFieldLanguage))
	assert.False(t, ChannelInfoSupportsField("twitch", ChannelInfoFieldDescription))
	assert.True(t, ChannelInfoSupportsField("kick", ChannelInfoFieldCategory))
	assert.False(t, ChannelInfoSupportsField("kick", ChannelInfoFieldLanguage))
	assert.True(t, ChannelInfoSupportsField("youtube", ChannelInfoFieldDescription))
	assert.False(t, ChannelInfoSupportsField("youtube", ChannelInfoFieldCategory))

	// Unlisted platforms cannot set anything, so a PATCH is refused rather than dropped.
	assert.False(t, ChannelInfoSupportsField("tiktok", ChannelInfoFieldTitle))
	assert.False(t, ChannelInfoSupportsField("discord", ChannelInfoFieldTitle))
}

func TestChannelInfoUpdate_IsEmptyAndFields(t *testing.T) {
	assert.True(t, ChannelInfoUpdate{}.IsEmpty())

	title := "Hello"
	cat := "42"
	lang := "en"
	desc := "desc"
	assert.Equal(t,
		[]ChannelInfoField{ChannelInfoFieldTitle},
		ChannelInfoUpdate{Title: &title}.Fields())
	assert.Equal(t,
		[]ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldCategory},
		ChannelInfoUpdate{Title: &title, CategoryID: &cat}.Fields())
	assert.False(t, (ChannelInfoUpdate{Language: &lang}).IsEmpty())
	assert.False(t, (ChannelInfoUpdate{Description: &desc}).IsEmpty())
}

// recordingChinfoDispatcher records which method was called with which identity, so the
// routing assertions can prove the right dispatcher got the call — and the others none.
type recordingChinfoDispatcher struct {
	platform string

	currentCalls int
	updateCalls  int
	searchCalls  int

	currentRes ChannelInfoResult
	currentErr error
	updateRes  ChannelInfoResult
	updateErr  error
	search     []ChannelInfoCategory
	searchErr  error
}

func (r *recordingChinfoDispatcher) Current(context.Context, string, string, string) (ChannelInfoResult, error) {
	r.currentCalls++
	return r.currentRes, r.currentErr
}

func (r *recordingChinfoDispatcher) Update(context.Context, string, string, string, ChannelInfoUpdate) (ChannelInfoResult, error) {
	r.updateCalls++
	return r.updateRes, r.updateErr
}

func (r *recordingChinfoDispatcher) SearchCategories(context.Context, string, string, string, string) ([]ChannelInfoCategory, error) {
	r.searchCalls++
	return r.search, r.searchErr
}

func TestMultiChannelInfoDispatcher_RoutesToThePlatform(t *testing.T) {
	twitch := &recordingChinfoDispatcher{platform: "twitch", currentRes: ChannelInfoResult{Outcome: DispatchPerformed}}
	kick := &recordingChinfoDispatcher{platform: "kick"}
	m := MultiChannelInfoDispatcher{"twitch": twitch, "kick": kick}

	res, err := m.Current(context.Background(), "own", "twitch", "UC1")
	require.NoError(t, err)
	assert.Equal(t, DispatchPerformed, res.Outcome)
	assert.Equal(t, 1, twitch.currentCalls)
	assert.Zero(t, kick.currentCalls, "the twitch request must not reach the kick dispatcher")

	_, err = m.Update(context.Background(), "own", "kick", "555", ChannelInfoUpdate{})
	require.NoError(t, err)
	assert.Equal(t, 1, kick.updateCalls)
	assert.Zero(t, twitch.updateCalls)

	_, err = m.SearchCategories(context.Background(), "own", "kick", "555", "chat")
	require.NoError(t, err)
	assert.Equal(t, 1, kick.searchCalls)
}

// An unregistered platform is unsupported, not a silent empty success — the same degradation
// rule the moderation Multi applies, only channel-info has no dry-run read to fall back to.
func TestMultiChannelInfoDispatcher_UnregisteredPlatformIsUnsupported(t *testing.T) {
	m := MultiChannelInfoDispatcher{"twitch": &recordingChinfoDispatcher{}}

	_, err := m.Current(context.Background(), "own", "tiktok", "c1")
	assert.ErrorIs(t, err, ErrChannelInfoUnsupportedPlatform)

	_, err = m.Update(context.Background(), "own", "tiktok", "c1", ChannelInfoUpdate{})
	assert.ErrorIs(t, err, ErrChannelInfoUnsupportedPlatform)

	_, err = m.SearchCategories(context.Background(), "own", "tiktok", "c1", "x")
	assert.ErrorIs(t, err, ErrChannelInfoUnsupportedPlatform)

	// A registered nil entry behaves like a missing one rather than panicking.
	m2 := MultiChannelInfoDispatcher{"twitch": nil}
	_, err = m2.Current(context.Background(), "own", "twitch", "c1")
	assert.ErrorIs(t, err, ErrChannelInfoUnsupportedPlatform)
}

func TestNoChannelInfoDispatcher_IsTheSafeDefault(t *testing.T) {
	var d NoChannelInfoDispatcher

	res, err := d.Current(context.Background(), "own", "twitch", "c1")
	require.NoError(t, err)
	assert.Equal(t, DispatchDryRun, res.Outcome, "a read reports nothing configured, never an empty success")

	_, err = d.Update(context.Background(), "own", "twitch", "c1", ChannelInfoUpdate{})
	assert.ErrorIs(t, err, ErrChannelInfoUnsupportedPlatform,
		"a write through the default must refuse rather than pretend to succeed")

	_, err = d.SearchCategories(context.Background(), "own", "twitch", "c1", "x")
	assert.ErrorIs(t, err, ErrChannelInfoUnsupportedPlatform)
}

type recordingChinfoChecker struct {
	calls     int
	platform  string
	channelID string
	userID    string
	allowed   bool
}

func (r *recordingChinfoChecker) CanEditChannelInfo(_ context.Context, userID, platform, channelID string) (bool, error) {
	r.calls++
	r.userID, r.platform, r.channelID = userID, platform, channelID
	return r.allowed, nil
}

func TestMultiChannelInfoScopeChecker_RoutesAndDefaultsToFalse(t *testing.T) {
	twitch := &recordingChinfoChecker{allowed: true}
	m := MultiChannelInfoScopeChecker{"twitch": twitch}

	ok, err := m.CanEditChannelInfo(context.Background(), "mod", "twitch", "UC1")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "twitch", twitch.platform)
	assert.Equal(t, "UC1", twitch.channelID)
	assert.Equal(t, "mod", twitch.userID)

	ok, err = m.CanEditChannelInfo(context.Background(), "mod", "kick", "555")
	require.NoError(t, err)
	assert.False(t, ok, "an unregistered platform reports no capability")
	assert.Equal(t, 1, twitch.calls, "only the routing call touched the twitch checker")
}

func TestNoChannelInfoScopeChecker_NeverAllows(t *testing.T) {
	ok, err := (NoChannelInfoScopeChecker{}).CanEditChannelInfo(context.Background(), "mod", "twitch", "UC1")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestChannelInfoCategoriesSearchMaxQuery(t *testing.T) {
	assert.Equal(t, "Just Chatting", ChannelInfoCategoriesSearchMaxQuery("  Just Chatting \n"))
	assert.Equal(t, "", ChannelInfoCategoriesSearchMaxQuery(""))
	long := make([]byte, 100)
	for i := range long {
		long[i] = 'a'
	}
	assert.Len(t, ChannelInfoCategoriesSearchMaxQuery(string(long)), 64, "a hostile query is bounded")
}

func TestChannelInfoUpdate_FieldsStableOrder(t *testing.T) {
	title, cat, lang, desc := "t", "1", "en", "d"
	assert.Equal(t,
		[]ChannelInfoField{ChannelInfoFieldTitle, ChannelInfoFieldCategory, ChannelInfoFieldLanguage, ChannelInfoFieldDescription},
		ChannelInfoUpdate{Title: &title, CategoryID: &cat, Language: &lang, Description: &desc}.Fields())
}

func TestChannelInfoSentinelsAreDistinct(t *testing.T) {
	errs := []error{
		ErrChannelInfoUnsupportedPlatform,
		ErrChannelInfoNoCredential,
		ErrChannelInfoMissingScope,
		ErrChannelInfoEmptyUpdate,
		ErrChannelInfoUnsupportedField,
	}
	for i, a := range errs {
		for j, b := range errs {
			if i != j {
				assert.False(t, errors.Is(a, b), "sentinel errors must stay distinguishable")
			}
		}
	}
}
