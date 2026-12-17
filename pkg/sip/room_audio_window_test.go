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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	lksdk "github.com/livekit/server-sdk-go/v2"

	"github.com/livekit/sip/pkg/config"
)

type fakeAudioTrack struct {
	sid     string
	muted   bool
	enabled bool
	sets    int
}

func (t *fakeAudioTrack) SID() string     { return t.sid }
func (t *fakeAudioTrack) IsMuted() bool   { return t.muted }
func (t *fakeAudioTrack) IsEnabled() bool { return t.enabled }
func (t *fakeAudioTrack) SetEnabled(enabled bool) {
	t.enabled = enabled
	t.sets++
}

var audioWindowNow = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

// spokeAgo returns when a participant spoke, sec seconds before now. A negative
// value means it never spoke.
func spokeAgo(sec int) time.Time {
	if sec < 0 {
		return time.Time{}
	}
	return audioWindowNow.Add(-time.Duration(sec) * time.Second)
}

type audioWindowCase struct {
	cands  []audioCandidate
	tracks map[string]*fakeAudioTrack // by participant ID, first track
}

func newAudioWindowCase() *audioWindowCase {
	return &audioWindowCase{tracks: make(map[string]*fakeAudioTrack)}
}

func (c *audioWindowCase) add(participantID string, spokeSec int) *fakeAudioTrack {
	tr := &fakeAudioTrack{sid: "TR_" + participantID + "_" + string(rune('a'+len(c.cands))), enabled: true}
	if _, ok := c.tracks[participantID]; !ok {
		c.tracks[participantID] = tr
	}
	c.cands = append(c.cands, audioCandidate{participantID: participantID, lastSpoke: spokeAgo(spokeSec), track: tr})
	return tr
}

func (c *audioWindowCase) enabled() []string {
	var out []string
	for _, cand := range c.cands {
		if cand.track.IsEnabled() {
			out = append(out, cand.track.SID())
		}
	}
	return out
}

func (c *audioWindowCase) apply(limit int, force bool) ([]audioSwitch, int, int) {
	cands := append([]audioCandidate(nil), c.cands...)
	return applyAudioWindow(cands, limit, force)
}

func TestAudioWindowKeepsMostRecentSpeakers(t *testing.T) {
	c := newAudioWindowCase()
	a := c.add("PA_a", 10)
	b := c.add("PA_b", 1)
	cc := c.add("PA_c", 5)
	d := c.add("PA_d", -1)

	switched, enabled, total := c.apply(2, false)
	require.Equal(t, 2, enabled)
	require.Equal(t, 4, total)
	require.True(t, b.enabled)
	require.True(t, cc.enabled)
	require.False(t, a.enabled)
	require.False(t, d.enabled)
	require.Len(t, switched, 2)
}

func TestAudioWindowNewcomerDoesNotEvictSpeaker(t *testing.T) {
	c := newAudioWindowCase()
	newcomer := c.add("PA_0", -1) // sorts first by ID, but has not spoken
	a := c.add("PA_a", 30)
	b := c.add("PA_b", 20)

	c.apply(2, false)
	require.True(t, a.enabled)
	require.True(t, b.enabled)
	require.False(t, newcomer.enabled)
}

func TestAudioWindowFillsWithSilentParticipants(t *testing.T) {
	c := newAudioWindowCase()
	a := c.add("PA_a", -1)
	b := c.add("PA_b", 3)
	cc := c.add("PA_c", -1)
	d := c.add("PA_d", -1)

	_, enabled, _ := c.apply(3, false)
	require.Equal(t, 3, enabled)
	require.True(t, b.enabled)
	require.True(t, a.enabled)
	require.True(t, cc.enabled)
	require.False(t, d.enabled)
}

func TestAudioWindowMutedOutsideLimit(t *testing.T) {
	c := newAudioWindowCase()
	a := c.add("PA_a", 1)
	a.muted = true
	a.enabled = false
	b := c.add("PA_b", 5)
	cc := c.add("PA_c", 10)
	d := c.add("PA_d", 20)

	switched, enabled, total := c.apply(2, false)
	require.Equal(t, 2, enabled)
	require.Equal(t, 4, total)
	require.True(t, a.enabled)
	require.True(t, b.enabled)
	require.True(t, cc.enabled)
	require.False(t, d.enabled)
	require.Len(t, switched, 2)
}

func TestAudioWindowMutedSpeakerFreesSlot(t *testing.T) {
	c := newAudioWindowCase()
	a := c.add("PA_a", 1)
	b := c.add("PA_b", -1)

	c.apply(1, false)
	require.True(t, a.enabled)
	require.False(t, b.enabled)

	a.muted = true
	c.apply(1, false)
	require.True(t, a.enabled)
	require.True(t, b.enabled)
}

