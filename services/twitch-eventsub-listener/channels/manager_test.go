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

package channels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/caesar/all-chat/services/twitch-eventsub-listener/status"
	"github.com/caesar/all-chat/shared/listener"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// recordingCallback records the (broadcasterID, action) pairs the manager invokes, in order.
// err, when set, is returned from every call so tests can exercise failure handling.
type recordingCallback struct {
	mu      sync.Mutex
	actions []string // "action:broadcasterID"
	err     error
}

func (r *recordingCallback) fn(broadcasterID, _ string, action string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actions = append(r.actions, action+":"+broadcasterID)
	return r.err
}

func (r *recordingCallback) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.actions))
	copy(out, r.actions)
	return out
}

func demandFor(sourceIDs ...string) map[string]listener.DemandedSource {
	d := make(map[string]listener.DemandedSource, len(sourceIDs))
	for _, s := range sourceIDs {
		d[s] = listener.DemandedSource{SourceID: s}
	}
	return d
}

// TestReconcileChat_SubscribesWhenScopedAndDemanded verifies a chat subscription is created
// only when the channel has the chat scope AND live-overlay demand.
func TestReconcileChat_SubscribesWhenScopedAndDemanded(t *testing.T) {
	cb := &recordingCallback{}
	m := NewManager(nil, zap.NewNop(), &countingResolver{}, nil, time.Minute)
	m.SetSubscriptionCallback(cb.fn)

	m.channels["111"] = &Channel{BroadcasterID: "111", BroadcasterName: "scoped", SourceIDs: []string{"s1"}, HasChatScope: true}
	m.channels["222"] = &Channel{BroadcasterID: "222", BroadcasterName: "noscope", SourceIDs: []string{"s2"}, HasChatScope: false}

	m.mu.Lock()
	m.reconcileChatLocked(demandFor("s1", "s2"))
	m.mu.Unlock()

	got := cb.snapshot()
	if len(got) != 1 || got[0] != "subscribe_chat:111" {
		t.Fatalf("want exactly [subscribe_chat:111], got %v", got)
	}
	if !m.channels["111"].ChatActive {
		t.Fatal("scoped+demanded channel should be marked ChatActive")
	}
	if m.channels["222"].ChatActive {
		t.Fatal("unscoped channel must not become ChatActive")
	}
}

