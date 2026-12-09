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

package sipbin

import (
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
)

func waitTransactionPending(t *testing.T, f *sipBinFixture, want TransactionPendingKind, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		val, err := f.sipbin.GetProperty("transaction-pending")
		if err != nil {
			t.Fatalf("failed to read transaction-pending: %v", err)
		}
		if val == int(want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("transaction-pending=%v after %s, want %d", val, timeout, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func assertNoBusError(t *testing.T, f *sipBinFixture) {
	t.Helper()
	bus := f.pipeline.GetPipelineBus()
	for msg := bus.TimedPopFiltered(0, gst.MessageError); msg != nil; msg = bus.TimedPopFiltered(0, gst.MessageError) {
		t.Errorf("unexpected error on the bus: %v", msg.ParseError())
	}
}

func sendingTracks(e *SipBin, kinds ...livekit.TrackSource) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, kind := range kinds {
		if e.Tracks[kind] == nil || !e.Tracks[kind].send {
			return false
		}
	}
	return true
}

func TestReInvite_MissingAckReleasesNegotiation(t *testing.T) {
	oldAck, oldOffer := ackTimeout, offerReadyTimeout
	ackTimeout, offerReadyTimeout = 200*time.Millisecond, 200*time.Millisecond
	defer func() { ackTimeout, offerReadyTimeout = oldAck, oldOffer }()

	f := newFixture(t, []*gst.Caps{pcmuCaps(), h264Caps()})
	defer f.close()

	if offer := f.emitOffer(t, ""); offer == "" {
		t.Fatal("expected a late offer")
	}
	f.emitAckWithSDP(t, lateOfferAnswer("sendrecv"))

	if offer := f.emitOffer(t, ""); offer == "" {
		t.Fatal("expected a late offer for the re-INVITE without SDP")
	}
	waitTransactionPending(t, f, TransactionPendingKindNone, 2*time.Second)

	answer := f.emitOffer(t, lateOfferAnswer("sendrecv"))
	if answer == "" {
		t.Fatal("expected the next re-INVITE to be answered once the missing ACK timed out")
	}
	f.emitAck(t)
	waitTransactionPending(t, f, TransactionPendingKindNone, time.Second)

	f.emitAckWithSDP(t, lateOfferAnswer("inactive"))
	if !sendingTracks(goSipBin(t, f), livekit.TrackSource_MICROPHONE, livekit.TrackSource_CAMERA) {
		t.Error("a stray ACK must not change the negotiated media")
	}
	assertNoBusError(t, f)
}

func TestReInvite_AckWithoutMediaIsIgnored(t *testing.T) {
	f := newFixture(t, []*gst.Caps{pcmuCaps(), h264Caps()})
	defer f.close()

	if offer := f.emitOffer(t, ""); offer == "" {
		t.Fatal("expected a late offer")
	}
	f.emitAckWithSDP(t, lateOfferAnswer("sendrecv"))

	e := goSipBin(t, f)
	if !sendingTracks(e, livekit.TrackSource_MICROPHONE, livekit.TrackSource_CAMERA) {
		t.Fatal("expected microphone and camera tracks after the first answer")
	}

	if offer := f.emitOffer(t, ""); offer == "" {
		t.Fatal("expected a late offer for the re-INVITE without SDP")
	}
	f.emitAckWithSDP(t, makeSDP("192.168.1.1"))

	if !sendingTracks(e, livekit.TrackSource_MICROPHONE, livekit.TrackSource_CAMERA) {
		t.Error("an answer without media must not remove the existing tracks")
	}
	assertNoBusError(t, f)
	waitTransactionPending(t, f, TransactionPendingKindNone, time.Second)

	if answer := f.emitOffer(t, lateOfferAnswer("sendrecv")); answer == "" {
		t.Fatal("expected the next re-INVITE to be answered")
	}
	f.emitAck(t)
}
