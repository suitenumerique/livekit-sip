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

package bfcpserver_test

import (
	"net"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/vopenia-io/bfcp"
)

func newRoomShareTestClient(t *testing.T) (*floorTestClient, *gst.Element) {
	t.Helper()
	elem, err := gst.NewElementWithProperties("bfcpserver", map[string]interface{}{"bind-ip": "127.0.0.1"})
	if err != nil {
		t.Fatalf("bfcpserver element: %v", err)
	}
	if err := elem.SetState(gst.StateReady); err != nil {
		t.Fatalf("READY: %v", err)
	}
	t.Cleanup(func() { elem.SetState(gst.StateNull) })

	port, err := elem.GetProperty("port")
	if err != nil {
		t.Fatalf("port: %v", err)
	}
	conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port.(uint))})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return &floorTestClient{t: t, conn: conn}, elem
}

func (c *floorTestClient) readUntil(within time.Duration, match func(*bfcp.Message) bool) (*bfcp.Message, bool) {
	c.t.Helper()
	deadline := time.Now().Add(within)
	buf := make([]byte, 2048)
	for time.Now().Before(deadline) {
		if err := c.conn.SetReadDeadline(deadline); err != nil {
			c.t.Fatalf("deadline: %v", err)
		}
		n, err := c.conn.Read(buf)
		if err != nil {
			return nil, false
		}
		msg, err := bfcp.Decode(buf[:n])
		if err != nil {
			c.t.Fatalf("decode: %v", err)
		}
		if match(msg) {
			return msg, true
		}
	}
	return nil, false
}

func requestStatusIs(primitive bfcp.Primitive, want bfcp.RequestStatus) func(*bfcp.Message) bool {
	return func(msg *bfcp.Message) bool {
		if msg.Primitive != primitive {
			return false
		}
		infos := msg.FloorRequestInfos()
		if len(infos) == 0 {
			return false
		}
		got, _ := infos[0].Status()
		return got == want
	}
}

func (c *floorTestClient) requestGrantedDespiteFloorStatus() uint16 {
	c.t.Helper()
	c.floorRequest()
	msg, ok := c.readUntil(time.Second, func(msg *bfcp.Message) bool {
		return msg.Primitive == bfcp.PrimitiveFloorRequestStatus || msg.Primitive == bfcp.PrimitiveError
	})
	if !ok {
		c.t.Fatal("no answer to the floor request")
	}
	if msg.Primitive == bfcp.PrimitiveError {
		code, _ := msg.GetErrorCode()
		info, _ := msg.GetErrorInfo()
		c.t.Fatalf("floor request answered with Error %s %q, want FloorRequestStatus Granted", code, info)
	}
	infos := msg.FloorRequestInfos()
	if len(infos) == 0 {
		c.t.Fatal("FloorRequestStatus without FLOOR-REQUEST-INFORMATION")
	}
	if got, _ := infos[0].Status(); got != bfcp.RequestStatusGranted {
		c.t.Fatalf("FloorRequestStatus %s, want Granted", got)
	}
	return infos[0].FloorRequestID
}

func emitScreenshare(t *testing.T, elem *gst.Element, signal string) {
	t.Helper()
	if _, err := elem.Emit(signal, floorTestFloor); err != nil {
		t.Fatalf("emit %s: %v", signal, err)
	}
}

func TestFloorRequest_DevicePreemptsRoomScreenshare(t *testing.T) {
	c, elem := newRoomShareTestClient(t)

	emitScreenshare(t, elem, "start-screenshare")
	time.Sleep(200 * time.Millisecond)

	c.requestGrantedDespiteFloorStatus()
}

func TestRoomScreenshare_ReleasesDeviceFloorWithSignal(t *testing.T) {
	c, elem := newRoomShareTestClient(t)

	released := make(chan int, 4)
	if _, err := elem.Connect("on-floor-released", func(_ *gst.Element, floorID, userID int) {
		released <- userID
	}); err != nil {
		t.Fatalf("connect on-floor-released: %v", err)
	}

	c.requestGranted()
	emitScreenshare(t, elem, "start-screenshare")

	select {
	case userID := <-released:
		if userID != floorTestUserID {
			t.Fatalf("on-floor-released for user %d, want %d", userID, floorTestUserID)
		}
	case <-time.After(time.Second):
		t.Fatal("no on-floor-released for the device when the room screenshare took the floor")
	}
}

func TestFloorRelease_GivesFloorBackToRoomScreenshare(t *testing.T) {
	c, elem := newRoomShareTestClient(t)

	emitScreenshare(t, elem, "start-screenshare")
	time.Sleep(200 * time.Millisecond)

	requestID := c.requestGrantedDespiteFloorStatus()
	c.floorRelease(requestID)
	if _, ok := c.readUntil(time.Second, requestStatusIs(bfcp.PrimitiveFloorRequestStatus, bfcp.RequestStatusReleased)); !ok {
		t.Fatal("device release not acknowledged")
	}
	if _, ok := c.readUntil(time.Second, requestStatusIs(bfcp.PrimitiveFloorStatus, bfcp.RequestStatusGranted)); !ok {
		t.Fatal("floor not given back to the room screenshare after the device released it")
	}
}

func TestRoomScreenshareStop_WhileDeviceHoldsFloor(t *testing.T) {
	c, elem := newRoomShareTestClient(t)

	emitScreenshare(t, elem, "start-screenshare")
	time.Sleep(200 * time.Millisecond)

	requestID := c.requestGrantedDespiteFloorStatus()
	emitScreenshare(t, elem, "stop-screenshare")
	time.Sleep(100 * time.Millisecond)

	c.floorRelease(requestID)
	if _, ok := c.readUntil(time.Second, requestStatusIs(bfcp.PrimitiveFloorRequestStatus, bfcp.RequestStatusReleased)); !ok {
		t.Fatal("device release not acknowledged")
	}
	if _, ok := c.readUntil(500*time.Millisecond, requestStatusIs(bfcp.PrimitiveFloorStatus, bfcp.RequestStatusGranted)); ok {
		t.Fatal("floor given back to a room screenshare that had stopped")
	}

	c.requestGrantedDespiteFloorStatus()
}
