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
	"math"
	"net"
	"testing"
	"time"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/logger"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/sip/pipeline/elements/audiobus"
	"github.com/livekit/sip/res"
)

func TestLevelMeter(t *testing.T) {
	var m levelMeter
	require.Nil(t, m.snapshot())

	m.observe(-23, -20)
	m.observe(math.NaN(), -20)
	m.observe(-23, -20)
	m.observe(math.Inf(-1), math.Inf(-1))
	m.observe(-60, -55)

	l := m.snapshot()
	require.NotNil(t, l)
	require.Equal(t, 4, l.Seconds)
	require.Equal(t, 2, l.ActiveSeconds)
	require.Equal(t, -20.0, l.PeakDb)
	require.Equal(t, -23.0, l.ActiveMeanDb)
	require.InDelta(t, -26.0, l.MeanDb, 0.05)
}

func TestLevelMeterSilence(t *testing.T) {
	var m levelMeter
	m.observe(math.Inf(-1), math.Inf(-1))
	l := m.snapshot()
	require.Equal(t, 1, l.Seconds)
	require.Zero(t, l.ActiveSeconds)
	require.Equal(t, levelFloorDb, l.MeanDb)
	require.Equal(t, levelFloorDb, l.ActiveMeanDb)
	require.Equal(t, levelFloorDb, l.PeakDb)
}

func TestAudioLevelsMeterBySource(t *testing.T) {
	var a audioLevels
	require.Same(t, &a.fromDevice, a.meter(audiobus.LevelFromDevice+"-3"))
	require.Same(t, &a.toDevice, a.meter(audiobus.LevelToDevice+"-12"))
	require.Nil(t, a.meter("level0"))
}

func TestAudioLevelsFromLevelElement(t *testing.T) {
	pl, err := gst.NewPipeline("levels")
	require.NoError(t, err)
	src, err := gst.NewElementWithProperties("audiotestsrc", map[string]interface{}{
		"volume":           0.1,
		"num-buffers":      30,
		"samplesperbuffer": 4800,
	})
	require.NoError(t, err)
	caps, err := gst.NewElementWithProperties("capsfilter", map[string]interface{}{
		"caps": gst.NewCapsFromString(audiobus.Caps),
	})
	require.NoError(t, err)
	level, err := audiobus.NewLevel(audiobus.LevelToDevice)
	require.NoError(t, err)
	sink, err := gst.NewElementWithProperties("fakesink", map[string]interface{}{"sync": false})
	require.NoError(t, err)
	require.NoError(t, pl.AddMany(src, caps, level, sink))
	require.NoError(t, gst.ElementLinkMany(src, caps, level, sink))
	require.NoError(t, pl.SetState(gst.StatePlaying))
	defer pl.SetState(gst.StateNull)

	var levels audioLevels
	bus := pl.GetPipelineBus()
	for {
		msg := bus.TimedPopFiltered(gst.ClockTime(5*time.Second), gst.MessageElement|gst.MessageEOS|gst.MessageError)
		require.NotNil(t, msg, "no EOS after 5 s")
		if msg.Type() == gst.MessageEOS {
			break
		}
		if msg.Type() == gst.MessageError {
			t.Fatalf("pipeline error: %v", msg.ParseError())
		}
		if s := msg.GetStructure(); s != nil && s.Name() == "level" {
			levels.observe(msg.Source(), s)
		}
	}

	require.Nil(t, levels.fromDevice.snapshot())
	l := levels.toDevice.snapshot()
	require.NotNil(t, l)
	require.GreaterOrEqual(t, l.Seconds, 2)
	require.Equal(t, l.Seconds, l.ActiveSeconds)
	require.InDelta(t, -20.0, l.PeakDb, 0.5)
	require.InDelta(t, -23.0, l.MeanDb, 0.5)
}

func TestCallStatsLevelToDevice(t *testing.T) {
	loop := glib.NewMainLoop(glib.MainContextDefault(), false)
	go loop.Run()
	defer loop.Quit()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := New(ctx, logger.GetLogger(), SipOpt{
		IP:                   "127.0.0.1",
		PortStart:            34000,
		PortEnd:              34999,
		VideoWidth:           640,
		VideoHeight:          360,
		Framerate:            15,
		ScreenshareWidth:     640,
		ScreenshareHeight:    360,
		ScreenshareFramerate: 5,
		Lang:                 "fr",
	}, "call-stats-levels")
	require.NoError(t, err)
	defer p.Close()
	require.NoError(t, p.SetState(gst.StateReady))
	offer, err := p.EmitOfferSDP("")
	require.NoError(t, err)
	require.NoError(t, p.SetState(gst.StatePlaying))

	device, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	defer device.Close()
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, err := device.Read(buf); err != nil {
				return
			}
		}
	}()
	require.NoError(t, p.EmitAckSDP(lateOfferAnswer(t, offer, device.LocalAddr().(*net.UDPAddr).Port)))

	data, err := res.EnterPin.ReadFile("lang/fr/enter_pin.flac")
	require.NoError(t, err)
	fd, err := res.MemfdFromBytes("enter_pin", data)
	require.NoError(t, err)
	require.NoError(t, p.PlayAudio(ctx, fd))
	time.Sleep(1500 * time.Millisecond)

	stats, err := p.GetStats()
	require.NoError(t, err)
	require.NotNil(t, stats)
	l := stats.LevelToDevice
	require.NotNil(t, l, "no level measured on the audio sent to the device")
	require.GreaterOrEqual(t, l.ActiveSeconds, 3)
	require.Greater(t, l.PeakDb, -30.0)
	require.Greater(t, l.ActiveMeanDb, -50.0)
}
