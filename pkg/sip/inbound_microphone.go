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
	"sync"
	"sync/atomic"

	"github.com/livekit/media-sdk/dtmf"

	"github.com/livekit/sip/pkg/sip/meeting"
)

type micControl struct {
	c         *inboundCall
	state     *meeting.MicTracker
	toggleMu  sync.Mutex
	prompting atomic.Bool
	play      func(fd int)
}

func newMicControl(c *inboundCall) *micControl {
	m := &micControl{c: c, state: meeting.NewMicTracker()}
	m.play = func(fd int) { c.playAudio(c.ctx, fd) }
	return m
}

func (c *inboundCall) meetingKey(tone dtmf.Event) {
	switch meeting.CommandFor(tone.Digit) {
	case meeting.CommandToggleMicrophone:
		if m := c.mic; m != nil {
			go m.toggle()
		}
	}
}

func (m *micControl) toggle() {
	m.toggleMu.Lock()
	defer m.toggleMu.Unlock()
	res := m.c.medias.ToggleMicrophone()
	m.c.log().Infow("Microphone key pressed", "result", res.String())
}

func (m *micControl) update(st meeting.MicState) {
	if m.state.Update(st) {
		m.c.log().Infow("Microphone muted remotely")
		m.playMutedPrompt()
	}
}

func (m *micControl) playMutedPrompt() {
	fd := m.c.s.res.micMutedFd
	if fd <= 0 || !m.prompting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer m.prompting.Store(false)
		m.play(fd)
	}()
}
