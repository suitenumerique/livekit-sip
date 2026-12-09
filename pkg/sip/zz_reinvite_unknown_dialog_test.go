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

func TestReinviteUnknownDialog(t *testing.T) {
	st := NewServiceTest(t, nil)
	call := newTestCall(st.TestUA, true)

	req, _, err := call.Invite(nil)
	require.NoError(t, err)
	resp := st.TestUA.TransactionRequest(t, req, true)
	require.Equal(t, sip.StatusCallTransactionDoesNotExists, resp.StatusCode)

	st.Server.cmu.RLock()
	defer st.Server.cmu.RUnlock()
	require.Empty(t, st.Server.byLocalTag, "no call must be created for an unknown dialog")
}

func TestInviteWithProvisionalToTag(t *testing.T) {
	st := NewServiceTest(t, nil)
	call := newTestCall(st.TestUA, true)

	req, _, err := call.Invite(nil)
	require.NoError(t, err)
	fromTag, ok := req.From().Params.Get("tag")
	require.True(t, ok)
	st.Server.cmu.Lock()
	st.Server.provisionalInvites.Add([2]string{req.CallID().Value(), fromTag}, call.remoteTag)
	st.Server.cmu.Unlock()

	resp := st.TestUA.TransactionRequest(t, req, true)
	require.Equal(t, sip.StatusCode(200), resp.StatusCode, "an INVITE reusing the tag of a 407 must start the call")
}
