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

	"github.com/stretchr/testify/require"
)

const testOurSSRC uint32 = 0x1234

type fakeDeviceReports struct {
	bySender map[uint32]ReceiverReport
	order    []uint32
}

func (d *fakeDeviceReports) report(sender uint32, fractionLost uint8, extHighestSeq uint32) {
	if d.bySender == nil {
		d.bySender = make(map[uint32]ReceiverReport)
	}
	if _, ok := d.bySender[sender]; !ok {
		d.order = append(d.order, sender)
	}
	d.bySender[sender] = ReceiverReport{
		SSRC:          testOurSSRC,
		SenderSSRC:    sender,
		FractionLost:  fractionLost,
		ExtHighestSeq: extHighestSeq,
		RoundTrip:     65536 * 40 / 1000,
	}
}

func (d *fakeDeviceReports) stats() *RTPSessionStats {
	rrs := make([]ReceiverReport, 0, len(d.order))
	for _, sender := range d.order {
		rrs = append(rrs, d.bySender[sender])
	}
	return &RTPSessionStats{Sources: []RTPSourceStats{
		{SSRC: 0x9999},
		{SSRC: testOurSSRC, Internal: true, IsSender: true, ReceivedRR: rrs},
	}}
}

func allReports(st *RTPSessionStats) []ReceiverReport {
	var out []ReceiverReport
	for _, src := range st.Sources {
		out = append(out, src.ReceivedRR...)
	}
	return out
}

func TestLinkFeedback_HoldResumeCyclesLeaveNoFrozenLoss(t *testing.T) {
	var (
		device  fakeDeviceReports
		tracker receiverReportTracker
		seq     uint32
	)
	now := time.Unix(1000, 0)
	tick := func() (uint8, int) {
		now = now.Add(time.Second)
		rtt, loss := linkFeedback(tracker.current(device.stats(), now))
		return loss, rtt
	}

	// Each resume brings a new device SSRC whose first report carries the
	// sequence jump, then the device goes on hold and that report freezes.
	for cycle := uint32(0); cycle < 10; cycle++ {
		seq += 1000
		device.report(0x100+cycle, 150, seq)
		loss, _ := tick()
		require.Equal(t, uint8(150), loss, "cycle %d: the resume report counts while it is the latest", cycle)
		for i := 0; i < 8; i++ {
			tick()
		}
	}

	final := uint32(0x200)
	for i := 0; i < 30; i++ {
		seq += 100
		if i%3 == 0 {
			device.report(final, 0, seq)
		}
		loss, rtt := tick()
		require.Zero(t, loss, "tick %d: frozen reports of former device SSRCs must not count", i)
		require.Equal(t, 39, rtt)
	}

	_, frozenMax := linkFeedback(allReports(device.stats()))
	require.Equal(t, uint8(150), frozenMax, "all received reports still hold the frozen loss")
}

func TestReceiverReports_SilentReporterGoesStale(t *testing.T) {
	var (
		device  fakeDeviceReports
		tracker receiverReportTracker
	)
	now := time.Unix(1000, 0)
	device.report(0x100, 80, 500)
	require.Len(t, tracker.current(device.stats(), now), 1)

	require.Len(t, tracker.current(device.stats(), now.Add(receiverReportStaleAfter)), 1)
	require.Empty(t, tracker.current(device.stats(), now.Add(receiverReportStaleAfter+time.Second)))

	device.report(0x100, 0, 600)
	reports := tracker.current(device.stats(), now.Add(receiverReportStaleAfter+2*time.Second))
	require.Len(t, reports, 1)
	require.Zero(t, reports[0].FractionLost)
}

func TestReceiverReports_LatestRenewalWins(t *testing.T) {
	var (
		device  fakeDeviceReports
		tracker receiverReportTracker
	)
	now := time.Unix(1000, 0)
	device.report(0x100, 10, 500)
	device.report(0x101, 20, 500)
	_, loss := linkFeedback(tracker.current(device.stats(), now))
	require.Equal(t, uint8(20), loss, "reports first seen together all count")

	now = now.Add(time.Second)
	device.report(0x100, 5, 600)
	reports := tracker.current(device.stats(), now)
	require.Len(t, reports, 1)
	require.Equal(t, uint32(0x100), reports[0].SenderSSRC)

	now = now.Add(time.Second)
	reports = tracker.current(device.stats(), now)
	require.Len(t, reports, 1, "an unchanged report keeps its renewal time")
	require.Equal(t, uint32(0x100), reports[0].SenderSSRC)

	packetsLost, _, extHighestSeq := deviceReportDetails(reports)
	require.Zero(t, packetsLost)
	require.Equal(t, uint32(600), extHighestSeq)
}

func TestReceiverReports_NoReports(t *testing.T) {
	var tracker receiverReportTracker
	now := time.Unix(1000, 0)
	require.Empty(t, tracker.current(nil, now))
	require.Empty(t, tracker.current(&RTPSessionStats{}, now))
	rtt, loss := linkFeedback(nil)
	require.Zero(t, rtt)
	require.Zero(t, loss)
}
