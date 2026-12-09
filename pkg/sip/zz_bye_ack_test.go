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
	"testing"

	"github.com/livekit/protocol/logger"
	"github.com/livekit/sipgo/sip"
	"github.com/stretchr/testify/require"
)

type ackTestSignaling struct {
	Signaling
	tx      *testSIPClientTransaction
	written []*sip.Request
}

func (s *ackTestSignaling) Transaction(_ *sip.Request) (sip.ClientTransaction, error) {
	return s.tx, nil
}

func (s *ackTestSignaling) WriteRequest(req *sip.Request) error {
	s.written = append(s.written, req)
	return nil
}

func newAckTestRequest(method sip.RequestMethod) *sip.Request {
	req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: "device", Host: "device.invalid"})
	req.AppendHeader(&sip.ViaHeader{
		ProtocolName:    "SIP",
		ProtocolVersion: "2.0",
		Transport:       "UDP",
		Host:            "gateway.invalid",
		Port:            5060,
		Params:          sip.HeaderParams{{K: "branch", V: sip.GenerateBranch()}},
	})
	req.AppendHeader(&sip.FromHeader{
		Address: sip.Uri{Scheme: "sip", User: "gateway", Host: "gateway.invalid"},
		Params:  sip.HeaderParams{{K: "tag", V: sip.GenerateTagN(16)}},
	})
	req.AppendHeader(&sip.ToHeader{
		Address: sip.Uri{Scheme: "sip", User: "device", Host: "device.invalid"},
		Params:  sip.HeaderParams{{K: "tag", V: sip.GenerateTagN(16)}},
	})
	callID := sip.CallIDHeader("ack-test")
	req.AppendHeader(&callID)
	req.AppendHeader(&sip.CSeqHeader{SeqNo: 2, MethodName: method})
	return req
}

func sendAndACKWritten(t *testing.T, method sip.RequestMethod) []*sip.Request {
	t.Helper()
	req := newAckTestRequest(method)
	tx := &testSIPClientTransaction{
		log:       logger.GetLogger(),
		responses: make(chan *sip.Response, 1),
		cancels:   make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
	tx.responses <- sip.NewResponseFromRequest(req, sip.StatusOK, "OK", nil)
	sig := &ackTestSignaling{tx: tx}
	sendAndACK(context.Background(), sig, req)
	return sig.written
}

func TestSendAndACK_NoACKAfterBYE(t *testing.T) {
	require.Empty(t, sendAndACKWritten(t, sip.BYE))
}

func TestSendAndACK_ACKAfterINVITE(t *testing.T) {
	written := sendAndACKWritten(t, sip.INVITE)
	require.Len(t, written, 1)
	require.Equal(t, sip.ACK, written[0].Method)
}
