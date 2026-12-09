package bfcpserver

import (
	"fmt"
	"time"
	"weak"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/vopenia-io/bfcp"
)

const VirtualClientID = 0x0101

func (e *BFCPServer) startScreenshare(self *gst.Element, floorID int) {
	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Received start-screenshare signal\nfloor_id=%d", floorID))

	if client := e.udpClient(); client != nil {
		e.clientStartScreenshare(self, client, floorID)
		return
	}

	floor, ok := e.bfcpServer.GetFloor(uint16(floorID))
	if !ok {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Floor not found\nfloor_id=%d", floorID))
		self.Error(fmt.Sprintf("Floor not found for floorID=%d", floorID), fmt.Errorf("floor not found"))
		return
	}
	e.roomShare.Store(true)
	postFloorDecision(self, "requested", partyRoom, floorID, VirtualClientID,
		"owner", int(floor.GetOwner()),
		"ownerRequestID", int(floor.GetFloorRequestID()),
	)

	// The signal is emitted from the compositor's streaming thread; the
	// release/grant sequence sleeps and must not stall media.
	wself := glib.WeakRefInit(self)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		self := gst.ToElement(wself.Get())
		if self == nil {
			return
		}
		e.grantFloor(self, floor, floorID)
	}()
}

func (e *BFCPServer) grantFloor(self *gst.Element, floor *bfcp.FloorStateMachine, floorID int) {
	if floor.IsGranted() {
		owner := floor.GetOwner()
		ownerRequestID := floor.GetFloorRequestID()
		if err := floor.Release(owner); err != nil {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to release floor\nfloor_id=%d\nerr=%v", floorID, err))
			self.Error(fmt.Sprintf("Failed to release floor for floorID=%d", floorID), fmt.Errorf("release failed: %v", err))
			return
		}
		e.bfcpServer.BroadcastFloorState(uint16(floorID), VirtualClientID, bfcp.RequestStatusReleased)
		time.Sleep(150 * time.Millisecond)
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Released existing floor before starting new screenshare\nfloor_id=%d\nowner=%d", floorID, owner))
		if owner != VirtualClientID {
			postFloorDecision(self, "preempted", partyRoom, floorID, VirtualClientID,
				"previousOwner", int(owner),
				"previousRequestID", int(ownerRequestID),
				"notifiedStatus", bfcp.RequestStatusReleased.String(),
			)
			e.emitFloorReleased(self, floorID, owner)
		}
	}

	requestID := uint16(e.requestID.Add(1))
	if status, err := floor.Request(VirtualClientID, requestID, bfcp.PriorityNormal); err != nil || status != bfcp.RequestStatusPending {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to request floor\nfloor_id=%d\nstatus=%v\nerr=%v", floorID, status, err))
		self.Error(fmt.Sprintf("Failed to request floor for floorID=%d", floorID), fmt.Errorf("request failed: (%v) %v", status, err))
		postFloorDecision(self, "denied", partyRoom, floorID, VirtualClientID,
			"requestID", int(requestID),
			"status", status.String(),
			"error", fmt.Sprint(err),
		)
		return
	}

	if err := floor.Grant(); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to grant floor\nfloor_id=%d\nerr=%v", floorID, err))
		self.Error(fmt.Sprintf("Failed to grant floor for floorID=%d", floorID), fmt.Errorf("grant failed: %v", err))
		postFloorDecision(self, "denied", partyRoom, floorID, VirtualClientID,
			"requestID", int(requestID),
			"error", err.Error(),
		)
		return
	}

	e.bfcpServer.BroadcastFloorState(uint16(floorID), VirtualClientID, bfcp.RequestStatusGranted)
	postFloorDecision(self, "granted", partyRoom, floorID, VirtualClientID, "requestID", int(requestID))

	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Successfully requested and granted floor\nfloor_id=%d", floorID))
}

func (e *BFCPServer) stopScreenshare(self *gst.Element, floorID int) {
	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Received stop-screenshare signal\nfloor_id=%d", floorID))

	if client := e.udpClient(); client != nil {
		e.clientStopScreenshare(self, client, floorID)
		return
	}

	floor, ok := e.bfcpServer.GetFloor(uint16(floorID))
	if !ok {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Floor not found\nfloor_id=%d", floorID))
		self.Error(fmt.Sprintf("Floor not found for floorID=%d", floorID), fmt.Errorf("floor not found"))
		return
	}
	e.roomShare.Store(false)

	if floor.IsGranted() && floor.GetOwner() != VirtualClientID {
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Room screenshare stopped while a device holds the floor\nfloor_id=%d\nowner=%d", floorID, floor.GetOwner()))
		return
	}

	requestID := floor.GetFloorRequestID()
	if err := floor.Release(VirtualClientID); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to release floor\nfloor_id=%d\nerr=%v", floorID, err))
		self.Error(fmt.Sprintf("Failed to release floor for floorID=%d", floorID), fmt.Errorf("release failed: %v", err))
		return
	}

	e.bfcpServer.BroadcastFloorState(uint16(floorID), VirtualClientID, bfcp.RequestStatusReleased)
	postFloorDecision(self, "released", partyRoom, floorID, VirtualClientID, "requestID", int(requestID))

	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Successfully released floor\nfloor_id=%d", floorID))
}

