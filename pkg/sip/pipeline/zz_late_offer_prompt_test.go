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

package pipeline

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/go-gst/go-gst/gst/gstsdp"
	"github.com/livekit/protocol/logger"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/res"
)

// lateOfferAnswer answers our late offer with G722 on audioPort and disables
// every other media.
func lateOfferAnswer(t *testing.T, offer string, audioPort int) string {
	t.Helper()
	msg, err := gstsdp.ParseSDPMessage(offer)
	require.NoError(t, err)
	lines := []string{"v=0", "o=- 1 1 IN IP4 127.0.0.1", "s=device", "c=IN IP4 127.0.0.1", "t=0 0"}
	for i := range msg.MediasLen() {
		media := msg.Media(i)
		if media.GetMedia() == "audio" {
			lines = append(lines, fmt.Sprintf("m=audio %d RTP/AVP 9", audioPort), "a=rtpmap:9 G722/8000")
			continue
		}
		lines = append(lines, fmt.Sprintf("m=%s 0 %s %s", media.GetMedia(), media.GetProto(), media.Format(0)))
	}
	return strings.Join(lines, "\r\n") + "\r\n"
}

// TestLateOfferPromptBeforeAnswer starts the PIN prompt while the late offer
// answer has not arrived, as when the ACK is slow: the prompt must reach the
// device in the answered codec once the answer is applied, and end on EOS.
func TestLateOfferPromptBeforeAnswer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := New(ctx, logger.GetLogger(), SipOpt{
		IP:                   "127.0.0.1",
		PortStart:            33000,
		PortEnd:              33999,
		VideoWidth:           640,
		VideoHeight:          360,
		Framerate:            15,
		ScreenshareWidth:     640,
		ScreenshareHeight:    360,
		ScreenshareFramerate: 5,
		Lang:                 "fr",
	}, "late-offer-prompt")
	require.NoError(t, err)
	defer p.Close()
	require.NoError(t, p.SetState(gst.StateReady))
	offer, err := p.EmitOfferSDP("")
	require.NoError(t, err)
	require.NoError(t, p.SetState(gst.StatePlaying))

	device, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	defer device.Close()
	var received, other atomic.Int32
	go func() {
		buf := make([]byte, 1500)
		for {
			n, err := device.Read(buf)
			if err != nil {
				return
			}
			received.Add(1)
			if n <= 12 || buf[1]&0x7f != 9 {
				other.Add(1)
			}
		}
	}()

	data, err := res.EnterPin.ReadFile("lang/fr/enter_pin.flac")
	require.NoError(t, err)
	fd, err := res.MemfdFromBytes("enter_pin", data)
	require.NoError(t, err)
	played := make(chan error, 1)
	start := time.Now()
	go func() { played <- p.PlayAudio(ctx, fd) }()

	time.Sleep(300 * time.Millisecond)
	require.NoError(t, p.EmitAckSDP(lateOfferAnswer(t, offer, device.LocalAddr().(*net.UDPAddr).Port)))

	select {
	case err := <-played:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatalf("voice prompt still playing after 20 s, %d packets received", received.Load())
	}
	require.Less(t, time.Since(start), 15*time.Second, "voice prompt ended on the EOS timeout")

	time.Sleep(500 * time.Millisecond)
	require.Greater(t, received.Load(), int32(100), "too little audio sent to the device")
	require.Zero(t, other.Load(), "audio not sent in the answered codec")
}
