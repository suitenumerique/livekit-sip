// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package sip

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livekit/protocol/logger"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/config"
	meetapi "github.com/livekit/sip/pkg/meet"
	"github.com/livekit/sip/pkg/sip/lobby"
	lkc "github.com/livekit/sip/pkg/sip/pipeline/elements/livekitcompositor"
	"github.com/livekit/sip/res"
)

func newMeetJoinCall(t *testing.T, enabled bool, handler http.HandlerFunc) (*inboundCall, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		handler(w, req)
	}))
	t.Cleanup(srv.Close)
	conf := &config.Config{Meet: config.MeetConfig{JoinURL: srv.URL + "/api/v1.0/roomkit/join/", Timeout: time.Second, LobbyEnabled: enabled}}
	c := &inboundCall{s: &Server{conf: conf, meet: meetapi.NewClient(conf.Meet)}}
	c.setLog(logger.GetLogger())
	return c, &calls
}

func respondWith(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}
}

func TestMeetJoin_LobbyDecision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		enabled  bool
		handler  http.HandlerFunc
		required bool
		fails    bool
	}{
		{"disabled", false, respondWith(http.StatusOK, `{"status":"success","lobby":"required"}`), false, false},
		{"required", true, respondWith(http.StatusOK, `{"status":"success","lobby":"required"}`), true, false},
		{"bypass", true, respondWith(http.StatusOK, `{"status":"success","lobby":"bypass"}`), false, false},
		{"no lobby field", true, respondWith(http.StatusOK, `{"status":"success"}`), false, false},
		{"unknown pin", true, respondWith(http.StatusNotFound, `{"detail":"No room found for this PIN code."}`), false, false},
		{"bad pin length", true, respondWith(http.StatusBadRequest, `{"pin_code":["Ensure this field has at least 10 characters."]}`), false, false},
		{"meet error", true, respondWith(http.StatusInternalServerError, ``), false, true},
		{"meet error while disabled", false, respondWith(http.StatusInternalServerError, ``), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := newMeetJoinCall(t, tc.enabled, tc.handler)
			required, err := c.meetJoin(context.Background(), "1234567890")
			require.Equal(t, tc.required, required)
			require.Equal(t, tc.fails, err != nil, "error: %v", err)
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestMeetJoin_SkippedWithoutClientOrPin(t *testing.T) {
	c, calls := newMeetJoinCall(t, true, respondWith(http.StatusInternalServerError, ``))
	required, err := c.meetJoin(context.Background(), "")
	require.NoError(t, err)
	require.False(t, required)
	require.Zero(t, calls.Load())

	c.s.meet = nil
	required, err = c.meetJoin(context.Background(), "1234567890")
	require.NoError(t, err)
	require.False(t, required)
	require.Zero(t, calls.Load())
}

func TestMeetJoin_UnreachableMeetFailsOnlyWithTheLobby(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for _, enabled := range []bool{false, true} {
		conf := &config.Config{Meet: config.MeetConfig{JoinURL: closed.URL + "/join/", Timeout: time.Second, LobbyEnabled: enabled}}
		c := &inboundCall{s: &Server{conf: conf, meet: meetapi.NewClient(conf.Meet)}}
		c.setLog(logger.GetLogger())
		_, err := c.meetJoin(context.Background(), "1234567890")
		require.Equal(t, enabled, err != nil, "lobby enabled: %v", enabled)
	}
}

func TestPromptScreens_LobbyViews(t *testing.T) {
	scr := newPromptScreens("en", 10, 3)
	for _, tc := range []struct {
		view lobby.View
		tone lkc.ScreenTone
		icon lkc.ScreenIcon
	}{
		{lobby.ViewWaiting, lkc.ToneWaiting, lkc.IconUserPlus},
		{lobby.ViewNoAdmin, lkc.ToneWaiting, lkc.IconUserSearch},
		{lobby.ViewAccepted, lkc.ToneSuccess, lkc.IconUserCheck},
		{lobby.ViewDenied, lkc.ToneError, lkc.IconUserX},
		{lobby.ViewNoAnswer, lkc.ToneAccent, lkc.IconUser},
	} {
		s := scr.lobby(tc.view)
		require.Equal(t, tc.tone, s.Tone, "view %d", tc.view)
		require.Equal(t, tc.icon, s.Icon, "view %d", tc.view)
		require.Empty(t, s.Eyebrow, "view %d", tc.view)
	}
	require.Len(t, scr.lobby(lobby.ViewNoAnswer).Footer, 1)
	require.Equal(t, "1", scr.lobby(lobby.ViewNoAnswer).Footer[0].Key)
}

func TestMediaRes_LobbyPrompts(t *testing.T) {
	for _, lang := range []string{"fr", "en"} {
		for _, name := range []string{"waiting", "noadmin", "accepted", "denied", "no_answer"} {
			data, err := res.Lang.ReadFile(fmt.Sprintf("lang/%s/%s.flac", lang, name))
			require.NoError(t, err)
			require.True(t, bytes.HasPrefix(data, []byte("fLaC")), "%s/%s", lang, name)
		}
	}
	r := mediaRes{waitingFd: 11, noAdminFd: 12, acceptedFd: 13, deniedFd: 14, noAnswerFd: 15}
	require.Equal(t, 11, r.lobbyFd(lobby.PromptWaiting))
	require.Equal(t, 12, r.lobbyFd(lobby.PromptNoAdmin))
	require.Equal(t, 13, r.lobbyFd(lobby.PromptAccepted))
	require.Equal(t, 14, r.lobbyFd(lobby.PromptDenied))
	require.Equal(t, 15, r.lobbyFd(lobby.PromptNoAnswer))
}

func TestLobbyUsernameIsTheParticipantName(t *testing.T) {
	require.Equal(t, "Room 1", lobbyUsername(&ParticipantConfig{Identity: "sip_room1", Name: "Room 1"}))
	require.Equal(t, "sip_room1", lobbyUsername(&ParticipantConfig{Identity: "sip_room1"}))
}
