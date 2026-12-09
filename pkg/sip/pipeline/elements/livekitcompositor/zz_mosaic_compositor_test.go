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

package livekitcompositor_test

import (
	"errors"
	"fmt"
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/testutils"
)

const (
	mosaicWidth      = 1280
	mosaicHeight     = 720
	mosaicBackground = 0x181B24
)

type frameGrab struct {
	want  atomic.Bool
	frame atomic.Pointer[[]byte]
}

func grabCameraFrames(t *testing.T, compositor *gst.Element) *frameGrab {
	t.Helper()
	pad := compositor.GetStaticPad(fmt.Sprintf("src_%d", livekit.TrackSource_CAMERA))
	if pad == nil {
		t.Fatal("no camera src pad on the compositor")
	}
	g := &frameGrab{}
	pad.AddProbe(gst.PadProbeTypeBuffer, func(_ *gst.Pad, info *gst.PadProbeInfo) gst.PadProbeReturn {
		if !g.want.Load() {
			return gst.PadProbeOK
		}
		if buf := info.GetBuffer(); buf != nil {
			if data := buf.Bytes(); len(data) >= mosaicWidth*mosaicHeight*4 {
				g.frame.Store(&data)
				g.want.Store(false)
			}
		}
		return gst.PadProbeOK
	})
	return g
}

func (g *frameGrab) next(t *testing.T) []byte {
	t.Helper()
	g.frame.Store(nil)
	g.want.Store(true)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if f := g.frame.Load(); f != nil {
			return *f
		}
	}
	t.Fatal("no camera frame captured")
	return nil
}

func rgbAt(frame []byte, x, y int) uint32 {
	i := (y*mosaicWidth + x) * 4
	return uint32(frame[i+2])<<16 | uint32(frame[i+1])<<8 | uint32(frame[i])
}

func rgbNear(got, want uint32, tolerance int) bool {
	for shift := 0; shift <= 16; shift += 8 {
		if d := int(got>>shift&0xff) - int(want>>shift&0xff); d < -tolerance || d > tolerance {
			return false
		}
	}
	return true
}

func TestMosaic_CompositorLeavesNoBlackAroundTheTiles(t *testing.T) {
	defer testutils.AssertNoLeaks(t)

	sources := []struct {
		sid           string
		ssrc          uint
		width, height int
		color         uint32
	}{
		{"p1", 3001, 640, 360, 0x00C000},
		{"p2", 3002, 640, 480, 0xC00000},
		{"p3", 3003, 360, 640, 0x0000C0},
		{"p4", 3004, 640, 360, 0xC0C000},
		{"p5", 3005, 480, 480, 0x00C0C0},
		{"p6", 3006, 640, 360, 0xC000C0},
	}

	pipeline, compositor := newPipeline(t, "test-camera-mosaic")
	participants := make([]*cameraParticipant, len(sources))
	sids := make([]string, len(sources))
	for i, s := range sources {
		p := attachCameraParticipant(t, pipeline, compositor, s.sid, s.ssrc, i)
		if err := errors.Join(
			p.Src.SetProperty("pattern", 17),
			p.Src.SetProperty("foreground-color", 0xFF000000|s.color),
			p.Caps.SetProperty("caps", gst.NewCapsFromString(fmt.Sprintf("video/x-raw,format=I420,width=%d,height=%d,framerate=15/1", s.width, s.height))),
		); err != nil {
			t.Fatalf("failed to configure %s: %v", s.sid, err)
		}
		participants[i] = p
		sids[i] = s.sid
	}
	grab := grabCameraFrames(t, compositor)
	sink := newFakeSink(t, pipeline)
	linkCompositorVideoOut(t, compositor, sink.Convert)

	if err := pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatalf("failed to set PLAYING: %v", err)
	}
	time.Sleep(1 * time.Second)

	steps := []struct {
		tiles      []image.Rectangle
		background [][2]int
	}{
		{
			tiles: []image.Rectangle{image.Rect(0, 0, 1280, 720)},
		},
		{
			tiles:      []image.Rectangle{image.Rect(0, 181, 636, 538), image.Rect(644, 181, 1280, 538)},
			background: [][2]int{{640, 360}, {640, 90}, {640, 630}, {684, 360}, {1240, 360}},
		},
		{
			tiles:      []image.Rectangle{image.Rect(4, 0, 636, 356), image.Rect(644, 0, 1276, 356), image.Rect(4, 364, 636, 720)},
			background: [][2]int{{2, 178}, {640, 178}, {683, 178}, {320, 360}, {100, 542}, {960, 540}},
		},
		{
			tiles: []image.Rectangle{
				image.Rect(0, 120, 421, 356), image.Rect(429, 120, 850, 356), image.Rect(858, 120, 1279, 356),
				image.Rect(0, 364, 421, 600), image.Rect(429, 364, 850, 600), image.Rect(858, 364, 1279, 600),
			},
			background: [][2]int{{640, 60}, {640, 660}, {640, 360}, {425, 238}, {460, 238}, {900, 238}, {1279, 238}, {440, 482}},
		},
	}
	for _, step := range steps {
		n := len(step.tiles)
		emitActiveSpeakers(t, compositor, sids[:n]...)
		time.Sleep(500 * time.Millisecond)
		frame := grab.next(t)

		for i, tile := range step.tiles {
			cx, cy := (tile.Min.X+tile.Max.X)/2, (tile.Min.Y+tile.Max.Y)/2
			if got := rgbAt(frame, cx, cy); !rgbNear(got, sources[i].color, 48) {
				t.Errorf("%d tiles: center of %s is %06x, want about %06x", n, sources[i].sid, got, sources[i].color)
			}
			for x := range mosaicWidth {
				if rgbAt(frame, x, cy) == 0 {
					t.Errorf("%d tiles: black pixel at (%d,%d)", n, x, cy)
					break
				}
			}
			for y := range mosaicHeight {
				if rgbAt(frame, cx, y) == 0 {
					t.Errorf("%d tiles: black pixel at (%d,%d)", n, cx, y)
					break
				}
			}
		}
		for _, p := range step.background {
			if got := rgbAt(frame, p[0], p[1]); got != mosaicBackground {
				t.Errorf("%d tiles: (%d,%d) is %06x, want the background %06x", n, p[0], p[1], got, mosaicBackground)
			}
		}
		if n == 1 {
			for _, p := range [][2]int{{0, 0}, {1, 360}, {1279, 0}, {1279, 719}} {
				if got := rgbAt(frame, p[0], p[1]); !rgbNear(got, sources[0].color, 48) {
					t.Errorf("single tile: (%d,%d) is %06x, want the camera edge to edge", p[0], p[1], got)
				}
			}
		}
	}

	for _, p := range participants {
		p.release(compositor)
	}
	if err := pipeline.SetState(gst.StateNull); err != nil {
		t.Fatalf("failed to set NULL: %v", err)
	}
	for _, p := range participants {
		p.cleanup()
	}
	sink.cleanup()
	compositor = nil
	pipeline = nil
	_, _ = compositor, pipeline
}
