package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caesar/all-chat/services/moderation-service/audit"
	"github.com/caesar/all-chat/services/moderation-service/clients"
	"github.com/caesar/all-chat/services/moderation-service/models"
	"github.com/caesar/all-chat/services/moderation-service/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// fakeChinfoDispatcher records the channel-info calls and answers each method with a canned
// result or error, so the handler branches are exercised without a platform.
type fakeChinfoDispatcher struct {
	currentRes models.ChannelInfoResult
	currentErr error
	updateRes  models.ChannelInfoResult
	updateErr  error
	search     []models.ChannelInfoCategory
	searchErr  error

	updateCalls int
	gotUpdate   models.ChannelInfoUpdate
	gotPlatform string
	gotChannel  string
	gotOwner    string
}

func (f *fakeChinfoDispatcher) Current(_ context.Context, ownerUserID, platform, channelID string) (models.ChannelInfoResult, error) {
	f.gotOwner, f.gotPlatform, f.gotChannel = ownerUserID, platform, channelID
	return f.currentRes, f.currentErr
}

func (f *fakeChinfoDispatcher) Update(_ context.Context, ownerUserID, platform, channelID string, upd models.ChannelInfoUpdate) (models.ChannelInfoResult, error) {
	f.gotOwner, f.gotPlatform, f.gotChannel = ownerUserID, platform, channelID
	f.updateCalls++
	f.gotUpdate = upd
	return f.updateRes, f.updateErr
}

func (f *fakeChinfoDispatcher) SearchCategories(context.Context, string, string, string, string) ([]models.ChannelInfoCategory, error) {
	return f.search, f.searchErr
}

// fakeChinfoScopes answers the capability checker; unused by these endpoints directly but
// needed so the Handler's setter has something meaningful.
type fakeChinfoScopes struct{}

func (fakeChinfoScopes) CanEditChannelInfo(context.Context, string, string, string) (bool, error) {
	return true, nil
}

// fakeChinfoGate is the ADR-0095 gate stand-in.
type fakeChinfoGate struct {
	enabled bool
	err     error
}

func (f fakeChinfoGate) ChannelInfoEnabled(context.Context, string) (bool, error) {
	return f.enabled, f.err
}

func chinfoTestHandler(t *testing.T, disp models.ChannelInfoDispatcher, gate fakeChinfoGate, auth *fakeAuthorizer) (*Handler, *fakeRecorder) {
	t.Helper()
	rec := &fakeRecorder{}
	h := New(auth, &fakeEmitter{}, rec, NoScopeChecker{}, DryRunDispatcher{}, zap.NewNop())
	h.SetChannelInfoDispatcher(disp)
	h.SetChannelInfoScopeChecker(fakeChinfoScopes{})
	h.SetChannelInfoGate(gate)
	return h, rec
}

func chinfoBody(t *testing.T, resp *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	return body
}

func chinfoOwnerAccess() *repository.OverlayAccess {
	return &repository.OverlayAccess{
		OwnerUserID:    ownerID,
		OwnerIsPremium: true,
		Role:           repository.RoleOwner,
	}
}

func chinfoModeratorAccess(chinfo bool) *repository.OverlayAccess {
	return &repository.OverlayAccess{
		OwnerUserID:    ownerID,
		OwnerIsPremium: true,
		Role:           repository.RoleModerator,
		GrantID:        "g1",
		ChannelInfo:    chinfo,
	}
}

func TestChannelInfo_OwnerReadsCurrentState(t *testing.T) {
	disp := &fakeChinfoDispatcher{currentRes: models.ChannelInfoResult{
		Info:             models.ChannelInfo{Title: "Hello", CategoryID: "42", CategoryName: "Just Chatting"},
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerID,
	}}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel", "")

	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	body := chinfoBody(t, resp)
	assert.Equal(t, "Hello", body["title"])
	assert.Equal(t, "42", body["category_id"])
	assert.Equal(t, "Just Chatting", body["category_name"])
	assert.Equal(t, float64(1), body["outcome"])

	assert.Equal(t, "twitch", disp.gotPlatform)
	assert.Equal(t, "somechannel", disp.gotChannel)
	// The read runs with the OWNER's credential even for the owner themselves.
	assert.Equal(t, ownerID, disp.gotOwner)

	require.Len(t, rec.entries, 1)
	assert.Equal(t, string(models.ActionChannelInfo), rec.entries[0].Action)
	assert.Equal(t, audit.OutcomeSuccess, rec.entries[0].Outcome)
	assert.Equal(t, ownerID, rec.entries[0].CredentialUserID)
}

