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
	"time"

	"github.com/go-gst/go-gst/gst"
)

const clearSSRCDrainTimeout = 5 * time.Second

// rtpBinGate counts the clear-ssrc emissions in flight and refuses new ones
// once closed.
type rtpBinGate struct {
	mu     sync.Mutex
	closed bool
	busy   sync.WaitGroup
}

func (g *rtpBinGate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.busy.Add(1)
	return true
}

func (g *rtpBinGate) leave() {
	g.busy.Done()
}

func (g *rtpBinGate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// drain closes the gate and waits for the emissions in flight, at most timeout.
func (g *rtpBinGate) drain(timeout time.Duration) bool {
	g.close()
	done := make(chan struct{})
	go func() {
		g.busy.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// clearSSRC emits clear-ssrc on rtpBin unless the bin is closing. It reports
// whether the signal was emitted.
func (e *LivekitBin) clearSSRC(rtpBin *gst.Element, session, ssrc uint) (bool, error) {
	if rtpBin == nil || e.Is(RoomStateClosed) || !e.rtpBinGate.enter() {
		return false, nil
	}
	defer e.rtpBinGate.leave()
	if _, err := rtpBin.Emit("clear-ssrc", session, ssrc); err != nil {
		return false, err
	}
	return true, nil
}
