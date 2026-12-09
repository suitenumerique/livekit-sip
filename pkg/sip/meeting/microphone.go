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
	"slices"
	"sync"

	"github.com/livekit/protocol/livekit"
)

type MicState struct {
	Muted   bool
	Remote  bool
	Allowed bool
}

func (s MicState) AfterPublish(unmute bool) (next MicState, keepMuted bool) {
	if unmute || !s.Muted {
		return MicState{Allowed: s.Allowed}, false
	}
	return s, true
}

func MicAllowed(perm *livekit.ParticipantPermission) bool {
	if perm == nil {
		return true
	}
	if !perm.CanPublish {
		return false
	}
	return len(perm.CanPublishSources) == 0 || slices.Contains(perm.CanPublishSources, livekit.TrackSource_MICROPHONE)
}

type MicToggle int

const (
	MicUnavailable MicToggle = iota
	MicNotAllowed
	MicMuted
	MicUnmuted
)

func (t MicToggle) String() string {
	switch t {
	case MicNotAllowed:
		return "not-allowed"
	case MicMuted:
		return "muted"
	case MicUnmuted:
		return "unmuted"
	default:
		return "unavailable"
	}
}

type MicTracker struct {
	mu    sync.Mutex
	state MicState
}

func NewMicTracker() *MicTracker {
	return &MicTracker{state: MicState{Allowed: true}}
}

func (m *MicTracker) Update(s MicState) (newRemoteMute bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.state
	m.state = s
	return isMutedRemotely(s) && !isMutedRemotely(prev)
}

func (m *MicTracker) State() MicState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func isMutedRemotely(s MicState) bool {
	return s.Allowed && s.Muted && s.Remote
}