func TestChannelInfo_OwnerPatchPerformsUpdate(t *testing.T) {
	title := "New title"
	disp := &fakeChinfoDispatcher{updateRes: models.ChannelInfoResult{
		Info:             models.ChannelInfo{Title: title},
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerID,
	}}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel",
		`{"title":"New title"}`)

	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assert.Equal(t, 1, disp.updateCalls)
	assert.NotNil(t, disp.gotUpdate.Title)
	assert.Equal(t, title, *disp.gotUpdate.Title)

	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomeSuccess, rec.entries[0].Outcome)
}

func TestChannelInfo_ModeratorWithoutGrantIsDenied(t *testing.T) {
	disp := &fakeChinfoDispatcher{}
	auth := &fakeAuthorizer{access: chinfoModeratorAccess(false), owns: true,
		isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, strangerID(), "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel",
		`{"title":"New title"}`)

	assert.Equal(t, http.StatusForbidden, resp.Code)
	assert.Equal(t, 0, disp.updateCalls, "a refused request must not reach the platform")
	// A legitimate caller's denial is audited like every other denial (ADR-0048).
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomeDenied, rec.entries[0].Outcome)
}

func TestChannelInfo_ModeratorWithGrantActsOnOwnerCredential(t *testing.T) {
	disp := &fakeChinfoDispatcher{updateRes: models.ChannelInfoResult{
		Info:             models.ChannelInfo{Title: "New title"},
		Outcome:          models.DispatchPerformed,
		CredentialUserID: ownerID,
	}}
	auth := &fakeAuthorizer{access: chinfoModeratorAccess(true),
		isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, strangerID(), "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel",
		`{"title":"New title"}`)

	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.Len(t, rec.entries, 1)
	// ADR-0095 inversion: the moderator acts, the OWNER's credential performs the call.
	assert.Equal(t, strangerID(), rec.entries[0].ActorUserID)
	assert.Equal(t, ownerID, rec.entries[0].CredentialUserID)
	assert.Equal(t, ownerID, disp.gotOwner, "the dispatcher must resolve the owner's credential")
}

func TestChannelInfo_GateClosedForOwnerIsDenied(t *testing.T) {
	disp := &fakeChinfoDispatcher{}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: false}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel", "")

	assert.Equal(t, http.StatusForbidden, resp.Code)
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomeDenied, rec.entries[0].Outcome)
}

func TestChannelInfo_GateErrorFailsClosed(t *testing.T) {
	disp := &fakeChinfoDispatcher{}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{err: errors.New("cache down")}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel", "")

	assert.Equal(t, http.StatusInternalServerError, resp.Code)
	assert.Equal(t, 0, disp.updateCalls)
	assert.Empty(t, rec.entries)
}

func TestChannelInfo_NoCredentialReturnsReauthShape(t *testing.T) {
	disp := &fakeChinfoDispatcher{currentErr: models.ErrChannelInfoNoCredential}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel", "")

	require.Equal(t, http.StatusForbidden, resp.Code)
	body := chinfoBody(t, resp)
	assert.Equal(t, true, body["requires_reauth"])
	assert.Equal(t, "connect_required", body["code"])
	assert.Equal(t, models.RequiredChannelInfoScope("twitch"), body["missing_scopes"].([]any)[0].(string))
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomeNoCredential, rec.entries[0].Outcome)
}

func TestChannelInfo_MissingScopeReturnsReauthShape(t *testing.T) {
	disp := &fakeChinfoDispatcher{currentErr: models.ErrChannelInfoMissingScope}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel", "")

	require.Equal(t, http.StatusForbidden, resp.Code)
	body := chinfoBody(t, resp)
	assert.Equal(t, true, body["requires_reauth"])
	assert.Nil(t, body["code"], "the missing-scope case deliberately introduces no new code constant")
	assert.Equal(t, models.RequiredChannelInfoScope("twitch"), body["missing_scopes"].([]any)[0].(string))
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomeReauthRequired, rec.entries[0].Outcome)
}

func TestChannelInfo_UnsupportedPlatformIs422(t *testing.T) {
	disp := &fakeChinfoDispatcher{}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"tiktok|tt": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=tiktok&channel_id=tt", "")

	assert.Equal(t, http.StatusUnprocessableEntity, resp.Code)
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomeDenied, rec.entries[0].Outcome)
}