// TestReconcileChat_UnsubscribesAndPublishesOffline verifies that when demand drops, the chat
// subscription is torn down AND an "offline" platform:status is published keyed by the
// lowercased login, so the overlay indicator clears.
func TestReconcileChat_UnsubscribesAndPublishesOffline(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	// Subscribe before triggering so we don't miss the message.
	sub := rc.Subscribe(context.Background(), status.PlatformStatusChannel)
	defer sub.Close()
	if _, err := sub.Receive(context.Background()); err != nil {
		t.Fatal(err)
	}
	msgs := sub.Channel()

	cb := &recordingCallback{}
	m := NewManager(nil, zap.NewNop(), &countingResolver{}, nil, time.Minute)
	m.SetSubscriptionCallback(cb.fn)
	m.SetStatusPublisher(status.NewPublisher(rc, zap.NewNop()))

	// Channel currently reading chat ("CaesarLP" mixed-case to prove lowercasing) but demand gone.
	m.channels["111"] = &Channel{BroadcasterID: "111", BroadcasterName: "CaesarLP", SourceIDs: []string{"s1"}, HasChatScope: true, ChatActive: true}

	// An explicit empty (non-nil) demand map means "no demand" (nil would fail open).
	m.mu.Lock()
	m.reconcileChatLocked(map[string]listener.DemandedSource{})
	m.mu.Unlock()

	if got := cb.snapshot(); len(got) != 1 || got[0] != "unsubscribe_chat:111" {
		t.Fatalf("want exactly [unsubscribe_chat:111], got %v", got)
	}
	if m.channels["111"].ChatActive {
		t.Fatal("channel should no longer be ChatActive after teardown")
	}

	select {
	case msg := <-msgs:
		var sm status.Message
		if err := json.Unmarshal([]byte(msg.Payload), &sm); err != nil {
			t.Fatalf("bad status payload: %v", err)
		}
		if sm.Platform != "twitch" || sm.ChannelID != "caesarlp" || sm.Status != "offline" {
			t.Fatalf("unexpected status: %+v", sm)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected an offline platform:status publish, got none")
	}
}

// TestReconcileChat_ScopeFailureKeepsChatInactive verifies the prod-incident behavior
// (overlay 36847b00): when subscribe_chat fails — a Twitch 403 scope rejection surfacing
// as a callback error — the channel must NOT be marked ChatActive. Marking it active with
// no subscription wrote a chat-ownership claim, excluded IRC (enforce mode), and silently
// dropped all Twitch chat; the repair pass also suppressed its own error. ChatActive must
// stay false so the repair pass keeps retrying, and an "offline" status carrying the
// re-auth hint must be published so the overlay shows the red Auth Required indicator.
func TestReconcileChat_ScopeFailureKeepsChatInactive(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	sub := rc.Subscribe(context.Background(), status.PlatformStatusChannel)
	defer sub.Close()
	if _, err := sub.Receive(context.Background()); err != nil {
		t.Fatal(err)
	}
	msgs := sub.Channel()

	cb := &recordingCallback{err: fmt.Errorf("broadcaster 1532957417: %w", ErrChatScopesMissing)}
	m := NewManager(nil, zap.NewNop(), &countingResolver{}, nil, time.Minute)
	m.SetSubscriptionCallback(cb.fn)
	m.SetStatusPublisher(status.NewPublisher(rc, zap.NewNop()))

	m.channels["111"] = &Channel{BroadcasterID: "111", BroadcasterName: "scopedchan", SourceIDs: []string{"s1"}, HasChatScope: true, ChatActive: false}

	m.mu.Lock()
	m.reconcileChatLocked(demandFor("s1"))
	m.mu.Unlock()

	if got := cb.snapshot(); len(got) != 1 || got[0] != "subscribe_chat:111" {
		t.Fatalf("want exactly [subscribe_chat:111], got %v", got)
	}
	if m.channels["111"].ChatActive {
		t.Fatal("channel with a failed chat subscription must NOT be marked ChatActive (prod incident 36847b00)")
	}

	select {
	case msg := <-msgs:
		var sm status.Message
		if err := json.Unmarshal([]byte(msg.Payload), &sm); err != nil {
			t.Fatalf("bad status payload: %v", err)
		}
		if sm.Platform != "twitch" || sm.ChannelID != "scopedchan" || sm.Status != "offline" {
			t.Fatalf("want twitch/scopedchan/offline, got %v", sm)
		}
		if !strings.Contains(strings.ToLower(sm.ErrorMessage), "oauth") {
			t.Fatalf("offline status must carry the OAuth re-auth hint, got %q", sm.ErrorMessage)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected an offline status message after subscribe_chat failure")
	}
}

// TestReconcileChat_TransientFailurePublishesNoAuthMessage verifies the companion
// rule for the same path: a generic callback error (Twitch 5xx, 429, network) must
// NOT publish the OAuth-hinted offline status. During a Twitch outage every channel
// fails subscribe at once, and a streamer told to re-auth when their grant is fine
// can never fix anything — that is how a platform hiccup turns into support tickets.
func TestReconcileChat_TransientFailurePublishesNoAuthMessage(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()

	sub := rc.Subscribe(context.Background(), status.PlatformStatusChannel)
	defer sub.Close()
	if _, err := sub.Receive(context.Background()); err != nil {
		t.Fatal(err)
	}
	msgs := sub.Channel()

	cb := &recordingCallback{err: errors.New("twitch api: 503 service unavailable")}
	m := NewManager(nil, zap.NewNop(), &countingResolver{}, nil, time.Minute)
	m.SetSubscriptionCallback(cb.fn)
	m.SetStatusPublisher(status.NewPublisher(rc, zap.NewNop()))

	m.channels["111"] = &Channel{BroadcasterID: "111", BroadcasterName: "scopedchan", SourceIDs: []string{"s1"}, HasChatScope: true, ChatActive: false}

	m.mu.Lock()
	m.reconcileChatLocked(demandFor("s1"))
	m.mu.Unlock()

	if m.channels["111"].ChatActive {
		t.Fatal("a transient failure must not be marked ChatActive either")
	}

	select {
	case msg := <-msgs:
		t.Fatalf("a transient failure must not publish a status, got %s", msg.Payload)
	case <-time.After(300 * time.Millisecond):
		// expected: nothing published
	}
}

// countingResolver counts GetUserIDByLogin calls to verify caching.
type countingResolver struct {
	calls atomic.Int64
	id    string
	err   error
}

func (r *countingResolver) GetUserIDByLogin(_ context.Context, _ string) (string, error) {
	r.calls.Add(1)
	return r.id, r.err
}

// TestResolveBroadcasterID_CachesPositive verifies a successful login→id resolution is
// cached, so repeated syncs don't re-hit the Twitch API for the same channel.
func TestResolveBroadcasterID_CachesPositive(t *testing.T) {
	r := &countingResolver{id: "12345"}
	m := NewManager(nil, zap.NewNop(), r, nil, time.Minute)

	for i := 0; i < 3; i++ {
		id, err := m.resolveBroadcasterID(context.Background(), "caesarlp")
		if err != nil || id != "12345" {
			t.Fatalf("resolve %d: id=%q err=%v", i, id, err)
		}
	}
	if got := r.calls.Load(); got != 1 {
		t.Fatalf("resolver called %d times, want 1 (positive cache)", got)
	}
}

// ageNegativeCache moves a login's negative-cache entry d into the past, standing in for d of
// wall-clock time since the failed resolve.
func ageNegativeCache(m *Manager, login string, d time.Duration) {
	m.resolveMu.Lock()
	defer m.resolveMu.Unlock()
	m.resolveNeg[login] = m.resolveNeg[login].Add(-d)
}

// Twitch answering "no such user" is a fact about the login (deleted or renamed account), so it
// stays cached for the full resolveNegativeTTL instead of costing a Helix call every sync.
func TestResolveBroadcasterID_UserNotFoundCachedForAnHour(t *testing.T) {
	r := &countingResolver{err: fmt.Errorf("%w: deleteduser", ErrUserNotFound)}
	m := NewManager(nil, zap.NewNop(), r, nil, time.Minute)
	resolve := func() {
		t.Helper()
		if _, err := m.resolveBroadcasterID(context.Background(), "deleteduser"); err == nil {
			t.Fatal("expected an error for a login Twitch does not know")
		}
	}

	resolve()
	ageNegativeCache(m, "deleteduser", 59*time.Minute)
	resolve()
	if got := r.calls.Load(); got != 1 {
		t.Fatalf("resolver called %d times within the hour, want 1 (negative cache)", got)
	}

	ageNegativeCache(m, "deleteduser", 2*time.Minute)
	resolve()
	if got := r.calls.Load(); got != 2 {
		t.Fatalf("resolver called %d times after the hour, want 2 (the entry expires)", got)
	}
}

// ageResolvePause moves the shared resolve pause d into the past, standing in for d of wall-clock
// time since the failed probe.
func ageResolvePause(m *Manager, d time.Duration) {
	m.resolveMu.Lock()
	defer m.resolveMu.Unlock()
	m.resolvePausedUntil = m.resolvePausedUntil.Add(-d)
}

// On 2026-11-03 Twitch rejected the app token for hours. A rejected token, a 429, a 5xx or a
// network error is a condition of Helix or of our token, so it holds for every login at once:
// one failed probe must stand for all of them. A pod restarted in that outage has every active
// login unresolved, and retrying each one, each also requesting a fresh app token, would add
// load to the outage and stall the sync pass.
func TestResolveBroadcasterID_TransientFailurePausesEveryLogin(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	r := &countingResolver{err: errors.New("API returned status 401: invalid OAuth token")}
	m := NewManager(nil, zap.New(core), r, nil, time.Minute)
	ctx := context.Background()
	resolveAll := func(logins ...string) {
		t.Helper()
		for _, login := range logins {
			if _, err := m.resolveBroadcasterID(ctx, login); err == nil {
				t.Fatalf("resolve %q: expected an error while Twitch rejects the app token", login)
			}
		}
	}

	resolveAll("alpha", "beta", "alpha", "gamma")
	if got := r.calls.Load(); got != 1 {
		t.Errorf("Helix called %d times for four resolves in one pause window, want 1 probe", got)
	}
	warns := logs.All()
	if len(warns) != 1 || warns[0].ContextMap()["channel"] != "alpha" ||
		!strings.Contains(fmt.Sprint(warns[0].ContextMap()["error"]), "status 401") {
		t.Errorf("want one warning for the window, naming the probed channel and the cause, got %v", warns)
	}

	ageResolvePause(m, 2*time.Minute)
	resolveAll("beta", "gamma", "alpha")
	if got := r.calls.Load(); got != 2 {
		t.Errorf("Helix called %d times over two pause windows, want 2 (one probe each)", got)
	}
	if got := logs.Len(); got != 2 {
		t.Errorf("%d warnings over two pause windows, want 2 (one per failed probe, none per skipped channel)", got)
	}
}

// The pause must end by itself: once the window has run out the next resolve is the probe, and
// when it succeeds every other login goes through in the same pass, including the one whose
// failure started the pause.
func TestResolveBroadcasterID_ResolvesResumeAfterPause(t *testing.T) {
	r := &countingResolver{err: errors.New("API returned status 503: service unavailable")}
	m := NewManager(nil, zap.NewNop(), r, nil, time.Minute)
	ctx := context.Background()

	if _, err := m.resolveBroadcasterID(ctx, "alpha"); err == nil {
		t.Fatal("expected an error while Helix is down")
	}

	r.id, r.err = "12345", nil
	if _, err := m.resolveBroadcasterID(ctx, "beta"); err == nil {
		t.Error("resolved another login inside the pause window, want no Helix call before the window ends")
	}

	ageResolvePause(m, 2*time.Minute)
	for _, login := range []string{"beta", "alpha"} {
		if id, err := m.resolveBroadcasterID(ctx, login); err != nil || id != "12345" {
			t.Fatalf("resolve %q after the pause: id=%q err=%v, want 12345", login, id, err)
		}
	}
}

// A login Helix rejects outright (a 400 for the request, or no such user) is that login's
// problem alone. If it armed the shared pause, one bad source sorted first would be the probe of
// every window and nothing behind it would ever resolve. Deleted and renamed accounts are
// routine, so the rejection is not a warning either: one per channel per hour would be a steady
// stream of warnings nobody has to act on.
func TestResolveBroadcasterID_RejectedLoginDoesNotPauseOthers(t *testing.T) {
	core, warns := observer.New(zap.WarnLevel)
	r := &countingResolver{err: fmt.Errorf("%w: badlogin: API returned status 400", ErrUserNotFound)}
	m := NewManager(nil, zap.New(core), r, nil, time.Minute)
	ctx := context.Background()

	if _, err := m.resolveBroadcasterID(ctx, "badlogin"); err == nil {
		t.Fatal("expected an error for a login Helix rejects")
	}
	if got := warns.All(); len(got) != 0 {
		t.Errorf("a rejected login logged %d warnings, want none (debug only): %v", len(got), got)
	}

	r.id, r.err = "12345", nil
	if id, err := m.resolveBroadcasterID(ctx, "goodlogin"); err != nil || id != "12345" {
		t.Fatalf("resolve right after another login was rejected: id=%q err=%v, want 12345", id, err)
	}

	ageNegativeCache(m, "badlogin", 59*time.Minute)
	if _, err := m.resolveBroadcasterID(ctx, "badlogin"); err == nil {
		t.Fatal("rejected login resolved within the hour, want it negatively cached")
	}
	if got := r.calls.Load(); got != 2 {
		t.Fatalf("Helix called %d times, want 2 (the rejection and the good login)", got)
	}
}

// A resolve cut off because the manager is stopping says nothing about Twitch. Classified as an
// outage it logged "resolves paused for every channel" on every shutdown and armed the pause.
func TestResolveBroadcasterID_CancelledResolveIsNotAnOutage(t *testing.T) {
	core, warns := observer.New(zap.WarnLevel)
	r := &countingResolver{err: context.Canceled}
	m := NewManager(nil, zap.New(core), r, nil, time.Minute)
	stopping, stop := context.WithCancel(context.Background())
	stop()

	if _, err := m.resolveBroadcasterID(stopping, "alpha"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation passed through", err)
	}
	if got := warns.All(); len(got) != 0 {
		t.Errorf("a cancelled resolve logged %d warnings, want none: %v", len(got), got)
	}

	r.id, r.err = "12345", nil
	for _, login := range []string{"beta", "alpha"} {
		if id, err := m.resolveBroadcasterID(context.Background(), login); err != nil || id != "12345" {
			t.Fatalf("resolve %q after a cancelled one: id=%q err=%v, want 12345 (nothing paused or cached)", login, id, err)
		}
	}
}

// TestResetTracking_ClearsChannels verifies ResetTracking drops tracked channels so a freshly
// promoted leader rebuilds subscriptions instead of skipping "already tracked" entries.
func TestResetTracking_ClearsChannels(t *testing.T) {
	m := NewManager(nil, zap.NewNop(), &countingResolver{}, nil, time.Minute)
	m.channels["111"] = &Channel{BroadcasterID: "111", ChatActive: true}
	m.channels["222"] = &Channel{BroadcasterID: "222"}

	m.ResetTracking()

	if got := m.GetActiveChannelCount(); got != 0 {
		t.Fatalf("after ResetTracking, active channels = %d, want 0", got)
	}
}

// TestTriggerSync_NonBlocking verifies TriggerSync enqueues a coalesced sync signal without
// blocking, and that a second call coalesces (does not block on the size-1 channel).
func TestTriggerSync_NonBlocking(t *testing.T) {
	m := NewManager(nil, zap.NewNop(), &countingResolver{}, nil, time.Minute)

	done := make(chan struct{})
	go func() {
		m.TriggerSync() // fills the buffer
		m.TriggerSync() // must not block (coalesces)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("TriggerSync blocked")
	}

	// One signal should be queued and drainable.
	select {
	case <-m.syncSignal:
	default:
		t.Fatal("expected a queued sync signal")
	}
}
