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

package sip

import (
	"sort"
	"time"

	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
)

// audioWindowTrack is the part of a remote audio publication the audio window switches.
type audioWindowTrack interface {
	SID() string
	IsMuted() bool
	IsEnabled() bool
	SetEnabled(enabled bool)
}

type audioCandidate struct {
	participantID string
	identity      string
	lastSpoke     time.Time // zero if the participant has not spoken yet
	track         audioWindowTrack
}

type audioSwitch struct {
	cand    audioCandidate
	enabled bool
}

// rankAudioCandidates orders the candidates by the last time their participant
// spoke, most recent first. Ties are broken by participant ID, then by track ID.
func rankAudioCandidates(cands []audioCandidate) {
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if !a.lastSpoke.Equal(b.lastSpoke) {
			return a.lastSpoke.After(b.lastSpoke)
		}
		if a.participantID != b.participantID {
			return a.participantID < b.participantID
		}
		return a.track.SID() < b.track.SID()
	})
}

// applyAudioWindow enables the unmuted audio tracks of the limit participants
// who spoke most recently and disables the other unmuted ones. Muted tracks
// stay enabled and are not counted in the limit. A limit of zero or less
// enables every track. With force, every state is sent again, unchanged ones
// included. It returns the tracks whose state changed, and the number of
// participants with unmuted audio enabled out of the total.
func applyAudioWindow(cands []audioCandidate, limit int, force bool) (switched []audioSwitch, enabled, total int) {
	rankAudioCandidates(cands)
	inWindow := make(map[string]bool)
	seen := make(map[string]bool)
	for _, c := range cands {
		seen[c.participantID] = true
		on := true
		if !c.track.IsMuted() {
			on = limit <= 0 || inWindow[c.participantID] || len(inWindow) < limit
			if on {
				inWindow[c.participantID] = true
			}
		}
		was := c.track.IsEnabled()
		if was != on || force {
			c.track.SetEnabled(on)
		}
		if was != on {
			switched = append(switched, audioSwitch{cand: c, enabled: on})
		}
	}
	return switched, len(inWindow), len(seen)
}

// recordSpeakers stores when each participant was last reported speaking. The
// SDK lists the speakers by audio level, loudest first, and the order is kept.
func recordSpeakers(spoke map[string]time.Time, sids []string, now time.Time) {
	for i, sid := range sids {
		spoke[sid] = now.Add(-time.Duration(i))
	}
}

// audioTrackUnmuted records a remote participant unmuting a microphone as
// speaking.
func (r *Room) audioTrackUnmuted(pub lksdk.TrackPublication, p lksdk.Participant) {
	if r.audioLimit.Load() <= 0 {
		return
	}
	if _, ok := p.(*lksdk.RemoteParticipant); ok && pub.Kind() == lksdk.TrackKindAudio && pub.Source() != livekit.TrackSource_SCREEN_SHARE_AUDIO {
		r.audioMu.Lock()
		r.audioSpoke[p.SID()] = time.Now()
		r.audioMu.Unlock()
	}
	r.kickAudioWindow(false)
}

// audioSpeakersChanged records the remote participants reported speaking.
func (r *Room) audioSpeakersChanged(ps []lksdk.Participant) {
	if r.audioLimit.Load() <= 0 {
		return
	}
	sids := make([]string, 0, len(ps))
	for _, p := range ps {
		if _, ok := p.(*lksdk.RemoteParticipant); ok {
			sids = append(sids, p.SID())
		}
	}
	r.audioMu.Lock()
	recordSpeakers(r.audioSpoke, sids, time.Now())
	r.audioMu.Unlock()
	r.kickAudioWindow(false)
}

func (r *Room) audioParticipantLeft(sid string) {
	if r.audioLimit.Load() <= 0 {
		return
	}
	r.audioMu.Lock()
	delete(r.audioSpoke, sid)
	r.audioMu.Unlock()
	r.kickAudioWindow(false)
}

// kickAudioWindow asks for the audio window to be updated. Requests made while
// one is pending are merged into it. It never blocks, so it is safe in SDK
// callbacks that hold the room lock.
func (r *Room) kickAudioWindow(force bool) {
	if r.audioLimit.Load() <= 0 {
		return
	}
	if force {
		r.audioForce.Store(true)
	}
	select {
	case r.audioKick <- struct{}{}:
	default:
	}
}

func (r *Room) audioWindowLoop() {
	for {
		select {
		case <-r.closed.Watch():
			return
		case <-r.stopped.Watch():
			return
		case <-r.audioKick:
		}
		r.updateAudioWindow(r.audioForce.Swap(false))
	}
}

// updateAudioWindow enables the audio tracks of the most recent speakers and
// disables the other ones. Every audio track stays subscribed: the server only
// reports the speakers of subscribed tracks. Screen share audio is left enabled.
func (r *Room) updateAudioWindow(force bool) {
	limit := int(r.audioLimit.Load())
	room := r.room.Load()
	if limit <= 0 || room == nil || !r.subscribe.Load() {
		return
	}
	r.audioMu.Lock()
	spoke := make(map[string]time.Time, len(r.audioSpoke))
	for sid, t := range r.audioSpoke {
		spoke[sid] = t
	}
	r.audioMu.Unlock()

	var cands []audioCandidate
	for _, rp := range room.GetRemoteParticipants() {
		for _, pub := range rp.TrackPublications() {
			rpub, ok := pub.(*lksdk.RemoteTrackPublication)
			if !ok || rpub.Kind() != lksdk.TrackKindAudio || rpub.Source() == livekit.TrackSource_SCREEN_SHARE_AUDIO {
				continue
			}
			cands = append(cands, audioCandidate{
				participantID: rp.SID(),
				identity:      rp.Identity(),
				lastSpoke:     spoke[rp.SID()],
				track:         rpub,
			})
		}
	}
	switched, enabled, total := applyAudioWindow(cands, limit, force)
	for _, s := range switched {
		r.roomLog.Infow("room audio track switched",
			"participant", s.cand.identity,
			"participantID", s.cand.participantID,
			"trackID", s.cand.track.SID(),
			"enabled", s.enabled,
			"audioParticipants", enabled,
			"participants", total,
			"maxAudioParticipants", limit,
		)
	}
}