func TestChannelInfo_UnsupportedFieldIs422(t *testing.T) {
	disp := &fakeChinfoDispatcher{updateErr: models.ErrChannelInfoUnsupportedField}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"kick|kc": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=kick&channel_id=kc",
		`{"description":"nope"}`)

	require.Equal(t, http.StatusUnprocessableEntity, resp.Code)
	body := chinfoBody(t, resp)
	assert.Equal(t, "unsupported_field", body["code"])
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomeDenied, rec.entries[0].Outcome)
}

func TestChannelInfo_EmptyUpdateIs422(t *testing.T) {
	disp := &fakeChinfoDispatcher{updateErr: models.ErrChannelInfoEmptyUpdate}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel",
		`{}`)

	require.Equal(t, http.StatusUnprocessableEntity, resp.Code)
	body := chinfoBody(t, resp)
	assert.Equal(t, "empty_update", body["code"])
	require.Len(t, rec.entries, 1)
}

func TestChannelInfo_NoRoleIsDeniedAndNotAudited(t *testing.T) {
	disp := &fakeChinfoDispatcher{}
	auth := &fakeAuthorizer{isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, strangerID(), "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel", "")

	assert.Equal(t, http.StatusForbidden, resp.Code)
	assert.Empty(t, rec.entries)
}

func TestChannelInfo_RateLimitedIs429(t *testing.T) {
	for _, err := range []error{clients.ErrRateLimited, clients.ErrKickRateLimited, clients.ErrYouTubeQuotaExceeded} {
		disp := &fakeChinfoDispatcher{updateErr: err}
		auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
		h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
		r := newTestRouter(h, ownerID, "")

		resp := do(r, http.MethodPatch,
			"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel",
			`{"title":"x"}`)

		assert.Equal(t, http.StatusTooManyRequests, resp.Code, err.Error())
		require.Len(t, rec.entries, 1)
		assert.Equal(t, audit.OutcomePlatformError, rec.entries[0].Outcome)
	}
}

func TestChannelInfo_PlatformErrorIs502(t *testing.T) {
	disp := &fakeChinfoDispatcher{updateErr: errors.New("helix exploded")}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel",
		`{"title":"x"}`)

	assert.Equal(t, http.StatusBadGateway, resp.Code)
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomePlatformError, rec.entries[0].Outcome)
}

func TestChannelInfo_PatchBindsEveryWireField(t *testing.T) {
	disp := &fakeChinfoDispatcher{updateRes: models.ChannelInfoResult{Outcome: models.DispatchPerformed, CredentialUserID: ownerID}}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, _ := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=twitch&channel_id=somechannel",
		`{"title":"t","category_id":"42","language":"de","description":"d"}`)

	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.NotNil(t, disp.gotUpdate.Title)
	require.NotNil(t, disp.gotUpdate.CategoryID, "category_id from the wire must reach the dispatcher")
	assert.Equal(t, "42", *disp.gotUpdate.CategoryID)
	require.NotNil(t, disp.gotUpdate.Language)
	require.NotNil(t, disp.gotUpdate.Description)
}

func TestChannelInfo_YouTubeNotLiveIs409(t *testing.T) {
	disp := &fakeChinfoDispatcher{updateErr: fmt.Errorf("youtube channel not live: %w", clients.ErrYouTubeNotLive)}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"youtube|UCx": true}}
	h, rec := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodPatch,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info?platform=youtube&channel_id=UCx",
		`{"title":"x"}`)

	assert.Equal(t, http.StatusConflict, resp.Code, resp.Body.String())
	assert.Equal(t, "not_live", chinfoBody(t, resp)["code"])
	require.Len(t, rec.entries, 1)
	assert.Equal(t, audit.OutcomePlatformError, rec.entries[0].Outcome)
}

func TestChannelInfo_SearchCategories(t *testing.T) {
	disp := &fakeChinfoDispatcher{search: []models.ChannelInfoCategory{{ID: "42", Name: "Just Chatting"}}}
	auth := &fakeAuthorizer{owns: true, isSource: map[string]bool{"twitch|somechannel": true}}
	h, _ := chinfoTestHandler(t, disp, fakeChinfoGate{enabled: true}, auth)
	r := newTestRouter(h, ownerID, "")

	resp := do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info/categories?platform=twitch&channel_id=somechannel&query=just", "")

	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	body := chinfoBody(t, resp)
	cats := body["categories"].([]any)
	require.Len(t, cats, 1)
	assert.Equal(t, "Just Chatting", cats[0].(map[string]any)["name"])

	// A missing query is a 400, not a platform call.
	resp = do(r, http.MethodGet,
		"/api/v1/moderation/overlays/"+overlayID+"/channel-info/categories?platform=twitch&channel_id=somechannel", "")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}
