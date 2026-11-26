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
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
	"github.com/pion/rtcp"
)

func remoteSource(t *testing.T, sipbin *gst.Element, kind livekit.TrackSource, ssrc uint32) (RTPSourceStats, bool) {
	t.Helper()
	v, err := sipbin.Emit("stats")
	if err != nil {
		t.Fatal("failed to emit stats:", err)
	}
	st, ok := v.(*gst.Structure)
	if !ok {
		t.Fatalf("stats is %T", v)
	}
	sv, err := st.GetValue(kind.String())
	if err != nil {
		return RTPSourceStats{}, false
	}
	stats, ok := sv.(glib.ArbitraryValue).Data.(*RTPSessionStats)
	if !ok {
		return RTPSourceStats{}, false
	}
	for _, src := range stats.Sources {
		if src.SSRC == ssrc && !src.Internal {
			return src, true
		}
	}
	return RTPSourceStats{}, false
}

func TestReceiveStatsWhenRTPStartsAtSeqZeroAfterSenderReport(t *testing.T) {
	f := newFixture(t, []*gst.Caps{pcmuCaps()})
	defer f.close()

	answer := f.emitOffer(t, makeSDP("127.0.0.1", "m=audio 5000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000"))
	f.emitAck(t)
	rtpPort := int(parseAnswer(t, answer).Media(0).GetPort())

	sink, err := gst.NewElementWithProperties("fakesink", map[string]any{"sync": false, "async": false})
	if err != nil {
		t.Fatal("failed to create fakesink:", err)
	}
	if err := f.pipeline.Add(sink); err != nil {
		t.Fatal("failed to add fakesink:", err)
	}
	audioPrefix := fmt.Sprintf("recv_rtp_src_%d_", livekit.TrackSource_MICROPHONE)
	wsink := glib.WeakRefInit(sink)
	f.sipbin.Connect("pad-added", func(_ *gst.Element, pad *gst.Pad) {
		if !strings.HasPrefix(pad.GetName(), audioPrefix) {
			return
		}
		if s := gst.ToElement(wsink.Get()); s != nil {
			s.SyncStateWithParent()
			pad.Link(s.GetStaticPad("sink"))
		}
	})

	if err := f.pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatal("failed to set pipeline to PLAYING:", err)
	}

	const ssrc = 0x0BADF00D
	rtcpConn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: rtpPort + 1})
	if err != nil {
		t.Fatal(err)
	}
	defer rtcpConn.Close()
	sr, err := rtcp.Marshal([]rtcp.Packet{
		&rtcp.SenderReport{SSRC: ssrc, NTPTime: 0x0102030405060708, RTPTime: 0},
		&rtcp.SourceDescription{Chunks: []rtcp.SourceDescriptionChunk{{
			Source: ssrc,
			Items:  []rtcp.SourceDescriptionItem{{Type: rtcp.SDESCNAME, Text: "device"}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rtcpConn.Write(sr); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	rtpConn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: rtpPort})
	if err != nil {
		t.Fatal(err)
	}
	defer rtpConn.Close()
	const sent = 100
	pkt := make([]byte, 12+160)
	pkt[0] = 0x80
	binary.BigEndian.PutUint32(pkt[8:12], ssrc)
	for i := range sent {
		binary.BigEndian.PutUint16(pkt[2:4], uint16(i))
		binary.BigEndian.PutUint32(pkt[4:8], uint32(i*160))
		if _, err := rtpConn.Write(pkt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		src, ok := remoteSource(t, f.sipbin, livekit.TrackSource_MICROPHONE, ssrc)
		if ok && src.SentRB && src.LastSentRB != nil {
			if src.LastSentRB.ExtHighestSeq >= 1<<16 || src.LastSentRB.PacketsLost >= 1<<16 || src.PacketsLost >= 1<<16 {
				t.Fatalf("a sequence cycle was counted for a stream starting at 0: ext_highest_seq=%d rb_lost=%d lost=%d", src.LastSentRB.ExtHighestSeq, src.LastSentRB.PacketsLost, src.PacketsLost)
			}
			if src.PacketsReceived == 0 {
				t.Fatal("no RTP counted for the device source")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no receiver report generated for the device source (found=%t)", ok)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