func TestAudioWindowWithoutLimit(t *testing.T) {
	for _, limit := range []int{0, -1} {
		c := newAudioWindowCase()
		c.add("PA_a", 1)
		b := c.add("PA_b", -1)
		b.enabled = false

		switched, enabled, total := c.apply(limit, false)
		require.Equal(t, 2, enabled)
		require.Equal(t, 2, total)
		require.Len(t, switched, 1)
		require.True(t, b.enabled)
	}
}

func TestAudioWindowCountsParticipants(t *testing.T) {
	c := newAudioWindowCase()
	a1 := c.add("PA_a", 1)
	a2 := c.add("PA_a", 1)
	b := c.add("PA_b", 2)

	_, enabled, total := c.apply(1, false)
	require.Equal(t, 1, enabled)
	require.Equal(t, 2, total)
	require.True(t, a1.enabled)
	require.True(t, a2.enabled)
	require.False(t, b.enabled)
}

func TestAudioWindowSendsOnlyChanges(t *testing.T) {
	c := newAudioWindowCase()
	a := c.add("PA_a", 1)
	b := c.add("PA_b", 2)
	cc := c.add("PA_c", 3)

	c.apply(2, false)
	require.Equal(t, []int{0, 0, 1}, []int{a.sets, b.sets, cc.sets})

	switched, _, _ := c.apply(2, false)
	require.Empty(t, switched)
	require.Equal(t, []int{0, 0, 1}, []int{a.sets, b.sets, cc.sets})

	switched, _, _ = c.apply(2, true)
	require.Empty(t, switched)
	require.Equal(t, []int{1, 1, 2}, []int{a.sets, b.sets, cc.sets})
	require.Equal(t, []string{a.sid, b.sid}, c.enabled())
}

func TestAudioWindowSpeakerComesBack(t *testing.T) {
	c := newAudioWindowCase()
	a := c.add("PA_a", -1)
	b := c.add("PA_b", -1)
	cc := c.add("PA_c", -1)

	spoke := make(map[string]time.Time)
	update := func() {
		for i := range c.cands {
			c.cands[i].lastSpoke = spoke[c.cands[i].participantID]
		}
		c.apply(2, false)
	}

	recordSpeakers(spoke, []string{"PA_a", "PA_b"}, audioWindowNow)
	update()
	require.Equal(t, []string{a.sid, b.sid}, c.enabled())

	recordSpeakers(spoke, []string{"PA_c"}, audioWindowNow.Add(time.Second))
	update()
	// PA_b was listed after PA_a, so it ranks as the older speaker.
	require.Equal(t, []string{a.sid, cc.sid}, c.enabled())
}

func TestRecordSpeakersKeepsOrder(t *testing.T) {
	spoke := make(map[string]time.Time)
	recordSpeakers(spoke, []string{"PA_loud", "PA_quiet"}, audioWindowNow)
	require.True(t, spoke["PA_loud"].After(spoke["PA_quiet"]))
}

// --- room --------------------------------------------------------------------

func newAudioWindowRoom(t *testing.T, limit int, remotes ...*livekit.ParticipantInfo) (*Room, *lksdk.Room, *lksdk.RoomCallback) {
	t.Helper()

	r := NewRoom(logger.NewTestLogger(t), &RoomStats{})
	t.Cleanup(func() { _ = r.Close() })
	r.audioLimit.Store(int64(limit))

	cb := r.newRoomCallback(&config.Config{}, RoomConfig{})
	sdk := lksdk.NewRoom(cb)
	sdk.SetLogger(newRoomOverrideLogger(r.log))
	r.room.Store(sdk)
	r.ready.Break()

	sdk.OnRoomJoined(testRoomInfo(), testLocalInfo("PA_sip_1"), remotes, &livekit.ServerInfo{}, nil)
	return r, sdk, cb
}

func audioRemote(sid string, sources ...livekit.TrackSource) *livekit.ParticipantInfo {
	if len(sources) == 0 {
		sources = []livekit.TrackSource{livekit.TrackSource_MICROPHONE}
	}
	info := &livekit.ParticipantInfo{
		Sid:      sid,
		Identity: "id-" + sid,
		State:    livekit.ParticipantInfo_ACTIVE,
	}
	for _, src := range sources {
		info.Tracks = append(info.Tracks, &livekit.TrackInfo{
			Sid:    "TR_" + sid + "_" + src.String(),
			Type:   livekit.TrackType_AUDIO,
			Source: src,
		})
	}
	return info
}

// roomAudioEnabled lists the enabled audio tracks of the room, by track ID.
func roomAudioEnabled(sdk *lksdk.Room) map[string]bool {
	out := make(map[string]bool)
	for _, rp := range sdk.GetRemoteParticipants() {
		for _, pub := range rp.TrackPublications() {
			if rpub, ok := pub.(*lksdk.RemoteTrackPublication); ok {
				out[rpub.SID()] = rpub.IsEnabled()
			}
		}
	}
	return out
}

