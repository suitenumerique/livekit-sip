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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/vopenia-io/go-pangocairo/cairo"
)

func isCameraBranchElement(name string) bool {
	return strings.HasPrefix(name, "compositor") ||
		strings.HasPrefix(name, "cairooverlay") ||
		strings.HasPrefix(name, "capsfilter")
}

// TestCamera_DrawDuringInit enables the camera on a playing compositor, holds
// the init once its three elements are PLAYING and waits for the overlay to
// draw a frame before letting the init return.
func TestCamera_DrawDuringInit(t *testing.T) {
	pipeline, compositor := newPipeline(t, "test-camera-draw-during-init")

	sink, err := gst.NewElementWithProperties("fakesink", map[string]any{
		"sync":  false,
		"async": false,
	})
	if err != nil {
		t.Fatalf("failed to create fakesink: %v", err)
	}
	if err := pipeline.Add(sink); err != nil {
		t.Fatalf("failed to add fakesink: %v", err)
	}

	if _, err := compositor.Connect("pad-added", func(_ *gst.Element, pad *gst.Pad) {
		if pad.GetName() != "src_1" {
			return
		}
		if ret := pad.Link(sink.GetStaticPad("sink")); ret != gst.PadLinkOK {
			t.Errorf("failed to link camera output: %v", ret)
		}
	}); err != nil {
		t.Fatalf("failed to connect pad-added: %v", err)
	}

	drawn := make(chan struct{})
	var drawnOnce sync.Once
	if _, err := compositor.Connect("element-added", func(_ *gst.Element, child *gst.Element) {
		if !strings.HasPrefix(child.GetName(), "cairooverlay") {
			return
		}
		if _, err := child.Connect("draw", func(_ *gst.Element, _ *cairo.Context, _ gst.ClockTime) {
			drawnOnce.Do(func() { close(drawn) })
		}); err != nil {
			t.Errorf("failed to connect draw: %v", err)
		}
	}); err != nil {
		t.Fatalf("failed to connect element-added: %v", err)
	}

	held := make(chan struct{})
	release := make(chan struct{})
	var playing atomic.Int32
	pipeline.GetPipelineBus().SetSyncHandler(func(msg *gst.Message) gst.BusSyncReply {
		if msg.Type() != gst.MessageStateChanged || !isCameraBranchElement(msg.Source()) {
			return gst.BusPass
		}
		if _, state := msg.ParseStateChanged(); state != gst.StatePlaying {
			return gst.BusPass
		}
		if playing.Add(1) == 3 {
			close(held)
			select {
			case <-release:
			case <-time.After(10 * time.Second):
			}
		}
		return gst.BusPass
	})

	if err := pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatalf("failed to set PLAYING: %v", err)
	}

	initDone := make(chan error, 1)
	go func() { initDone <- compositor.SetProperty("camera", true) }()

	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("camera init never brought its elements to PLAYING")
	}

	select {
	case <-drawn:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("no camera frame drawn while the init was held")
	}
	close(release)

	select {
	case err := <-initDone:
		if err != nil {
			t.Fatalf("failed to enable the camera: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("camera init did not return")
	}

	if err := pipeline.SetState(gst.StateNull); err != nil {
		t.Fatalf("failed to set NULL: %v", err)
	}
}
