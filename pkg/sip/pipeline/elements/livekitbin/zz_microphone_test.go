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

package livekitbin

import (
	"testing"

	"github.com/go-gst/go-gst/gst"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/sip/meeting"
)

func TestMicrophone_ChangedSignalOnlyOnChange(t *testing.T) {
	elem, e := newClearSSRCBin(t)
	defer func() { require.NoError(t, elem.SetState(gst.StateNull)) }()

	var got []meeting.MicState
	_, err := elem.Connect("microphone-changed", func(_ *gst.Element, muted, remote, allowed bool) {
		got = append(got, meeting.MicState{Muted: muted, Remote: remote, Allowed: allowed})
	})
	require.NoError(t, err)

	e.updateMicrophone(func(s *meeting.MicState) { s.Muted = false })
	require.Empty(t, got)

	remoteMute := func(s *meeting.MicState) { s.Muted, s.Remote = true, true }
	e.updateMicrophone(remoteMute)
	e.updateMicrophone(remoteMute)
	e.updateMicrophone(func(s *meeting.MicState) { s.Allowed = false })
	require.Equal(t, []meeting.MicState{
		{Muted: true, Remote: true, Allowed: true},
		{Muted: true, Remote: true, Allowed: false},
	}, got)
}

func TestMicrophone_ToggleUnavailableBeforeJoin(t *testing.T) {
	elem, _ := newClearSSRCBin(t)
	defer func() { require.NoError(t, elem.SetState(gst.StateNull)) }()

	res, err := elem.Emit("toggle-microphone")
	require.NoError(t, err)
	require.Equal(t, int(meeting.MicUnavailable), res)
}

func TestMicrophone_NoSignalAfterClose(t *testing.T) {
	elem, e := newClearSSRCBin(t)
	defer func() { require.NoError(t, elem.SetState(gst.StateNull)) }()

	emitted := false
	_, err := elem.Connect("microphone-changed", func(_ *gst.Element, _, _, _ bool) { emitted = true })
	require.NoError(t, err)
	e.Set(RoomStateClosed)
	e.updateMicrophone(func(s *meeting.MicState) { s.Muted = true })
	require.False(t, emitted)
	require.False(t, e.pollMicrophonePermission())
}

func TestMicrophone_RepublishKeepsTheMute(t *testing.T) {
	elem, e := newClearSSRCBin(t)
	defer func() { require.NoError(t, elem.SetState(gst.StateNull)) }()

	var got []meeting.MicState
	_, err := elem.Connect("microphone-changed", func(_ *gst.Element, muted, remote, allowed bool) {
		got = append(got, meeting.MicState{Muted: muted, Remote: remote, Allowed: allowed})
	})
	require.NoError(t, err)

	e.microphoneMuted(true, true, false)
	require.True(t, e.microphonePublished(false))
	e.microphoneMuted(true, false, true)
	require.Equal(t, []meeting.MicState{{Muted: true, Remote: true, Allowed: true}}, got)

	e.microphoneMuted(false, false, false)
	e.microphoneMuted(true, false, false)
	require.True(t, e.microphonePublished(false))
	e.microphoneMuted(true, false, true)
	require.Len(t, got, 3)
	require.Equal(t, meeting.MicState{Muted: true, Allowed: true}, got[2])

	require.False(t, e.microphonePublished(true))
	require.Equal(t, meeting.MicState{Allowed: true}, got[3])
	require.False(t, e.microphonePublished(false))
	require.Len(t, got, 4)
}
