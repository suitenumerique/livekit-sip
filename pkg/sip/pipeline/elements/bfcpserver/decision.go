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

package bfcpserver

import (
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/vopenia-io/bfcp"
)

const FloorDecisionMessage = "bfcp-floor-decision"

const (
	partyDevice = "device"
	partyRoom   = "room"
)

var floorDecisionKeys = []string{
	"decision", "party", "floorID", "userID", "requestID",
	"owner", "ownerRequestID", "previousOwner", "previousRequestID",
	"transactionID", "retransmission", "sincePreviousRequestMs", "trigger",
	"notifiedStatus", "status", "state", "errorCode", "errorInfo", "error",
}

type incomingMessage struct {
	primitive     string
	transactionID uint32
	userID        uint16
	floorID       uint16
	at            time.Time
}

func partyOf(userID uint16) string {
	if userID == VirtualClientID {
		return partyRoom
	}
	return partyDevice
}

func postFloorDecision(self *gst.Element, decision, party string, floorID, userID int, keysAndValues ...interface{}) {
	if self == nil || self.Instance() == nil {
		return
	}
	st := gst.NewStructure(FloorDecisionMessage)
	_ = st.SetValue("decision", decision)
	_ = st.SetValue("party", party)
	_ = st.SetValue("floorID", floorID)
	_ = st.SetValue("userID", userID)
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		if key, ok := keysAndValues[i].(string); ok {
			_ = st.SetValue(key, keysAndValues[i+1])
		}
	}
	self.PostMessage(gst.NewElementMessage(self, st.Transfer()))
}

func FloorDecisionFields(st *gst.Structure) []interface{} {
	keysAndValues := make([]interface{}, 0, 2*len(floorDecisionKeys))
	for _, key := range floorDecisionKeys {
		if v, err := st.GetValue(key); err == nil {
			keysAndValues = append(keysAndValues, key, v)
		}
	}
	return keysAndValues
}

func (e *BFCPServer) remoteDecisionChanged(party string, floorID, id uint16, status bfcp.RequestStatus) bool {
	key := uint64(1)<<63 | uint64(floorID)<<32 | uint64(id)<<16 | uint64(status)
	if party == partyRoom {
		key |= 1 << 62
	}
	return e.lastRemoteDecision.Swap(key) != key
}

func (e *BFCPServer) observeIncoming(primitive string, transactionID uint32, userID, floorID uint16) {
	e.lastIn.Store(&incomingMessage{
		primitive:     primitive,
		transactionID: transactionID,
		userID:        userID,
		floorID:       floorID,
		at:            time.Now(),
	})
}

func (e *BFCPServer) floorRequestFields(userID uint16) []interface{} {
	in := e.lastIn.Load()
	if in == nil || in.primitive != bfcp.PrimitiveFloorRequest.String() || in.userID != userID {
		return nil
	}
	keysAndValues := []interface{}{"transactionID", int(in.transactionID)}
	prev := e.lastFloorRequest.Swap(in)
	if prev == nil || prev.userID != userID {
		return append(keysAndValues, "retransmission", false)
	}
	return append(keysAndValues,
		"retransmission", prev.transactionID == in.transactionID,
		"sincePreviousRequestMs", int(in.at.Sub(prev.at).Milliseconds()),
	)
}

func (e *BFCPServer) releaseTrigger(userID uint16) []interface{} {
	in := e.lastIn.Load()
	if in == nil || in.userID != userID {
		return nil
	}
	return []interface{}{"trigger", in.primitive, "transactionID", int(in.transactionID)}
}

func (e *BFCPServer) errorSent(self *gst.Element, errorCode, errorInfo string) {
	in := e.lastIn.Load()
	if in == nil || in.primitive != bfcp.PrimitiveFloorRelease.String() {
		return
	}
	floorID := in.floorID
	if floorID == 0 {
		floorID = e.floorID
	}
	postFloorDecision(self, "release-denied", partyOf(in.userID), int(floorID), int(in.userID),
		"transactionID", int(in.transactionID),
		"errorCode", errorCode,
		"errorInfo", errorInfo,
	)
}
