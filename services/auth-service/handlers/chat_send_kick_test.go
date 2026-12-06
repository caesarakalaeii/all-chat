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

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caesar/all-chat/services/auth-service/models"
	"github.com/caesar/all-chat/services/auth-service/repository"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"golang.org/x/oauth2"
)

// fakeKickTokenSource is a stand-in KickTokenSource for exercising resolveKickSender
// without a database. It records the tokens written back after a refresh.
type fakeKickTokenSource struct {
	cred    *repository.LinkedKickCredential
	err     error
	updated *repository.LinkedKickCredential
}

func (f *fakeKickTokenSource) GetLinkedKickSendCredential(_ context.Context, _ string) (*repository.LinkedKickCredential, error) {
	return f.cred, f.err
}

func (f *fakeKickTokenSource) UpdateLinkedKickTokens(_ context.Context, id int64, accessToken, refreshToken string, expiry time.Time) error {
	f.updated = &repository.LinkedKickCredential{ID: id, AccessToken: accessToken, RefreshToken: refreshToken, Expiry: expiry}
	return nil
}

func strPtr(s string) *string { return &s }

// A Kick-login streamer's own credential is the users row, unchanged.
func TestResolveKickSender_KickLoginUsesUsersRow(t *testing.T) {
	h := &ChatSendHandler{log: zap.NewNop(), kickTokenSource: &fakeKickTokenSource{}}
	user := &models.User{AuthProvider: "kick", KickID: strPtr("42"), AccessToken: "kick-login-token"}

	tok, broadcasterID, err := h.resolveKickSender(context.Background(), user)
	require.NoError(t, err)
	assert.Equal(t, "kick-login-token", tok)
	assert.Equal(t, "42", broadcasterID)
}

// The reported bug: a Twitch-login streamer who linked Kick has a TWITCH token on the users
// row and no users.kick_id, so the Kick send failed even after the advanced-controls consent.
// Their Kick credential lives in kick_oauth_tokens and must be what the send uses.
func TestResolveKickSender_LinkedAccountUsesLinkedCredential(t *testing.T) {
	src := &fakeKickTokenSource{cred: &repository.LinkedKickCredential{
		ID: 7, KickUserID: "130554250", AccessToken: "kick-linked-token", RefreshToken: "r",
		Expiry: time.Now().Add(time.Hour),
	}}
	h := &ChatSendHandler{log: zap.NewNop(), kickTokenSource: src}
	user := &models.User{ID: "u1", AuthProvider: "twitch", TwitchID: strPtr("1"), AccessToken: "twitch-token"}

	tok, broadcasterID, err := h.resolveKickSender(context.Background(), user)
	require.NoError(t, err)
	assert.Equal(t, "kick-linked-token", tok, "must never send the users-row (Twitch) token to Kick")
	assert.Equal(t, "130554250", broadcasterID)
	assert.Nil(t, src.updated, "a credential far from expiry must not be refreshed")
}

// No linked credential carrying chat:write means sending was never enabled for Kick: the
// monitor must offer the enable flow, not a generic failure.
func TestResolveKickSender_NoLinkedCredentialIsMissingScope(t *testing.T) {
	h := &ChatSendHandler{log: zap.NewNop(), kickTokenSource: &fakeKickTokenSource{}}
	user := &models.User{ID: "u1", AuthProvider: "twitch", AccessToken: "twitch-token"}

	_, _, err := h.resolveKickSender(context.Background(), user)
	var se *streamerSendError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, sendErrMissingScope, se.kind)
}

// An unconfigured source must fail safe rather than fall back to the users-row token.
func TestResolveKickSender_NilSourceIsReauth(t *testing.T) {
	h := &ChatSendHandler{log: zap.NewNop()}
	user := &models.User{ID: "u1", AuthProvider: "twitch", AccessToken: "twitch-token"}

	_, _, err := h.resolveKickSender(context.Background(), user)
	var se *streamerSendError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, sendErrReauth, se.kind)
}

// A linked credential about to expire is refreshed and the rotated tokens are written back,
// so the next send (and the moderation service, which reads the same row) uses them.
func TestResolveKickSender_RefreshesLinkedCredentialNearExpiry(t *testing.T) {
	src := &fakeKickTokenSource{cred: &repository.LinkedKickCredential{
		ID: 7, KickUserID: "130554250", AccessToken: "stale", RefreshToken: "old-refresh",
		Expiry: time.Now().Add(time.Minute),
	}}
	kick := new(MockOAuthProvider)
	kick.On("RefreshToken", mock.Anything, "old-refresh").Return(&oauth2.Token{
		AccessToken: "fresh", RefreshToken: "new-refresh", Expiry: time.Now().Add(time.Hour),
	}, nil)
	h := &ChatSendHandler{log: zap.NewNop(), kickTokenSource: src, kickProvider: kick}
	user := &models.User{ID: "u1", AuthProvider: "twitch", AccessToken: "twitch-token"}

	tok, _, err := h.resolveKickSender(context.Background(), user)
	require.NoError(t, err)
	assert.Equal(t, "fresh", tok)
	require.NotNil(t, src.updated, "the refreshed tokens must be persisted")
	assert.Equal(t, int64(7), src.updated.ID)
	assert.Equal(t, "fresh", src.updated.AccessToken)
	assert.Equal(t, "new-refresh", src.updated.RefreshToken)
}

