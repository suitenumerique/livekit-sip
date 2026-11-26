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
	"errors"
	"fmt"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/sip/pkg/sip/pipeline/metrics"
)

var (
	ErrCallTimeout   = errors.New("pipeline call timed out")
	ErrStatsBusy     = errors.New("previous stats read still running")
	ErrNoStatsSource = errors.New("no pipeline or SIP bin to read stats from")
)

var statsTimeout = 2 * time.Second

func Bounded[T any](name string, timeout time.Duration, f func() T) (T, error) {
	done := make(chan T, 1)
	go func() {
		done <- f()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case v := <-done:
		return v, nil
	case <-timer.C:
		metrics.PipelineCallTimeout(name)
		var zero T
		return zero, fmt.Errorf("%s: %w", name, ErrCallTimeout)
	}
}

type statsResult struct {
	stats *CallStats
	err   error
}

// statsEmitter is the element whose "stats" action signal returns the call
// statistics.
type statsEmitter interface {
	Emit(signal string, args ...interface{}) (interface{}, error)
}

func (p *Pipeline) readStats() (*CallStats, error) {
	var bin statsEmitter
	if sio := p.SipIo; sio != nil {
		if sb := sio.SipBin; sb != nil {
			bin = sb
		}
	}
	return p.readStatsFrom(p.pipeline, bin)
}

// readStatsFrom reads the stats of bin in a bounded goroutine that uses only
// pipeline and bin, not the fields of p that Close resets.
func (p *Pipeline) readStatsFrom(pipeline *gst.Pipeline, bin statsEmitter) (*CallStats, error) {
	if !p.statsBusy.CompareAndSwap(false, true) {
		return p.stats.Load(), ErrStatsBusy
	}
	if pipeline == nil || bin == nil {
		p.statsBusy.Store(false)
		return p.stats.Load(), ErrNoStatsSource
	}
	res, err := Bounded("stats", statsTimeout, func() statsResult {
		defer p.statsBusy.Store(false)
		stats, err := p.getStats(pipeline, bin)
		return statsResult{stats: stats, err: err}
	})
	if err != nil {
		return p.stats.Load(), err
	}
	return res.stats, res.err
}
