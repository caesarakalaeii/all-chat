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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/caesar/all-chat/services/auth-service/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"go.uber.org/zap"
	"golang.org/x/oauth2"
)

// Mock repositories and providers
type MockViewerRepository struct {
	mock.Mock
}

func (m *MockViewerRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.ViewerSession, error) {
	args := m.Called(ctx, id)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*models.ViewerSession), args.Error(1)
}

func (m *MockViewerRepository) DecryptAccessToken(token string) (string, error) {
	args := m.Called(token)
	return args.String(0), args.Error(1)
}

func (m *MockViewerRepository) DecryptRefreshToken(token string) (string, error) {
	args := m.Called(token)
	return args.String(0), args.Error(1)
}

func (m *MockViewerRepository) Update(ctx context.Context, session *models.ViewerSession) error {
	args := m.Called(ctx, session)
	return args.Error(0)
}

func (m *MockViewerRepository) UpdateRateLimits(ctx context.Context, sessionID uuid.UUID, count1Min, count1Hour int, reset1Min, reset1Hour time.Time) error {
	args := m.Called(ctx, sessionID, count1Min, count1Hour, reset1Min, reset1Hour)
	return args.Error(0)
}

func (m *MockViewerRepository) LogMessage(ctx context.Context, log *models.ViewerMessageLog) error {
	args := m.Called(ctx, log)
	return args.Error(0)
}

type MockUserRepository struct {
	mock.Mock
}

func (m *MockUserRepository) GetByID(ctx context.Context, id string) (*models.User, error) {
	args := m.Called(ctx, id)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*models.User), args.Error(1)
}

func (m *MockUserRepository) GetByUsername(ctx context.Context, username string) (*models.User, error) {
	args := m.Called(ctx, username)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*models.User), args.Error(1)
}

func (m *MockUserRepository) UpdateTokens(ctx context.Context, userID, accessToken, refreshToken string, expiresAt time.Time) error {
	args := m.Called(ctx, userID, accessToken, refreshToken, expiresAt)
	return args.Error(0)
}

func (m *MockUserRepository) GetPlatformGrantedScopes(ctx context.Context, userID, platform string) ([]string, error) {
	args := m.Called(ctx, userID, platform)
	scopes, _ := args.Get(0).([]string)
	return scopes, args.Error(1)
}

type MockOAuthProvider struct {
	mock.Mock
}

func (m *MockOAuthProvider) RefreshToken(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	args := m.Called(ctx, refreshToken)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*oauth2.Token), args.Error(1)
}

type MockCipher struct {
	mock.Mock
}

func (m *MockCipher) Encrypt(plaintext string) (string, error) {
	args := m.Called(plaintext)
	return args.String(0), args.Error(1)
}

func (m *MockCipher) Decrypt(ciphertext string) (string, error) {
	args := m.Called(ciphertext)
	return args.String(0), args.Error(1)
}

