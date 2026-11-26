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
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/stretchr/testify/require"
)

func TestFlushSinkPadsUnblocksStuckNullTransition(t *testing.T) {
	gst.Init(nil)
	pl, err := gst.NewPipeline("flush-stuck")
	require.NoError(t, err)
	src, err := gst.NewElementWithProperties("audiotestsrc", map[string]interface{}{"is-live": true})
	require.NoError(t, err)
	bin, err := gst.NewBinFromString("queue name=q max-size-buffers=1 max-size-bytes=0 max-size-time=0 ! fakesink sync=false async=false", true)
	require.NoError(t, err)
	require.NoError(t, pl.AddMany(src, bin.Element))
	require.NoError(t, src.Link(bin.Element))

	q, err := bin.GetElementByName("q")
	require.NoError(t, err)
	q.GetStaticPad("src").AddProbe(gst.PadProbeTypeBlockDownstream, func(*gst.Pad, *gst.PadProbeInfo) gst.PadProbeReturn {
		return gst.PadProbeOK
	})

	require.NoError(t, pl.SetState(gst.StatePlaying))
	time.Sleep(500 * time.Millisecond)
	require.NoError(t, bin.SetLockedState(true))

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = pl.SetState(gst.StateNull)
	}()
	select {
	case <-done:
		t.Fatal("the pipeline reached NULL without a flush: the stuck close is not reproduced")
	case <-time.After(time.Second):
	}

	require.Positive(t, flushSinkPads(pl))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the pipeline did not reach NULL after flushing its sink pads")
	}

	require.NoError(t, bin.SetLockedState(false))
	require.NoError(t, bin.SetState(gst.StateNull))
	require.Equal(t, gst.StateNull, src.GetCurrentState())
}