func speakers(sdk *lksdk.Room, sids ...string) []lksdk.Participant {
	bySID := make(map[string]*lksdk.RemoteParticipant)
	for _, rp := range sdk.GetRemoteParticipants() {
		bySID[rp.SID()] = rp
	}
	out := []lksdk.Participant{sdk.LocalParticipant}
	for _, sid := range sids {
		out = append(out, bySID[sid])
	}
	return out
}

func mic(sid string) string { return "TR_" + sid + "_MICROPHONE" }

func TestRoomAudioWindowFollowsSpeakers(t *testing.T) {
	r, sdk, cb := newAudioWindowRoom(t, 2,
		audioRemote("PA_a"), audioRemote("PA_b"), audioRemote("PA_c"), audioRemote("PA_d"))

	r.updateAudioWindow(false)
	require.True(t, roomAudioEnabled(sdk)[mic("PA_a")], "nothing changes before the call subscribes")
	require.True(t, roomAudioEnabled(sdk)[mic("PA_d")])

	r.Subscribe()
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{
		mic("PA_a"): true, mic("PA_b"): true, mic("PA_c"): false, mic("PA_d"): false,
	}, roomAudioEnabled(sdk))

	cb.OnActiveSpeakersChanged(speakers(sdk, "PA_d"))
	require.NotContains(t, r.audioSpoke, "PA_sip_1", "the SIP participant is not a candidate")
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{
		mic("PA_a"): true, mic("PA_b"): false, mic("PA_c"): false, mic("PA_d"): true,
	}, roomAudioEnabled(sdk))

	time.Sleep(time.Millisecond)
	cb.OnActiveSpeakersChanged(speakers(sdk, "PA_c"))
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{
		mic("PA_a"): false, mic("PA_b"): false, mic("PA_c"): true, mic("PA_d"): true,
	}, roomAudioEnabled(sdk))

	r.audioParticipantLeft("PA_d")
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{
		mic("PA_a"): true, mic("PA_b"): false, mic("PA_c"): true, mic("PA_d"): false,
	}, roomAudioEnabled(sdk))
}

func TestRoomAudioWindowUnmuteCountsAsSpeaking(t *testing.T) {
	muted := audioRemote("PA_b")
	muted.Tracks[0].Muted = true
	r, sdk, cb := newAudioWindowRoom(t, 1, audioRemote("PA_a"), muted)
	r.Subscribe()

	cb.OnActiveSpeakersChanged(speakers(sdk, "PA_a"))
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{mic("PA_a"): true, mic("PA_b"): true}, roomAudioEnabled(sdk))

	unmuted := audioRemote("PA_b")
	unmuted.Version = 1
	sdk.OnParticipantUpdate([]*livekit.ParticipantInfo{unmuted})
	require.Contains(t, r.audioSpoke, "PA_b")
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{mic("PA_a"): false, mic("PA_b"): true}, roomAudioEnabled(sdk))
}

func TestRoomAudioWindowKeepsScreenShareAudio(t *testing.T) {
	r, sdk, cb := newAudioWindowRoom(t, 1,
		audioRemote("PA_a", livekit.TrackSource_MICROPHONE, livekit.TrackSource_SCREEN_SHARE_AUDIO),
		audioRemote("PA_b"))
	r.Subscribe()

	cb.OnActiveSpeakersChanged(speakers(sdk, "PA_b"))
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{
		mic("PA_a"):                  false,
		"TR_PA_a_SCREEN_SHARE_AUDIO": true,
		mic("PA_b"):                  true,
	}, roomAudioEnabled(sdk))
}

func TestRoomAudioWindowDisabledByDefault(t *testing.T) {
	r, sdk, cb := newAudioWindowRoom(t, 0, audioRemote("PA_a"), audioRemote("PA_b"))
	r.Subscribe()

	cb.OnActiveSpeakersChanged(speakers(sdk, "PA_b"))
	require.Empty(t, r.audioSpoke)
	r.updateAudioWindow(false)
	require.Equal(t, map[string]bool{mic("PA_a"): true, mic("PA_b"): true}, roomAudioEnabled(sdk))
	require.Empty(t, r.audioKick)
}

func TestKickAudioWindowMergesRequests(t *testing.T) {
	r := NewRoom(logger.NewTestLogger(t), &RoomStats{})
	t.Cleanup(func() { _ = r.Close() })
	r.audioLimit.Store(2)

	r.kickAudioWindow(false)
	r.kickAudioWindow(true)
	r.kickAudioWindow(false)
	require.Len(t, r.audioKick, 1)
	require.True(t, r.audioForce.Load())
}
