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

package bfcpserver_test

import (
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/vopenia-io/bfcp"

	"github.com/livekit/sip/pkg/sip/pipeline/elements/bfcpserver"
)

const decisionTimeout = time.Second

func newDecisionTestClient(t *testing.T) (*floorTestClient, *gst.Element, *gst.Bus) {
	t.Helper()
	elem, err := gst.NewElementWithProperties("bfcpserver", map[string]interface{}{"bind-ip": "127.0.0.1"})
	if err != nil {
		t.Fatalf("bfcpserver element: %v", err)
	}
	pipeline, err := gst.NewPipeline("")
	if err != nil {
		t.Fatalf("pipeline: %v", err)
	}
	if err := pipeline.Add(elem); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := pipeline.SetState(gst.StateReady); err != nil {
		t.Fatalf("READY: %v", err)
	}
	t.Cleanup(func() { pipeline.SetState(gst.StateNull) })

	port, err := elem.GetProperty("port")
	if err != nil {
		t.Fatalf("port: %v", err)
	}
	conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port.(uint))})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return &floorTestClient{t: t, conn: conn}, elem, pipeline.GetPipelineBus()
}

func (c *floorTestClient) resendFloorRequest() {
	msg := bfcp.NewMessage(bfcp.PrimitiveFloorRequest, floorTestConfID, c.tid, floorTestUserID)
	msg.AddFloorID(floorTestFloor)
	c.send(msg)
}

func nextDecision(t *testing.T, bus *gst.Bus) map[string]interface{} {
	t.Helper()
	deadline := time.Now().Add(decisionTimeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("no BFCP floor decision within %v", decisionTimeout)
		}
		msg := bus.TimedPopFiltered(gst.ClockTime(remaining), gst.MessageElement)
		if msg == nil {
			continue
		}
		st := msg.GetStructure()
		if st == nil || st.Name() != bfcpserver.FloorDecisionMessage {
			continue
		}
		fields := bfcpserver.FloorDecisionFields(st)
		runtime.KeepAlive(msg)
		decision := make(map[string]interface{}, len(fields)/2)
		for i := 0; i+1 < len(fields); i += 2 {
			decision[fields[i].(string)] = fields[i+1]
		}
		return decision
	}
}

func expectDecision(t *testing.T, bus *gst.Bus, decision, party string, want map[string]interface{}) map[string]interface{} {
	t.Helper()
	got := nextDecision(t, bus)
	if got["decision"] != decision || got["party"] != party {
		t.Fatalf("got decision %v by %v %v, want %s by %s", got["decision"], got["party"], got, decision, party)
	}
	if got["floorID"] != floorTestFloor {
		t.Fatalf("%s: floorID %v, want %d", decision, got["floorID"], floorTestFloor)
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("%s by %s: %s=%v, want %v (%v)", decision, party, key, got[key], value, got)
		}
	}
	return got
}

func TestFloorDecision_FloorRequestRetransmission(t *testing.T) {
	c, _, bus := newDecisionTestClient(t)

	first := c.requestGranted()
	expectDecision(t, bus, "requested", "device", map[string]interface{}{
		"userID":         floorTestUserID,
		"requestID":      int(first),
		"transactionID":  int(c.tid),
		"retransmission": false,
	})
	expectDecision(t, bus, "granted", "device", map[string]interface{}{"userID": floorTestUserID, "requestID": int(first)})

	c.resendFloorRequest()
	second := c.expectStatus(300*time.Millisecond, bfcp.RequestStatusGranted)
	expectDecision(t, bus, "requested", "device", map[string]interface{}{
		"requestID":      int(second),
		"transactionID":  int(c.tid),
		"retransmission": true,
		"owner":          floorTestUserID,
		"ownerRequestID": int(first),
	})
	expectDecision(t, bus, "granted", "device", map[string]interface{}{"requestID": int(second)})

	c.requestGranted()
	expectDecision(t, bus, "requested", "device", map[string]interface{}{
		"transactionID":  int(c.tid),
		"retransmission": false,
		"owner":          floorTestUserID,
		"ownerRequestID": int(second),
	})
}

func TestFloorDecision_RoomTakesFloorBack(t *testing.T) {
	c, elem, bus := newDecisionTestClient(t)

	first := c.requestGranted()
	expectDecision(t, bus, "requested", "device", nil)
	expectDecision(t, bus, "granted", "device", map[string]interface{}{"requestID": int(first)})

	emitScreenshare(t, elem, "start-screenshare")
	expectDecision(t, bus, "requested", "room", map[string]interface{}{
		"userID":         bfcpserver.VirtualClientID,
		"owner":          floorTestUserID,
		"ownerRequestID": int(first),
	})
	expectDecision(t, bus, "preempted", "room", map[string]interface{}{
		"previousOwner":     floorTestUserID,
		"previousRequestID": int(first),
	})
	expectDecision(t, bus, "granted", "room", map[string]interface{}{"userID": bfcpserver.VirtualClientID})

	c.floorRelease(first)
	expectDecision(t, bus, "release-denied", "device", map[string]interface{}{
		"userID":        floorTestUserID,
		"transactionID": int(c.tid),
	})
}

func TestFloorDecision_DevicePreemptsRoom(t *testing.T) {
	c, elem, bus := newDecisionTestClient(t)

	emitScreenshare(t, elem, "start-screenshare")
	expectDecision(t, bus, "requested", "room", nil)
	room := expectDecision(t, bus, "granted", "room", nil)

	requestID := c.requestGrantedDespiteFloorStatus()
	expectDecision(t, bus, "requested", "device", map[string]interface{}{
		"owner":          bfcpserver.VirtualClientID,
		"ownerRequestID": room["requestID"],
	})
	expectDecision(t, bus, "preempted", "device", map[string]interface{}{
		"requestID":         int(requestID),
		"previousOwner":     bfcpserver.VirtualClientID,
		"previousRequestID": room["requestID"],
	})
	expectDecision(t, bus, "granted", "device", map[string]interface{}{"requestID": int(requestID)})
}
