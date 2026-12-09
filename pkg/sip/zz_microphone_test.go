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
	"testing"

	"github.com/livekit/media-sdk/dtmf"
	"github.com/livekit/protocol/logger"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/config"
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
