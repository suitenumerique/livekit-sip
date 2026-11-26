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
	"slices"
	"testing"

	"github.com/go-gst/go-gst/gst"
)

func answerVideoFormats(t *testing.T, offerVideo string) []string {
	t.Helper()
	f := newFixture(t, []*gst.Caps{pcmuAnyCaps(), h264AnyCaps()})
	defer f.close()
	answer := f.emitOffer(t, makeSDP("192.168.1.1",
		"m=audio 5000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000",
		offerVideo,
	))
	f.emitAck(t)
	video := parseAnswer(t, answer).Media(1)
	if video.GetPort() == 0 {
		t.Fatal("video disabled in the answer")
	}
	var formats []string
	for _, format := range video.Formats() {
		formats = append(formats, format)
	}
	return formats
}

func TestNegotiate_H264PacketizationMode0DroppedWhenMode1Offered(t *testing.T) {
	formats := answerVideoFormats(t, "m=video 5002 RTP/AVP 97 126\r\n"+
		"a=rtpmap:97 H264/90000\r\na=fmtp:97 profile-level-id=42e016;packetization-mode=0\r\n"+
		"a=rtpmap:126 H264/90000\r\na=fmtp:126 profile-level-id=42e016;packetization-mode=1\r\n"+
		"a=content:main")
	if slices.Contains(formats, "97") {
		t.Errorf("answer keeps H264 packetization-mode 0 (PT 97): %v", formats)
	}
	if !slices.Contains(formats, "126") {
		t.Errorf("answer drops H264 packetization-mode 1 (PT 126): %v", formats)
	}
}

func TestNegotiate_H264PacketizationMode0KeptWhenAlone(t *testing.T) {
	formats := answerVideoFormats(t, "m=video 5002 RTP/AVP 97\r\n"+
		"a=rtpmap:97 H264/90000\r\na=fmtp:97 profile-level-id=42e016;packetization-mode=0\r\n"+
		"a=content:main")
	if !slices.Contains(formats, "97") {
		t.Errorf("answer drops the only H264 format offered: %v", formats)
	}
}
