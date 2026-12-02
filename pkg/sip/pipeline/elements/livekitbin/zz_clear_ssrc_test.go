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

package livekitbin

import (
	"sync"
	"testing"
	"time"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/stretchr/testify/require"
)

var initGstForClearSSRC = sync.OnceFunc(func() {
	gst.Init(nil)
	Register()
})

func newClearSSRCBin(t *testing.T) (*gst.Element, *LivekitBin) {
	t.Helper()
	initGstForClearSSRC()
	elem, err := gst.NewElement("livekitbin")
	require.NoError(t, err)
	e, ok := glib.FromObjectUnsafePrivate(elem.Unsafe()).(*LivekitBin)
	require.True(t, ok)
	require.NoError(t, elem.SetState(gst.StateReady))
	return elem, e
}

// holdClearSSRC blocks every clear-ssrc emission on the rtpbin until release
// is closed, and closes the returned channel when the first one starts.
func holdClearSSRC(t *testing.T, e *LivekitBin, release <-chan struct{}) <-chan struct{} {
	t.Helper()
	started := make(chan struct{})
	var once sync.Once
	_, err := e.RtpBin.Connect("clear-ssrc", func(_ *gst.Element, _ uint, _ uint) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
	})
	require.NoError(t, err)
	return started
}

func TestRtpBinAutoremovesTimedOutSSRC(t *testing.T) {
	elem, e := newClearSSRCBin(t)
	defer func() { require.NoError(t, elem.SetState(gst.StateNull)) }()

	autoremove, err := e.RtpBin.GetProperty("autoremove")
	require.NoError(t, err)
	require.Equal(t, true, autoremove, "rtpbin must clear timed-out SSRCs itself")
}

func TestOnTimeoutEmitsNoClearSSRC(t *testing.T) {
	elem, e := newClearSSRCBin(t)

	release := make(chan struct{})
	defer close(release)
	started := holdClearSSRC(t, e, release)

	e.OnTimeout(1, 0x1234)
	select {
	case <-started:
		t.Fatal("clear-ssrc emitted on an SSRC timeout")
	case <-time.After(300 * time.Millisecond):
	}

	require.NoError(t, elem.SetState(gst.StateNull))
}

// TestNullWaitsForClearSSRC holds a clear-ssrc emission: the bin reaches NULL
// only once that emission is over.
func TestNullWaitsForClearSSRC(t *testing.T) {
	elem, e := newClearSSRCBin(t)

	release := make(chan struct{})
	started := holdClearSSRC(t, e, release)

	type result struct {
		emitted bool
		err     error
	}
	cleared := make(chan result, 1)
	go func() {
		emitted, err := e.clearSSRC(e.RtpBin, 1, 0x1234)
		cleared <- result{emitted, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("clear-ssrc not emitted")
	}

	nulled := make(chan error, 1)
	go func() { nulled <- elem.SetState(gst.StateNull) }()

	select {
	case <-nulled:
		close(release)
		t.Fatal("bin reached NULL while clear-ssrc was still running")
	case <-time.After(500 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-nulled:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("bin did not reach NULL after clear-ssrc ended")
	}
	r := <-cleared
	require.NoError(t, r.err)
	require.True(t, r.emitted)
}

func TestNoClearSSRCAfterTeardownStarts(t *testing.T) {
	elem, e := newClearSSRCBin(t)
	require.NoError(t, elem.SetState(gst.StatePaused))
	require.NoError(t, elem.SetState(gst.StateReady))

	release := make(chan struct{})
	defer close(release)
	started := holdClearSSRC(t, e, release)

	emitted, err := e.clearSSRC(e.RtpBin, 1, 0x1234)
	require.NoError(t, err)
	require.False(t, emitted, "clear-ssrc emitted after PAUSED to READY")
	select {
	case <-started:
		t.Fatal("clear-ssrc reached the rtpbin after PAUSED to READY")
	default:
	}

	require.NoError(t, elem.SetState(gst.StateNull))
}

func TestRtpBinGateDrain(t *testing.T) {
	var g rtpBinGate
	require.True(t, g.enter())

	drained := make(chan bool, 1)
	go func() { drained <- g.drain(time.Second) }()

	require.Eventually(t, func() bool {
		if g.enter() {
			g.leave()
			return false
		}
		return true
	}, time.Second, 5*time.Millisecond, "a draining gate refuses new emissions")
	select {
	case <-drained:
		t.Fatal("drain returned with an emission in flight")
	case <-time.After(100 * time.Millisecond):
	}

	g.leave()
	require.True(t, <-drained)

	var stuck rtpBinGate
	require.True(t, stuck.enter())
	require.False(t, stuck.drain(50*time.Millisecond), "drain gives up after its timeout")
	stuck.leave()
}
