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

package clients

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"go.uber.org/zap"
)

// newTestTwitchClient points every Twitch request (token and Helix) at srv.
func newTestTwitchClient(t *testing.T, srv *httptest.Server) *TwitchClipsClient {
	t.Helper()
	target, _ := url.Parse(srv.URL)
	c := NewTwitchClipsClient("id", "secret", zap.NewNop())
	c.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
	return c
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGetStreamStartedAt(t *testing.T) {
	streams := `{"data":[{"started_at":"2026-10-16T12:57:00Z"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
		case "/helix/streams":
			if r.URL.Query().Get("user_login") != "lejoe_ttv" {
				t.Errorf("unexpected user_login %q", r.URL.Query().Get("user_login"))
			}
			_, _ = w.Write([]byte(streams))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newTestTwitchClient(t, srv)

	got, err := c.GetStreamStartedAt(t.Context(), "lejoe_ttv")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 10, 16, 12, 57, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("live stream start = %v, want %v", got, want)
	}

	streams = `{"data":[]}`
	got, err = c.GetStreamStartedAt(t.Context(), "lejoe_ttv")
	if err != nil || !got.IsZero() {
		t.Fatalf("offline channel must return zero time, got %v, %v", got, err)
	}
}

// Twitch can kill an app token long before its expiry. Every Helix call must
// then fetch a fresh one and retry, not keep failing until the pod restarts.
func TestHelixCallsRecoverFromInvalidatedToken(t *testing.T) {
	tokens := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			tokens++
			_, _ = w.Write([]byte(`{"access_token":"fresh","expires_in":3600}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer fresh" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/helix/users":
			_, _ = w.Write([]byte(`{"data":[{"id":"42"}]}`))
		case "/helix/clips":
			_, _ = w.Write([]byte(`{"data":[{"id":"ClipOne"}]}`))
		case "/helix/streams":
			_, _ = w.Write([]byte(`{"data":[{"started_at":"2026-10-16T12:57:00Z"}]}`))
		}
	}))
	defer srv.Close()
	c := newTestTwitchClient(t, srv)
	kill := func() { c.accessToken, c.tokenExpiry = "dead", time.Now().Add(time.Hour) }

	kill()
	if id, err := c.GetUserID(t.Context(), "lejoe_ttv"); err != nil || id != "42" {
		t.Fatalf("GetUserID = %q, %v", id, err)
	}
	kill()
	if clips, err := c.GetClips(t.Context(), "42", time.Time{}, time.Time{}, 5); err != nil || len(clips) != 1 {
		t.Fatalf("GetClips = %v, %v", clips, err)
	}
	kill()
	if at, err := c.GetStreamStartedAt(t.Context(), "lejoe_ttv"); err != nil || at.IsZero() {
		t.Fatalf("GetStreamStartedAt = %v, %v", at, err)
	}
	if tokens != 3 {
		t.Fatalf("fetched %d tokens, want one per killed token (3)", tokens)
	}
}

// A 401 that survives a fresh token is a real failure, reported once.
func TestHelixCallGivesUpAfterOneRetry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		calls++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	if _, err := newTestTwitchClient(t, srv).GetUserID(t.Context(), "lejoe_ttv"); err == nil {
		t.Fatal("want an error when Twitch keeps answering 401")
	}
	if calls != 2 {
		t.Fatalf("made %d Helix calls, want 2", calls)
	}
}