// Kick types broadcaster_user_id as an integer (https://docs.kick.com/apis/chat) and answers
// a JSON string with 400 "Invalid request", which is how every linked-account send failed
// in production (#1188).
func TestSendStreamerKickMessage_BroadcasterIDIsJSONNumber(t *testing.T) {
	transport := &recordingTransport{prefixes: []string{"https://api.kick.com/"}}
	user := streamerFixture("u1")
	user.KickID = nil
	h := &ChatSendHandler{log: zap.NewNop(), httpClient: &http.Client{Transport: transport}, kickTokenSource: linkedKickSource()}

	require.NoError(t, h.sendStreamerKickMessage(context.Background(), user, "hello"))

	calls := transport.chatCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, `{"broadcaster_user_id":130554250,"content":"hello","type":"user"}`, calls[0].body)
	assert.Equal(t, "Bearer kick-linked-token", calls[0].authorization)
}

// kickViewerSend posts a viewer's Kick message through HandleSendMessage and returns the
// response together with the calls that reached Kick.
func kickViewerSend(t *testing.T, streamer *models.User) (*httptest.ResponseRecorder, []chatCall) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	sessionID := uuid.New()
	session := &models.ViewerSession{ID: sessionID, Platform: "kick", AccessToken: "encrypted_access",
		TokenExpiresAt: time.Now().Add(time.Hour)}
	viewerRepo := new(MockViewerRepository)
	viewerRepo.On("GetByID", mock.Anything, sessionID).Return(session, nil)
	viewerRepo.On("DecryptAccessToken", "encrypted_access").Return("viewer-token", nil)
	viewerRepo.On("UpdateRateLimits", mock.Anything, sessionID, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	viewerRepo.On("LogMessage", mock.Anything, mock.Anything).Return(nil)
	userRepo := new(MockUserRepository)
	userRepo.On("GetByUsername", mock.Anything, streamer.Username).Return(streamer, nil)
	transport := &recordingTransport{prefixes: []string{"https://api.kick.com/"}}
	h := &ChatSendHandler{log: zap.NewNop(), httpClient: &http.Client{Transport: transport}, viewerRepo: viewerRepo, userRepo: userRepo}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("session_id", sessionID.String())
	c.Request = httptest.NewRequest(http.MethodPost, "/chat/send",
		strings.NewReader(`{"streamer_username":"`+streamer.Username+`","message":"hello","platform":"kick"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.HandleSendMessage(c)
	return w, transport.chatCalls()
}

func TestHandleSendMessage_KickBroadcasterIDIsJSONNumber(t *testing.T) {
	w, calls := kickViewerSend(t, kickLoginStreamerFixture("u1"))

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, calls, 1)
	assert.Equal(t, `{"broadcaster_user_id":123456,"content":"hello","type":"user"}`, calls[0].body)
	assert.Equal(t, "Bearer viewer-token", calls[0].authorization)
}

// An id Kick cannot address is repaired by reconnecting Kick, which stores the numeric id
// again. Sending it anyway would earn Kick's 400 at best, and "+5" read as a number would
// address somebody else's channel. 2^63 is a number, only too large for an id, so the
// logged error must not call it non-numeric.
func TestSendStreamerKickMessage_UnusableBroadcasterIDIsReauth(t *testing.T) {
	for id, wantInError := range map[string]string{
		"scuffed-onigiri":     "",
		"+5":                  "",
		"-5":                  "",
		"9223372036854775808": "out of range",
	} {
		t.Run(id, func(t *testing.T) {
			transport := &recordingTransport{prefixes: []string{"https://api.kick.com/"}}
			user := kickLoginStreamerFixture("u1")
			user.KickID = strPtr(id)
			h := &ChatSendHandler{log: zap.NewNop(), httpClient: &http.Client{Transport: transport}}

			err := h.sendStreamerKickMessage(context.Background(), user, "hello")

			var se *streamerSendError
			require.ErrorAs(t, err, &se)
			assert.Equal(t, sendErrReauth, se.kind)
			assert.Contains(t, se.msg, wantInError)
			assert.Empty(t, transport.chatCalls(), "a body Kick is known to refuse must not be sent")
		})
	}
}

// A viewer cannot repair the streamer's Kick id, so their send must not be answered with
// the retryable 503 an unclassified failure gets.
func TestHandleSendMessage_KickNonNumericStreamerIDIsNotConfigured(t *testing.T) {
	streamer := kickLoginStreamerFixture("u1")
	streamer.KickID = strPtr("scuffed-onigiri")

	w, calls := kickViewerSend(t, streamer)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	var body struct {
		Description string `json:"description"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "The streamer has not configured this platform in All-Chat.", body.Description)
	assert.Empty(t, calls)
}
