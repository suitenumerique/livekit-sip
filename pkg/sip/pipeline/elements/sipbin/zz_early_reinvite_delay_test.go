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
)

var cameraAndBfcpOffer = makeSDP("192.168.1.1",
	"m=audio 5000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000",
	"m=video 5002 RTP/AVP 120\r\na=rtpmap:120 H264/90000\r\na=content:main",
	"m=application 5004 UDP/BFCP *\r\na=floorctrl:c-s\r\na=confid:1\r\na=userid:2\r\na=bfcpver:1",
)

func TestEarlyReinvite_SentAfterDelay(t *testing.T) {
	f := newFixture(t, []*gst.Caps{pcmuCaps(), h264Caps()})
	defer f.close()
	ch := f.connectSendOffer(t)

	f.emitOffer(t, cameraAndBfcpOffer)
	f.emitAck(t)

	assertNoOffer(t, ch, earlyReinviteDelay-500*time.Millisecond)
	offer := waitForOffer(t, ch, 2*time.Second)
	if n := parseAnswer(t, offer).MediasLen(); n != 4 {
		t.Fatalf("expected 4 medias in the early reinvite offer, got %d", n)
	}
}

func TestEarlyReinvite_CancelledByDeviceReinviteAfterAck(t *testing.T) {
	f := newFixture(t, []*gst.Caps{pcmuCaps(), h264Caps()})
	defer f.close()
	ch := f.connectSendOffer(t)

	f.emitOffer(t, cameraAndBfcpOffer)
	time.Sleep(600 * time.Millisecond)
	f.emitAck(t)

	time.Sleep(15 * time.Millisecond)
	f.emitOffer(t, makeSDP("192.168.1.1",
		"m=audio 5000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000",
		"m=video 5002 RTP/AVP 120\r\na=rtpmap:120 H264/90000\r\na=content:main",
		"m=application 5004 UDP/BFCP *\r\na=floorctrl:c-s\r\na=confid:1\r\na=userid:2\r\na=bfcpver:1",
		"m=video 5006 RTP/AVP 121\r\na=rtpmap:121 H264/90000\r\na=content:slides",
	))
	f.emitAck(t)

	assertNoOffer(t, ch, earlyReinviteDelay+time.Second)
}

func TestEarlyReinvite_CallClosedDuringDelay(t *testing.T) {
	f := newFixture(t, []*gst.Caps{pcmuCaps(), h264Caps()})
	ch := f.connectSendOffer(t)

	f.emitOffer(t, cameraAndBfcpOffer)
	f.emitAck(t)
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	f.close()
	if d := time.Since(start); d > earlyReinviteDelay/2 {
		t.Fatalf("closing took %v: the early reinvite delay was not interrupted", d)
	}
	assertNoOffer(t, ch, earlyReinviteDelay)
}

func TestSipTransaction_ClosedChannel(t *testing.T) {
	tr := NewSipTransaction()
	select {
	case <-tr.Closed():
		t.Fatal("transaction reported closed before Close")
	default:
	}
	tr.Close()
	tr.Close()
	select {
	case <-tr.Closed():
	default:
		t.Fatal("transaction not reported closed after Close")
	}
	if _, err := tr.WaitReady(); err != ErrTransactionClosed {
		t.Fatalf("expected ErrTransactionClosed, got %v", err)
	}
}