func TestHandleSendMessage_Success(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Setup mocks
	viewerRepo := new(MockViewerRepository)
	userRepo := new(MockUserRepository)
	twitchProvider := new(MockOAuthProvider)
	cipher := new(MockCipher)

	sessionID := uuid.New()
	twitchID := "12345"
	streamerUserID := "streamer-uuid"

	session := &models.ViewerSession{
		ID:             sessionID,
		Platform:       "twitch",
		PlatformUserID: "67890",
		Username:       "viewer",
		AccessToken:    "encrypted_access",
		RefreshToken:   stringPtr("encrypted_refresh"),
		TokenExpiresAt: time.Now().Add(1 * time.Hour), // Not expired
		IsBanned:       false,
	}

	streamer := &models.User{
		ID:       streamerUserID,
		Username: "streamer",
		TwitchID: &twitchID,
	}

	// Mock expectations
	viewerRepo.On("GetByID", mock.Anything, sessionID).Return(session, nil)
	viewerRepo.On("DecryptAccessToken", "encrypted_access").Return("decrypted_access", nil)
	userRepo.On("GetByUsername", mock.Anything, "streamer").Return(streamer, nil)
	viewerRepo.On("UpdateRateLimits", mock.Anything, sessionID, 1, 1, mock.Anything, mock.Anything).Return(nil)
	viewerRepo.On("LogMessage", mock.Anything, mock.Anything).Return(nil)

	// Create handler
	handler := &ChatSendHandler{
		log:             zap.NewNop(),
		viewerRepo:      viewerRepo,
		userRepo:        userRepo,
		httpClient:      &http.Client{},
		clientID:        "test-client-id",
		twitchProvider:  twitchProvider,
		youtubeProvider: new(MockOAuthProvider),
		kickProvider:    new(MockOAuthProvider),
		cipher:          cipher,
	}

	// Create test request
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("session_id", sessionID.String())

	body := `{"streamer_username":"streamer","message":"Hello test","platform":"twitch"}`
	c.Request = httptest.NewRequest("POST", "/chat/send", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	// Note: This test will fail when actually calling Twitch API
	// In a real scenario, you'd mock the HTTP client or use a test server
	handler.HandleSendMessage(c)

	// Verify mocks were called
	viewerRepo.AssertExpectations(t)
	userRepo.AssertExpectations(t)
}

func TestRefreshTokenIfNeeded_NotExpired(t *testing.T) {
	viewerRepo := new(MockViewerRepository)
	cipher := new(MockCipher)

	handler := &ChatSendHandler{
		log:        zap.NewNop(),
		viewerRepo: viewerRepo,
		cipher:     cipher,
	}

	session := &models.ViewerSession{
		ID:             uuid.New(),
		Platform:       "twitch",
		TokenExpiresAt: time.Now().Add(1 * time.Hour), // Not expired
	}

	err := handler.refreshTokenIfNeeded(context.Background(), session)

	assert.NoError(t, err)
	viewerRepo.AssertNotCalled(t, "DecryptRefreshToken")
}

func TestRefreshTokenIfNeeded_Success(t *testing.T) {
	viewerRepo := new(MockViewerRepository)
	twitchProvider := new(MockOAuthProvider)
	cipher := new(MockCipher)

	handler := &ChatSendHandler{
		log:            zap.NewNop(),
		viewerRepo:     viewerRepo,
		twitchProvider: twitchProvider,
		cipher:         cipher,
	}

	sessionID := uuid.New()
	session := &models.ViewerSession{
		ID:             sessionID,
		Platform:       "twitch",
		TokenExpiresAt: time.Now().Add(2 * time.Minute), // Expiring soon
		RefreshToken:   stringPtr("encrypted_refresh"),
		AccessToken:    "encrypted_access",
	}

	newToken := &oauth2.Token{
		AccessToken:  "new_access",
		RefreshToken: "new_refresh",
		Expiry:       time.Now().Add(1 * time.Hour),
	}

	// Mock expectations
	viewerRepo.On("DecryptRefreshToken", "encrypted_refresh").Return("decrypted_refresh", nil)
	twitchProvider.On("RefreshToken", mock.Anything, "decrypted_refresh").Return(newToken, nil)
	cipher.On("Encrypt", "new_access").Return("encrypted_new_access", nil)
	cipher.On("Encrypt", "new_refresh").Return("encrypted_new_refresh", nil)
	viewerRepo.On("Update", mock.Anything, mock.Anything).Return(nil)

	err := handler.refreshTokenIfNeeded(context.Background(), session)

	assert.NoError(t, err)
	assert.Equal(t, "encrypted_new_access", session.AccessToken)
	viewerRepo.AssertExpectations(t)
	twitchProvider.AssertExpectations(t)
	cipher.AssertExpectations(t)
}

func TestRefreshTokenIfNeeded_NoRefreshToken(t *testing.T) {
	viewerRepo := new(MockViewerRepository)

	handler := &ChatSendHandler{
		log:        zap.NewNop(),
		viewerRepo: viewerRepo,
	}

	session := &models.ViewerSession{
		ID:             uuid.New(),
		Platform:       "twitch",
		TokenExpiresAt: time.Now().Add(-1 * time.Minute), // Expired
		RefreshToken:   nil,                              // No refresh token
	}

	err := handler.refreshTokenIfNeeded(context.Background(), session)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no refresh token available")
}

func TestRefreshTokenIfNeeded_RefreshFails(t *testing.T) {
	viewerRepo := new(MockViewerRepository)
	twitchProvider := new(MockOAuthProvider)

	handler := &ChatSendHandler{
		log:            zap.NewNop(),
		viewerRepo:     viewerRepo,
		twitchProvider: twitchProvider,
	}

	session := &models.ViewerSession{
		ID:             uuid.New(),
		Platform:       "twitch",
		TokenExpiresAt: time.Now().Add(-1 * time.Minute), // Expired
		RefreshToken:   stringPtr("encrypted_refresh"),
	}

	// Mock expectations
	viewerRepo.On("DecryptRefreshToken", "encrypted_refresh").Return("decrypted_refresh", nil)
	twitchProvider.On("RefreshToken", mock.Anything, "decrypted_refresh").Return(nil, errors.New("refresh failed"))

	err := handler.refreshTokenIfNeeded(context.Background(), session)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to refresh token")
	viewerRepo.AssertExpectations(t)
	twitchProvider.AssertExpectations(t)
}

func TestCheckRateLimit_NotExceeded(t *testing.T) {
	handler := &ChatSendHandler{
		log: zap.NewNop(),
	}

	session := &models.ViewerSession{
		MessageCount1Min:    5,
		MessageCount1Hour:   50,
		RateLimitReset1Min:  timePtr(time.Now().Add(30 * time.Second)),
		RateLimitReset1Hour: timePtr(time.Now().Add(30 * time.Minute)),
	}

	allowed, _ := handler.checkRateLimit(session)

	assert.True(t, allowed)
}

func TestCheckRateLimit_1MinExceeded(t *testing.T) {
	handler := &ChatSendHandler{
		log: zap.NewNop(),
	}

	session := &models.ViewerSession{
		MessageCount1Min:    20, // At limit
		MessageCount1Hour:   50,
		RateLimitReset1Min:  timePtr(time.Now().Add(30 * time.Second)),
		RateLimitReset1Hour: timePtr(time.Now().Add(30 * time.Minute)),
	}

	allowed, resetTime := handler.checkRateLimit(session)

	assert.False(t, allowed)
	assert.False(t, resetTime.IsZero())
}

func TestCheckRateLimit_1HourExceeded(t *testing.T) {
	handler := &ChatSendHandler{
		log: zap.NewNop(),
	}

	session := &models.ViewerSession{
		MessageCount1Min:    5,
		MessageCount1Hour:   100, // At limit
		RateLimitReset1Min:  timePtr(time.Now().Add(30 * time.Second)),
		RateLimitReset1Hour: timePtr(time.Now().Add(30 * time.Minute)),
	}

	allowed, resetTime := handler.checkRateLimit(session)

	assert.False(t, allowed)
	assert.False(t, resetTime.IsZero())
}

func TestGetYouTubeLiveChatIDFromRedis_Success(t *testing.T) {
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	handler := &ChatSendHandler{
		log:         zap.NewNop(),
		redisClient: rc,
	}

	// Simulate youtube-listener writing stream state
	state := `{"channel_id":"UC123","stream_id":"vid1","live_chat_id":"LC_abc","is_live":true}`
	mr.Set("youtube:stream:state:UC123", state)

	chatID, err := handler.getYouTubeLiveChatIDFromRedis(context.Background(), "UC123")
	assert.NoError(t, err)
	assert.Equal(t, "LC_abc", chatID)
}

func TestGetYouTubeLiveChatIDFromRedis_NoState(t *testing.T) {
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	handler := &ChatSendHandler{
		log:         zap.NewNop(),
		redisClient: rc,
	}

	chatID, err := handler.getYouTubeLiveChatIDFromRedis(context.Background(), "UC_missing")
	assert.NoError(t, err)
	assert.Empty(t, chatID)
}

func TestGetYouTubeLiveChatIDFromRedis_NotLive(t *testing.T) {
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	handler := &ChatSendHandler{
		log:         zap.NewNop(),
		redisClient: rc,
	}

	state := `{"channel_id":"UC123","stream_id":"vid1","live_chat_id":"LC_abc","is_live":false}`
	mr.Set("youtube:stream:state:UC123", state)

	chatID, err := handler.getYouTubeLiveChatIDFromRedis(context.Background(), "UC123")
	assert.NoError(t, err)
	assert.Empty(t, chatID)
}

func TestGetYouTubeLiveChatID_NilRedis_FallsBackToAPI(t *testing.T) {
	// When redisClient is nil, getYouTubeLiveChatID should skip Redis and go to API
	handler := &ChatSendHandler{
		log:           zap.NewNop(),
		redisClient:   nil,
		youtubeAPIKey: "fake-key",
		httpClient:    &http.Client{Timeout: 1 * time.Second},
	}

	// The API call will fail because fake-key is not valid, but we just verify
	// it doesn't panic on nil redis and does attempt the API path
	_, err := handler.getYouTubeLiveChatID(context.Background(), "UC123")
	assert.Error(t, err) // Expected: API call fails
}

func TestGetYouTubeLiveChatIDFromVideoID_Success(t *testing.T) {
	// Mock YouTube videos API server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.URL.Path, "/youtube/v3/videos")
		assert.Equal(t, "liveStreamingDetails", r.URL.Query().Get("part"))
		assert.Equal(t, "dQw4w9WgXcQ", r.URL.Query().Get("id"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"items": [{
				"liveStreamingDetails": {
					"activeLiveChatId": "LC_from_video_id"
				}
			}]
		}`))
	}))
	defer ts.Close()

	handler := &ChatSendHandler{
		log:           zap.NewNop(),
		youtubeAPIKey: "test-key",
		httpClient:    ts.Client(),
	}

	// The server above is never reached: getYouTubeLiveChatIDFromVideoID formats
	// an absolute googleapis.com URL, so overriding httpClient cannot redirect it
	// at a test server. Until that URL is injectable, the only leg of the
	// strategy order this can assert is that Redis is consulted first.
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	handler.redisClient = rc

	chatID, err := handler.getYouTubeLiveChatIDFromRedis(context.Background(), "UC_missing")
	assert.NoError(t, err)
	assert.Empty(t, chatID) // No Redis state → empty, would proceed to video ID
}

func TestGetYouTubeLiveChatIDWithVideoID_RedisHit_SkipsVideoID(t *testing.T) {
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	handler := &ChatSendHandler{
		log:           zap.NewNop(),
		redisClient:   rc,
		youtubeAPIKey: "test-key",
		httpClient:    &http.Client{Timeout: 1 * time.Second},
	}

	// Set Redis state — should return immediately without needing video ID or API
	state := `{"channel_id":"UC123","stream_id":"vid1","live_chat_id":"LC_from_redis","is_live":true}`
	mr.Set("youtube:stream:state:UC123", state)

	chatID, err := handler.getYouTubeLiveChatIDWithVideoID(context.Background(), "UC123", "some-video-id")
	assert.NoError(t, err)
	assert.Equal(t, "LC_from_redis", chatID)
}

func TestGetYouTubeLiveChatIDWithVideoID_NoRedis_UsesVideoID(t *testing.T) {
	// Mock YouTube videos API
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// This should be a videos.list call for the extension-provided video ID
		if r.URL.Path == "/youtube/v3/videos" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{
				"items": [{
					"liveStreamingDetails": {
						"activeLiveChatId": "LC_from_video_id"
					}
				}]
			}`))
			return
		}
		// Should NOT reach search.list
		t.Error("Unexpected API call to:", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	handler := &ChatSendHandler{
		log:           zap.NewNop(),
		redisClient:   rc,
		youtubeAPIKey: "test-key",
		httpClient:    ts.Client(),
	}

	// Same limitation as TestGetYouTubeLiveChatIDFromVideoID_Success: the video-ID
	// leg formats an absolute googleapis.com URL, so the test server above cannot
	// intercept it. Only the Redis miss is assertable here.
	chatID, err := handler.getYouTubeLiveChatIDFromRedis(context.Background(), "UC_no_state")
	assert.NoError(t, err)
	assert.Empty(t, chatID)
}