func (e *BFCPServer) registerClient(self *gst.Element, remoteAddr string, userID int, version int) {
	if err := e.bfcpServer.RegisterClient(remoteAddr, uint16(userID), e.floorID, uint8(version)); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to register BFCP client\nremote=%s\nerr=%v", remoteAddr, err))
		return
	}
	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Registered BFCP client from SDP\nremote=%s\nuser_id=%d\nversion=%d", remoteAddr, userID, version))
	e.expectedPeer.Store(&remoteAddr)
}

func (e *BFCPServer) SetupSignals(self *gst.Element) {
	e.bfcpServer.OnMessageIn = func(remote string, primitive string, version uint8, transactionID, conferenceID uint32, userID, floorID uint16) {
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("BFCP message received\nprimitive=%s\nversion=%d\nconf_id=%d\ntransaction_id=%d\nuser_id=%d\nfloor_id=%d\nremote=%s",
			primitive, version, conferenceID, transactionID, userID, floorID, remote))
		e.observeIncoming(primitive, transactionID, userID, floorID)
	}

	e.bfcpServer.OnMessageOut = func(remote string, primitive string, version uint8, transactionID, conferenceID uint32, userID, floorID uint16) {
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("BFCP message sent\nprimitive=%s\nversion=%d\nconf_id=%d\ntransaction_id=%d\nuser_id=%d\nfloor_id=%d\nremote=%s",
			primitive, version, conferenceID, transactionID, userID, floorID, remote))
	}

	e.bfcpServer.OnFloorRequest = func(floorID, userID, requestID uint16) bool {
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Floor request\nfloor_id=%d\nuser_id=%d\nrequest_id=%d", floorID, userID, requestID))

		floor, ok := e.bfcpServer.GetFloor(floorID)
		if !ok {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Floor not found\nfloor_id=%d", floorID))
			return false
		}
		owner, ownerRequestID := floor.GetOwner(), floor.GetFloorRequestID()
		requested := []interface{}{"requestID", int(requestID), "owner", int(owner), "ownerRequestID", int(ownerRequestID)}
		postFloorDecision(self, "requested", partyOf(userID), int(floorID), int(userID), append(requested, e.floorRequestFields(userID)...)...)

		if floor.IsGranted() && floor.GetOwner() != userID {
			if floor.GetOwner() != VirtualClientID {
				self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Floor is already granted, rejecting request\nfloor_id=%d\nuser_id=%d", floorID, userID))
				return false
			}
			if err := floor.Release(VirtualClientID); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to release the room screenshare floor for a device request\nfloor_id=%d\nuser_id=%d\nerr=%v", floorID, userID, err))
				return false
			}
			self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Released the room screenshare floor for a device request\nfloor_id=%d\nuser_id=%d", floorID, userID))
			postFloorDecision(self, "preempted", partyOf(userID), int(floorID), int(userID),
				"requestID", int(requestID),
				"previousOwner", int(VirtualClientID),
				"previousRequestID", int(ownerRequestID),
			)
		}

		if floor.GetOwner() == userID && !floor.IsAvailable() {
			prevRequestID := floor.GetFloorRequestID()
			if err := floor.Release(userID); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to release the previous floor request of the requester\nfloor_id=%d\nuser_id=%d\nprevious_request_id=%d\nerr=%v", floorID, userID, prevRequestID, err))
			} else {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Floor already held by the requester, replacing its previous request\nfloor_id=%d\nuser_id=%d\nprevious_request_id=%d\nrequest_id=%d", floorID, userID, prevRequestID, requestID))
			}
		}

		if self.SignalHasHandlerPending(signalOnFloorRequested, glib.Quark(0), true) {
			val, err := self.Emit("on-floor-requested", int(floorID), int(userID), int(requestID))
			if err != nil {
				self.Log(CAT, gst.LevelError, fmt.Sprintf("Error emitting on-floor-requested signal\nerr=%v", err))
				self.Error("Error emitting on-floor-requested signal", err)
				return false
			}
			handled, ok := val.(bool)
			if !ok {
				self.Log(CAT, gst.LevelError, fmt.Sprintf("Invalid return type from on-floor-requested signal handler\ntype=%T", val))
				self.Error("Invalid return type from on-floor-requested signal handler", fmt.Errorf("expected bool, got %T", val))
				return false
			}
			return handled
		}

		return true
	}

	e.bfcpServer.OnFloorGranted = func(floorID, userID, requestID uint16) {
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Floor granted\nfloor_id=%d\nuser_id=%d\nrequest_id=%d", floorID, userID, requestID))
		postFloorDecision(self, "granted", partyOf(userID), int(floorID), int(userID), "requestID", int(requestID))
		if _, err := self.Emit("on-floor-granted", int(floorID), int(userID), int(requestID)); err != nil {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Error emitting on-floor-granted signal\nerr=%v", err))
			self.Error("Error emitting on-floor-granted signal", err)
		}
	}

	e.bfcpServer.OnFloorDenied = func(floorID, userID, requestID uint16) {
		denied := []interface{}{"requestID", int(requestID)}
		if floor, ok := e.bfcpServer.GetFloor(floorID); ok {
			denied = append(denied, "owner", int(floor.GetOwner()), "state", floor.GetState().String())
		}
		postFloorDecision(self, "denied", partyOf(userID), int(floorID), int(userID), denied...)
	}

	e.bfcpServer.OnFloorReleased = func(floorID, userID uint16) {
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Floor released\nfloor_id=%d\nuser_id=%d", floorID, userID))
		postFloorDecision(self, "released", partyOf(userID), int(floorID), int(userID), e.releaseTrigger(userID)...)

		e.emitFloorReleased(self, int(floorID), userID)
		if userID != VirtualClientID && e.roomShare.Load() {
			e.regrantRoomShare(self, int(floorID))
		}
	}

	e.bfcpServer.OnClientConnect = func(remoteAddr string, userID uint16) {
		if expected := e.expectedPeer.Load(); expected != nil && *expected != remoteAddr {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("BFCP client connected from an address other than the one signalled in the SDP\naddr=%s\nexpected=%s\nuser_id=%d", remoteAddr, *expected, userID))
		}
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("BFCP client connected\naddr=%s\nuser_id=%d", remoteAddr, userID))
	}

	e.bfcpServer.OnClientDisconnect = func(remoteAddr string, userID uint16) {
		self.Log(CAT, gst.LevelInfo, fmt.Sprintf("BFCP client disconnected\naddr=%s\nuser_id=%d", remoteAddr, userID))
	}

	eweak := weak.Make(e)
	if _, err := self.Connect("start-screenshare", func(instance *gst.Element, floorID int) {
		ptr := eweak.Value()
		if ptr != nil {
			ptr.startScreenshare(instance, floorID)
		}
	}); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to connect to start-screenshare signal\nerr=%v", err))
		self.Error("Failed to connect to start-screenshare signal", err)
	}

	if _, err := self.Connect("stop-screenshare", func(instance *gst.Element, floorID int) {
		ptr := eweak.Value()
		if ptr != nil {
			ptr.stopScreenshare(instance, floorID)
		}
	}); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to connect to stop-screenshare signal\nerr=%v", err))
		self.Error("Failed to connect to stop-screenshare signal", err)
	}

	if _, err := self.Connect("register-client", func(instance *gst.Element, remoteAddr string, userID int, version int) {
		ptr := eweak.Value()
		if ptr != nil {
			ptr.registerClient(instance, remoteAddr, userID, version)
		}
	}); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to connect to register-client signal\nerr=%v", err))
		self.Error("Failed to connect to register-client signal", err)
	}

	if _, err := self.Connect("connect-server", func(instance *gst.Element, remoteAddr string, confID, userID, floorID, version int) {
		ptr := eweak.Value()
		if ptr != nil {
			ptr.connectServer(instance, remoteAddr, confID, userID, floorID, version)
		}
	}); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to connect to connect-server signal\nerr=%v", err))
		self.Error("Failed to connect to connect-server signal", err)
	}
}

func (e *BFCPServer) emitFloorReleased(self *gst.Element, floorID int, userID uint16) {
	if _, err := self.Emit("on-floor-released", floorID, int(userID)); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Error emitting on-floor-released signal\nerr=%v", err))
		self.Error("Error emitting on-floor-released signal", err)
	}
}

func (e *BFCPServer) regrantRoomShare(self *gst.Element, floorID int) {
	floor, ok := e.bfcpServer.GetFloor(uint16(floorID))
	if !ok {
		return
	}
	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Giving the floor back to the room screenshare\nfloor_id=%d", floorID))
	wself := glib.WeakRefInit(self)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		self := gst.ToElement(wself.Get())
		if self == nil || !e.roomShare.Load() {
			return
		}
		e.grantFloor(self, floor, floorID)
	}()
}
