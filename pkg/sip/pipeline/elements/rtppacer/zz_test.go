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

package rtppacer_test

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/sip/pipeline/elements/rtppacer"
)

func TestMain(m *testing.M) {
	gst.Init(nil)
	rtppacer.Register()
	os.Exit(m.Run())
}

// runBurst pushes 50 packets of 1200 bytes at once through a queue and the
// pacer, and returns the time between the first and the last packet at the
// sink.
func runBurst(t *testing.T, kbps, maxSpreadMs uint) time.Duration {
	t.Helper()
	pl, err := gst.NewPipelineFromString(fmt.Sprintf(
		"fakesrc num-buffers=50 sizetype=fixed sizemax=1200 filltype=zero ! capsfilter caps=application/x-rtp ! queue ! rtppacer name=pacer bitrate=%d max-spread=%d ! fakesink name=sink sync=false",
		kbps, maxSpreadMs,
	))
	require.NoError(t, err)

	sink, err := pl.GetElementByName("sink")
	require.NoError(t, err)
	var (
		mu          sync.Mutex
		first, last time.Time
		count       int
	)
	sink.GetStaticPad("sink").AddProbe(gst.PadProbeTypeBuffer, func(*gst.Pad, *gst.PadProbeInfo) gst.PadProbeReturn {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if first.IsZero() {
			first = now
		}
		last = now
		count++
		return gst.PadProbeOK
	})

	require.NoError(t, pl.SetState(gst.StatePlaying))
	msg := pl.GetPipelineBus().TimedPopFiltered(gst.ClockTime(10*time.Second), gst.MessageEOS|gst.MessageError)
	require.NoError(t, pl.SetState(gst.StateNull))
	require.NotNil(t, msg, "no EOS within 10 s")
	require.Equal(t, gst.MessageEOS, msg.Type(), msg.String())

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 50, count)
	return last.Sub(first)
}

func TestRtpPacerSpreadsABurst(t *testing.T) {
	// 1200 bytes at 960 kbit/s: one packet every 10 ms, 490 ms for 50.
	spread := runBurst(t, 960, 2000)
	require.Greater(t, spread, 400*time.Millisecond)
	require.Less(t, spread, 1500*time.Millisecond)
}

func TestRtpPacerStopsSpreadingAfterMaxSpread(t *testing.T) {
	spread := runBurst(t, 960, 100)
	require.Greater(t, spread, 80*time.Millisecond)
	require.Less(t, spread, 400*time.Millisecond)
}

func TestRtpPacerWithoutBitrateDoesNotDelay(t *testing.T) {
	spread := runBurst(t, 0, 100)
	require.Less(t, spread, 100*time.Millisecond)
}