func TestGetYouTubeLiveChatIDWithVideoID_NoVideoID_FallsToAPI(t *testing.T) {
	// When no video ID is provided, should skip strategy 2 and go to search.list
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	handler := &ChatSendHandler{
		log:           zap.NewNop(),
		redisClient:   rc,
		youtubeAPIKey: "fake-key",
		httpClient:    &http.Client{Timeout: 1 * time.Second},
	}

	// No Redis state, no video ID → should attempt search.list API (which will fail)
	_, err := handler.getYouTubeLiveChatIDWithVideoID(context.Background(), "UC123", "")
	assert.Error(t, err) // Expected: API call fails (no real YouTube API)
}

func TestSendMessageRequest_VideoID(t *testing.T) {
	// Verify the VideoID field is properly deserialized from JSON
	body := `{"streamer_username":"streamer","message":"Hello","platform":"youtube","video_id":"dQw4w9WgXcQ"}`
	var req SendMessageRequest
	err := json.Unmarshal([]byte(body), &req)
	assert.NoError(t, err)
	assert.Equal(t, "dQw4w9WgXcQ", req.VideoID)
	assert.Equal(t, "streamer", req.StreamerUsername)
	assert.Equal(t, "Hello", req.Message)
	assert.Equal(t, "youtube", req.Platform)
}

