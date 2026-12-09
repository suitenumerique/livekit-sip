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

	"github.com/stretchr/testify/require"

	"github.com/livekit/sipgo/sip"
)

func newParticipantInvite(display, user, host, origin string) *sip.Request {
	req := sip.NewRequest(sip.INVITE, sip.Uri{Host: "192.0.2.1"})
	req.AppendHeader(&sip.FromHeader{DisplayName: display, Address: sip.Uri{User: user, Host: host}})
	req.AppendHeader(&sip.ContactHeader{Address: sip.Uri{Host: "198.51.100.7", Port: 5061}})
	req.SetBody([]byte("v=0\r\no=" + origin + " 1 1 IN IP4 192.0.2.10\r\ns=-\r\n"))
	return req
}

func TestSipParticipantName(t *testing.T) {
	cases := []struct {
		name, display, user, host, origin, dispatch, want string
	}{
		{"display name", "Salle de réunion 3", "", "192.0.2.20", "tandberg", "Phone 192.0.2.20", "Salle de réunion 3"},
		{"display name spaces", "  Salle   A  ", "4321", "voip.example.org", "-", "Phone 4321", "Salle A"},
		{"display name with user", "Room 101", "room101", "video.example.org", "-", "Phone room101", "Room 101"},
		{"numeric display name", "0123456789", "4321", "voip.example.org", "-", "Phone 4321", "Phone 4321"},
		{"text user", "", "salle-b", "video.example.org", "-", "Phone salle-b", "salle-b"},
		{"numeric user", "", "4321", "voip.example.org", "-", "Phone 4321", "Phone 4321"},
		{"system name", "", "", "192.0.2.20", "X30", "Phone 192.0.2.20", "X30"},
		{"generic model", "", "", "192.0.2.20", "tandberg", "Phone 192.0.2.20", "Cisco"},
		{"no model", "", "", "192.0.2.20", "-", "Phone 192.0.2.20", "Phone"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sipParticipantName(newParticipantInvite(c.display, c.user, c.host, c.origin), c.dispatch)
			require.Equal(t, c.want, got)
			require.NotContains(t, got, "192.0.2.")
		})
	}
}

func TestSipParticipant_SameNumberGetsOneIdentityPerCall(t *testing.T) {
	req := newParticipantInvite("", "4321", "voip.example.org", "-")
	p1 := ParticipantConfig{Identity: "sip_4321", Name: "Phone 4321"}
	p2 := ParticipantConfig{Identity: "sip_4321", Name: "Phone 4321"}
	sipParticipant(req, "SCL_first", &p1)
	sipParticipant(req, "SCL_second", &p2)
	require.Equal(t, "sip_4321_SCL_first", p1.Identity)
	require.Equal(t, "sip_4321_SCL_second", p2.Identity)
	require.Equal(t, "Phone 4321", p1.Name)
	require.Equal(t, "Phone 4321", p2.Name)
}

func TestSipParticipant_AppliedTwiceKeepsTheSameIdentity(t *testing.T) {
	req := newParticipantInvite("Room 101", "4321", "voip.example.org", "-")
	p := ParticipantConfig{Identity: "sip_4321", Name: "Phone 4321"}
	sipParticipant(req, "SCL_first", &p)
	sipParticipant(req, "SCL_first", &p)
	require.Equal(t, "sip_4321_SCL_first", p.Identity)
	require.Equal(t, "Room 101", p.Name)
}

func TestSipParticipant_NoFromUser(t *testing.T) {
	req := newParticipantInvite("", "", "192.0.2.20", "X30")
	p := ParticipantConfig{Identity: "sip_192.0.2.20", Name: "Phone 192.0.2.20"}
	sipParticipant(req, "SCL_first", &p)
	require.Equal(t, "sip_x30_198-51-100-7_192-0-2-20_SCL_first", p.Identity)
	require.Equal(t, "X30", p.Name)
}
