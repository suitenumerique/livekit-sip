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
	"context"
	"slices"
	"testing"

	"github.com/livekit/protocol/livekit"
	"github.com/stretchr/testify/require"
)

func TestSIPCallIdentity(t *testing.T) {
	for _, tc := range []struct {
		identity string
		callID   LocalTag
		want     string
	}{
		{identity: "sip_0612345678", callID: "SCL_abc", want: "sip_0612345678_SCL_abc"},
		{identity: "sip_", callID: "SCL_abc", want: "sip_SCL_abc"},
		{identity: "sip_0612345678_SCL_abc", callID: "SCL_abc", want: "sip_0612345678_SCL_abc"},
		{identity: "sip_0612345678", callID: "", want: "sip_0612345678"},
		{identity: "", callID: "SCL_abc", want: ""},
	} {
		require.Equal(t, tc.want, sipCallIdentity(tc.identity, tc.callID), "identity %q, call %q", tc.identity, tc.callID)
	}
}

// Two calls from the same number join the room as two participants.
func TestInboundCallsFromSameNumberGetOwnIdentity(t *testing.T) {
	states := &recordingStateHandler{}
	st := NewServiceTest(t, &serviceTestConfig{GetStateHandler: states.GetStateHandler()})
	st.Handler.(*TestHandler).DispatchCallFunc = func(_ context.Context, info *CallInfo) CallDispatch {
		return CallDispatch{
			Result: DispatchAccept,
			Room: RoomConfig{
				RoomName:    "test-room",
				Participant: ParticipantConfig{Identity: "sip_0612345678", Name: "Phone 0612345678"},
			},
		}
	}

	var identities []string
	for range 2 {
		call, _ := st.CreateInboundCall(t)
		room, _ := lookupCall(t, st, call)
		want := "sip_0612345678_" + string(call.remoteTag)
		require.Equal(t, want, room.Participant().Identity)
		require.True(t, slices.ContainsFunc(states.Updates(), func(info *livekit.SIPCallInfo) bool {
			return info.ParticipantIdentity == want
		}), "call state should report the identity %q", want)
		identities = append(identities, want)
	}
	require.NotEqual(t, identities[0], identities[1])
}

// A token returned by the dispatch keeps its identity.
func TestSetCallIdentityKeepsDispatchToken(t *testing.T) {
	rconf := &RoomConfig{
		Token:       "token",
		Participant: ParticipantConfig{Identity: "sip_0612345678"},
	}
	(&inboundCall{}).setCallIdentity(rconf)
	require.Equal(t, "sip_0612345678", rconf.Participant.Identity)
}