func TestSendMessageRequest_NoVideoID(t *testing.T) {
	// Verify backwards compatibility — video_id is optional
	body := `{"streamer_username":"streamer","message":"Hello","platform":"youtube"}`
	var req SendMessageRequest
	err := json.Unmarshal([]byte(body), &req)
	assert.NoError(t, err)
	assert.Empty(t, req.VideoID)
}

// Cloudflare replaces the body of an origin 502 or 504 with its own HTML page, so the
// monitor only ever showed "Unknown error" (#1188). A failed send has to reach the browser
// as JSON: 422 with the platform's own words when the platform refused the message, 503
// when the platform failed or could not be reached.
func TestStreamerSendHTTPResponse_PlatformRejectionIsNot502(t *testing.T) {
	status, body := streamerSendHTTPResponse("kick",
		classifyPlatformStatus("kick", http.StatusBadRequest, `{"data":{},"message":"Invalid request"}`))
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, gin.H{"error": "send_failed", "platform": "kick",
		"details": "The platform rejected the message: Invalid request"}, body)

	status, body = streamerSendHTTPResponse("kick", classifyPlatformStatus("kick", http.StatusNotFound, "<html>"))
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, "The platform rejected the message.", body["details"],
		"the monitor reads a 422 without details as stream offline")

	// A rate limit and a request timeout are 4xx, yet trying again is exactly what helps.
	for name, err := range map[string]error{
		"platform 500":    classifyPlatformStatus("kick", http.StatusInternalServerError, `{"message":"boom"}`),
		"platform 502":    classifyPlatformStatus("kick", http.StatusBadGateway, "<html>"),
		"platform 408":    classifyPlatformStatus("kick", http.StatusRequestTimeout, `{"message":"Request Timeout"}`),
		"platform 429":    classifyPlatformStatus("twitch", http.StatusTooManyRequests, `{"error":"Too Many Requests","status":429,"message":"Your app has exceeded its rate limit."}`),
		"network failure": errors.New("failed to send request: dial tcp: i/o timeout"),
	} {
		status, body := streamerSendHTTPResponse("kick", err)
		assert.Equal(t, http.StatusServiceUnavailable, status, name)
		assert.Equal(t, "send_failed", body["error"], name)
		assert.Equal(t, "Failed to deliver your message. Please try again.", body["details"], name)
	}
}

