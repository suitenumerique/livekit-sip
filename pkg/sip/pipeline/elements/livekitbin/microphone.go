// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// 	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package livekitbin

import (
	"fmt"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/livekit/sip/pkg/sip/meeting"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/livekitbin/livekittracks"
)

const microphonePermissionPeriodMs = 1000

type microphone struct {
	mu              sync.Mutex
	state           meeting.MicState
	watched         bool
	setMu           sync.Mutex
	toggling        atomic.Bool
	restoring       atomic.Bool
	unmuteOnPublish atomic.Bool
}

func (e *LivekitBin) onLocalTrackMuted(pub *lksdk.LocalTrackPublication, muted bool) {
	if pub.Source() != livekit.TrackSource_MICROPHONE {
		return
	}
	remote := muted && !e.mic.toggling.Load()
	restoring := e.mic.restoring.Load()
	if _, err := glib.IdleAdd(func() {
		e.livekitMu.Lock()
		defer e.livekitMu.Unlock()
		e.microphoneMuted(muted, remote, restoring)
	}); err != nil {
		CAT.Log(gst.LevelError, fmt.Sprintf("Failed to add microphone mute to main loop\nerr=%v", err))
	}
}

func (e *LivekitBin) microphoneMuted(muted, remote, restoring bool) {
	e.updateMicrophone(func(s *meeting.MicState) {
		s.Muted = muted
		if !restoring {
			s.Remote = remote
		}
	})
}

func (e *LivekitBin) onLocalMicrophonePublished(pub *lksdk.LocalTrackPublication) {
	if _, err := glib.IdleAdd(func() {
		e.livekitMu.Lock()
		defer e.livekitMu.Unlock()
		if e.microphonePublished(e.mic.unmuteOnPublish.Swap(false)) {
			go e.restoreMicrophoneMute(pub)
		}
	}); err != nil {
		CAT.Log(gst.LevelError, fmt.Sprintf("Failed to add microphone publication to main loop\nerr=%v", err))
	}
}

func (e *LivekitBin) microphonePublished(unmute bool) (keepMuted bool) {
	e.updateMicrophone(func(s *meeting.MicState) {
		*s, keepMuted = s.AfterPublish(unmute)
	})
	return keepMuted
}

func (e *LivekitBin) restoreMicrophoneMute(pub *lksdk.LocalTrackPublication) {
	e.mic.setMu.Lock()
	defer e.mic.setMu.Unlock()
	if pub.IsMuted() {
		return
	}
	e.mic.restoring.Store(true)
	pub.SetMuted(true)
	e.mic.restoring.Store(false)
	CAT.Log(gst.LevelInfo, fmt.Sprintf("Microphone mute restored after publication\ntrack=%s", pub.SID()))
}

func (e *LivekitBin) updateMicrophone(change func(s *meeting.MicState)) {
	self := gst.ToGstBin(e.self.Get())
	if self == nil || self.Instance() == nil || e.Is(RoomStateClosed) {
		return
	}
	e.mic.mu.Lock()
	prev := e.mic.state
	change(&e.mic.state)
	st := e.mic.state
	e.mic.mu.Unlock()
	if st == prev {
		return
	}
	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Microphone state changed\nmuted=%t\nremote=%t\nallowed=%t", st.Muted, st.Remote, st.Allowed))
	if _, err := self.Emit("microphone-changed", st.Muted, st.Remote, st.Allowed); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Error emitting microphone-changed signal\nerr=%v", err))
	}
}

func (e *LivekitBin) watchMicrophonePermission(self *gst.Bin) {
	e.mic.mu.Lock()
	watched := e.mic.watched
	e.mic.watched = true
	e.mic.mu.Unlock()
	if watched {
		return
	}
	eweak := weak.Make(e)
	if _, err := glib.TimeoutAdd(microphonePermissionPeriodMs, func() bool {
		ptr := eweak.Value()
		if ptr == nil {
			return false
		}
		return ptr.pollMicrophonePermission()
	}); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to watch the microphone permission\nerr=%v", err))
	}
}

func (e *LivekitBin) pollMicrophonePermission() bool {
	e.livekitMu.Lock()
	defer e.livekitMu.Unlock()
	if e.room == nil || e.Is(RoomStateClosed) {
		return false
	}
	lp := e.room.LocalParticipant
	allowed := meeting.MicAllowed(lp.Permissions())
	e.mic.mu.Lock()
	changed := e.mic.state.Allowed != allowed
	e.mic.mu.Unlock()
	if !changed {
		return true
	}
	pub, _ := lp.GetTrackPublication(livekit.TrackSource_MICROPHONE).(*lksdk.LocalTrackPublication)
	e.updateMicrophone(func(s *meeting.MicState) {
		s.Allowed = allowed
		if allowed && pub == nil {
			s.Muted = true
			s.Remote = false
		}
	})
	return true
}

func (e *LivekitBin) toggleMicrophone() meeting.MicToggle {
	room := e.room
	if room == nil || !e.Is(RoomStateJoined) || e.Is(RoomStateClosed) {
		return meeting.MicUnavailable
	}
	lp := room.LocalParticipant
	if !meeting.MicAllowed(lp.Permissions()) {
		return meeting.MicNotAllowed
	}
	pub, _ := lp.GetTrackPublication(livekit.TrackSource_MICROPHONE).(*lksdk.LocalTrackPublication)
	if pub == nil {
		e.mic.unmuteOnPublish.Store(true)
		if !e.republishMicrophone() {
			e.mic.unmuteOnPublish.Store(false)
			return meeting.MicUnavailable
		}
		return meeting.MicUnmuted
	}
	e.mic.setMu.Lock()
	muted := !pub.IsMuted()
	e.mic.toggling.Store(true)
	pub.SetMuted(muted)
	e.mic.toggling.Store(false)
	e.mic.setMu.Unlock()
	if muted {
		return meeting.MicMuted
	}
	return meeting.MicUnmuted
}

func (e *LivekitBin) republishMicrophone() bool {
	e.mu.Lock()
	var sink *gst.Element
	if pub := e.publications[livekit.TrackSource_MICROPHONE]; pub != nil && pub.initialized {
		sink = pub.TrackSink
	}
	e.mu.Unlock()
	if sink == nil {
		return false
	}
	pad := sink.GetStaticPad("sink")
	if pad == nil {
		return false
	}
	st := gst.NewStructure(livekittracks.EventOOBRepublish)
	return pad.SendEvent(gst.NewCustomEvent(gst.EventTypeCustomOOB, st.Transfer()))
}
