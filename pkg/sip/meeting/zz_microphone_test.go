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

package meeting

import (
	"testing"

	"github.com/livekit/protocol/livekit"
	"github.com/stretchr/testify/require"
)

var (
	micActive         = MicState{Allowed: true}
	micMutedRemotely  = MicState{Muted: true, Remote: true, Allowed: true}
	micMutedByKey     = MicState{Muted: true, Allowed: true}
	micNotAllowed     = MicState{Allowed: false}
	micNotPublished   = MicState{Muted: true, Allowed: true}
	micDisallowedMute = MicState{Muted: true, Remote: true, Allowed: false}
)

func TestMicTracker_RemoteMuteAsksForThePromptOnce(t *testing.T) {
	m := NewMicTracker()
	require.True(t, m.Update(micMutedRemotely))
	require.False(t, m.Update(micMutedRemotely))
	require.Equal(t, micMutedRemotely, m.State())
}

func TestMicTracker_MuteByKeyAsksForNoPrompt(t *testing.T) {
	m := NewMicTracker()
	require.False(t, m.Update(micMutedByKey))
	require.False(t, m.Update(micActive))
}

func TestMicTracker_RevokedPermissionAsksForNoPrompt(t *testing.T) {
	m := NewMicTracker()
	require.False(t, m.Update(micNotAllowed))
	require.False(t, m.Update(micDisallowedMute))
	require.False(t, m.Update(micNotPublished))
}

func TestMicTracker_NewRemoteMuteAfterAnUnmuteAsksForThePromptAgain(t *testing.T) {
	m := NewMicTracker()
	require.True(t, m.Update(micMutedRemotely))
	require.False(t, m.Update(micActive))
	require.True(t, m.Update(micMutedRemotely))
}

func TestMicTracker_RepublishedMutedMicrophoneAsksForNoPrompt(t *testing.T) {
	m := NewMicTracker()
	require.True(t, m.Update(micMutedRemotely))
	next, keep := micMutedRemotely.AfterPublish(false)
	require.True(t, keep)
	require.False(t, m.Update(next))
}

func TestMicState_AfterPublishKeepsAMutedMicrophoneMuted(t *testing.T) {
	for _, st := range []MicState{
		{Muted: true, Remote: true, Allowed: true},
		{Muted: true, Allowed: true},
	} {
		next, keep := st.AfterPublish(false)
		require.True(t, keep)
		require.Equal(t, st, next)
	}
	next, keep := MicState{Allowed: true}.AfterPublish(false)
	require.False(t, keep)
	require.Equal(t, MicState{Allowed: true}, next)
	next, keep = MicState{Muted: true, Allowed: true}.AfterPublish(true)
	require.False(t, keep)
	require.Equal(t, MicState{Allowed: true}, next)
}

func TestMicAllowed(t *testing.T) {
	require.True(t, MicAllowed(nil))
	require.True(t, MicAllowed(&livekit.ParticipantPermission{CanPublish: true}))
	require.False(t, MicAllowed(&livekit.ParticipantPermission{CanPublish: false}))
	require.True(t, MicAllowed(&livekit.ParticipantPermission{
		CanPublish:        true,
		CanPublishSources: []livekit.TrackSource{livekit.TrackSource_CAMERA, livekit.TrackSource_MICROPHONE},
	}))
	require.False(t, MicAllowed(&livekit.ParticipantPermission{
		CanPublish:        true,
		CanPublishSources: []livekit.TrackSource{livekit.TrackSource_CAMERA, livekit.TrackSource_SCREEN_SHARE},
	}))
}

func TestCommandFor(t *testing.T) {
	require.Equal(t, CommandToggleMicrophone, CommandFor('1'))
	for _, d := range []byte("023456789*#") {
		require.Equal(t, CommandNone, CommandFor(d), "digit %c", d)
	}
}

func TestMicToggleNames(t *testing.T) {
	require.Equal(t, "muted", MicMuted.String())
	require.Equal(t, "unmuted", MicUnmuted.String())
	require.Equal(t, "not-allowed", MicNotAllowed.String())
	require.Equal(t, "unavailable", MicUnavailable.String())
}