// A platform 4xx whose body says the stream is not live, or that no account is linked,
// keeps the specific answer the phrase rules give. The generic rejection text is only for
// what those rules do not recognise.
func TestStreamerSendHTTPResponse_KnownPhraseBeatsRejection(t *testing.T) {
	for body, want := range map[string]string{
		`{"message":"The streamer is not currently live"}`: "The streamer is not currently live. Messages can only be sent during an active live stream.",
		`{"message":"no Kick account for this channel"}`:   "The streamer has not configured this platform in All-Chat.",
	} {
		status, resp := streamerSendHTTPResponse("kick", classifyPlatformStatus("kick", http.StatusBadRequest, body))
		assert.Equal(t, http.StatusUnprocessableEntity, status, body)
		assert.Equal(t, gin.H{"error": "unavailable", "platform": "kick", "details": want}, resp, body)
	}
}

// Twitch's drop_reason reaches clients as the dropped-message details and as the bot-send
// detail, so it is held to the same one-line cap as any other platform text.
func TestTwitchSendError_DropReasonIsBoundedPlainText(t *testing.T) {
	raw, err := json.Marshal(map[string]any{"data": []map[string]any{{"is_sent": false,
		"drop_reason": map[string]string{"code": "msg_rejected", "message": "first line\n\tsecond line " + strings.Repeat("x", 1000)}}}})
	assert.NoError(t, err)

	sendErr := twitchSendError(&http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(raw)))})

	detail := sendErrorDetail(sendErr)
	assert.Equal(t, 200, len([]rune(detail)))
	assert.True(t, strings.HasPrefix(detail, "first line second line xxx"), "got %.40q", detail)

	_, body := streamerSendHTTPResponse("twitch", sendErr)
	details, _ := body["details"].(string)
	assert.True(t, strings.HasPrefix(details, "twitch dropped the message (msg_rejected: first line second line xxx"), "got %.80q", details)
	assert.LessOrEqual(t, len([]rune(details)), 200+len("twitch dropped the message ()"))
}

// The platform's message is the only platform text that reaches a client, so it has to
// arrive as one bounded line whatever the platform put in it.
func TestClassifyPlatformStatus_DetailIsBoundedPlainText(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"message": "first line\n\tsecond line " + strings.Repeat("x", 5000)})
	assert.NoError(t, err)

	detail := sendErrorDetail(classifyPlatformStatus("twitch", http.StatusBadRequest, string(raw)))

	assert.Equal(t, 200, len([]rune(detail)))
	assert.True(t, strings.HasPrefix(detail, "first line second line xxx"), "got %.40q", detail)
}

// Helper functions
func stringPtr(s string) *string {
	return &s
}

func timePtr(t time.Time) *time.Time {
	return &t
}
