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
	"syscall"
	"testing"
	"time"

	"github.com/livekit/media-sdk/dtmf"
	"github.com/livekit/protocol/logger"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/config"
	"github.com/livekit/sip/pkg/sip/meeting"
	"github.com/livekit/sip/res"
)

func newMeetingTestCall() *inboundCall {
	c := &inboundCall{
		s:      &Server{conf: &config.Config{Lang: "en"}},
		dtmf:   make(chan dtmf.Event, 10),
		medias: &MediaOrchestrator{},
	}
	c.setLog(logger.GetLogger())
	c.mic = newMicControl(c)
	return c
}

func TestHandleDTMF_KeysGoToThePromptBeforeTheMeeting(t *testing.T) {
	c := newMeetingTestCall()
	c.handleDTMF(dtmf.Event{Digit: '1'})
	require.Len(t, c.dtmf, 1)
}

func TestHandleDTMF_KeysStayInTheMeeting(t *testing.T) {
	c := newMeetingTestCall()
	c.forwardDTMF.Store(true)
	for _, d := range []byte("1234567890*#") {
		c.handleDTMF(dtmf.Event{Digit: d})
	}
	require.Empty(t, c.dtmf)
	c.mic.toggle()
}

func newPromptTestCall(fd int) (*inboundCall, chan int, chan struct{}) {
	c := newMeetingTestCall()
	c.s.res.micMutedFd = fd
	played := make(chan int, 10)
	release := make(chan struct{})
	c.mic.play = func(fd int) {
		played <- fd
		<-release
	}
	return c, played, release
}

func TestMicControl_PromptOncePerRemoteMute(t *testing.T) {
	c, played, release := newPromptTestCall(42)
	close(release)
	remote := meeting.MicState{Muted: true, Remote: true, Allowed: true}
	c.mic.update(remote)
	require.Equal(t, 42, <-played)
	require.Eventually(t, func() bool { return !c.mic.prompting.Load() }, time.Second, 10*time.Millisecond)
	c.mic.update(remote)
	c.mic.update(meeting.MicState{Muted: true, Allowed: true})
	require.Never(t, func() bool { return len(played) > 0 }, 100*time.Millisecond, 10*time.Millisecond)
	c.mic.update(meeting.MicState{Allowed: true})
	c.mic.update(remote)
	require.Equal(t, 42, <-played)
}

func TestMicControl_PromptsDoNotOverlap(t *testing.T) {
	c, played, release := newPromptTestCall(42)
	remote := meeting.MicState{Muted: true, Remote: true, Allowed: true}
	c.mic.update(remote)
	<-played
	c.mic.update(meeting.MicState{Allowed: true})
	c.mic.update(remote)
	require.Never(t, func() bool { return len(played) > 0 }, 100*time.Millisecond, 10*time.Millisecond)
	close(release)
}

func TestMicControl_NoPromptWithoutTheFile(t *testing.T) {
	c, played, release := newPromptTestCall(-1)
	close(release)
	c.mic.update(meeting.MicState{Muted: true, Remote: true, Allowed: true})
	require.Equal(t, meeting.MicState{Muted: true, Remote: true, Allowed: true}, c.mic.state.State())
	require.Never(t, func() bool { return len(played) > 0 }, 100*time.Millisecond, 10*time.Millisecond)
}

func TestOptionalPrompt(t *testing.T) {
	s := &Server{log: logger.GetLogger()}
	require.Equal(t, -1, s.optionalPrompt("fr", "no_such_prompt"))
	fd := s.optionalPrompt("xx", "timeout")
	require.Greater(t, fd, 0)
	require.NoError(t, syscall.Close(fd))
	for _, lang := range []string{"fr", "en"} {
		_, err := res.Lang.ReadFile("lang/" + lang + "/mic_muted.flac")
		require.NoError(t, err, lang)
	}
}
