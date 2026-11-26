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
	"weak"

	"github.com/go-gst/go-gst/gst"
)

const (
	rtcpTypeSR      = 200
	rtcpTypeRR      = 201
	reportBlockSize = 24
	srReportsOffset = 28
	rrReportsOffset = 8
	lostOffset      = 5
)

func clampNegativeLoss(data []byte) ([]byte, bool) {
	var out []byte
	for off := 0; off+4 <= len(data); {
		count := int(data[off] & 0x1f)
		pt := data[off+1]
		size := (int(binary.BigEndian.Uint16(data[off+2:off+4])) + 1) * 4
		if data[off]>>6 != 2 || off+size > len(data) {
			break
		}
		blocks := -1
		switch pt {
		case rtcpTypeSR:
			blocks = off + srReportsOffset
		case rtcpTypeRR:
			blocks = off + rrReportsOffset
		}
		for i := 0; blocks >= 0 && i < count; i++ {
			lost := blocks + i*reportBlockSize + lostOffset
			if lost+3 > off+size {
				break
			}
			if data[lost]&0x80 == 0 {
				continue
			}
			if out == nil {
				out = append([]byte(nil), data...)
			}
			out[lost], out[lost+1], out[lost+2] = 0, 0, 0
		}
		off += size
	}
	return out, out != nil
}

func (t *SipTrack) clampRtcpLoss() {
	pad := t.RtcpSink.GetStaticPad("sink")
	if pad == nil {
		return
	}
	tweak := weak.Make(t)
	pad.AddProbe(gst.PadProbeTypeBuffer, func(_ *gst.Pad, info *gst.PadProbeInfo) gst.PadProbeReturn {
		t := tweak.Value()
		if t == nil || t.rtcpConn == nil || t.deviceRtcpAddr == nil {
			return gst.PadProbeOK
		}
		buf := info.GetBuffer()
		if buf == nil {
			return gst.PadProbeOK
		}
		clamped, ok := clampNegativeLoss(buf.Bytes())
		if !ok {
			return gst.PadProbeOK
		}
		if _, err := t.rtcpConn.WriteToUDP(clamped, t.deviceRtcpAddr); err != nil {
			return gst.PadProbeOK
		}
		return gst.PadProbeDrop
	})
}
