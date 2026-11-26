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

	"github.com/pion/rtcp"
)

func TestClampNegativeLoss(t *testing.T) {
	raw, err := rtcp.Marshal([]rtcp.Packet{
		&rtcp.SenderReport{
			SSRC:        1,
			NTPTime:     0x0102030405060708,
			RTPTime:     90000,
			PacketCount: 10,
			OctetCount:  1000,
			Reports: []rtcp.ReceptionReport{
				{SSRC: 2, FractionLost: 0, TotalLost: 0xFFFFFF, LastSequenceNumber: 70000, Jitter: 5},
			},
		},
		&rtcp.ReceiverReport{
			SSRC: 1,
			Reports: []rtcp.ReceptionReport{
				{SSRC: 3, FractionLost: 12, TotalLost: 42, LastSequenceNumber: 500},
				{SSRC: 4, TotalLost: 0x800000, LastSequenceNumber: 600},
			},
		},
		&rtcp.SourceDescription{Chunks: []rtcp.SourceDescriptionChunk{{
			Source: 1,
			Items:  []rtcp.SourceDescriptionItem{{Type: rtcp.SDESCNAME, Text: "livekit"}},
		}}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	clamped, ok := clampNegativeLoss(raw)
	if !ok {
		t.Fatal("negative cumulative loss not detected")
	}
	pkts, err := rtcp.Unmarshal(clamped)
	if err != nil {
		t.Fatalf("clamped compound does not parse: %v", err)
	}
	if len(pkts) != 3 {
		t.Fatalf("expected 3 packets, got %d", len(pkts))
	}
	sr := pkts[0].(*rtcp.SenderReport)
	if got := sr.Reports[0]; got.TotalLost != 0 || got.LastSequenceNumber != 70000 || got.Jitter != 5 || got.SSRC != 2 {
		t.Errorf("sender report block = %+v, want loss 0 and other fields unchanged", got)
	}
	if sr.PacketCount != 10 || sr.OctetCount != 1000 {
		t.Errorf("sender info changed: %+v", sr)
	}
	rr := pkts[1].(*rtcp.ReceiverReport)
	if got := rr.Reports[0]; got.TotalLost != 42 || got.FractionLost != 12 {
		t.Errorf("positive loss changed: %+v", got)
	}
	if got := rr.Reports[1]; got.TotalLost != 0 || got.LastSequenceNumber != 600 {
		t.Errorf("receiver report block = %+v, want loss 0", got)
	}

	positive, err := rtcp.Marshal([]rtcp.Packet{&rtcp.ReceiverReport{
		SSRC:    1,
		Reports: []rtcp.ReceptionReport{{SSRC: 3, TotalLost: 7}},
	}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if out, ok := clampNegativeLoss(positive); ok || out != nil {
		t.Errorf("compound without negative loss was rewritten")
	}
}
