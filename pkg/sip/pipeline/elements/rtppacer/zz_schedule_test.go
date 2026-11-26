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

package rtppacer

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// sendBurst feeds n packets of size bytes that all wait in the queue at start,
// the pacer handling each one after the delay of the previous one, and returns
// the time at which the last one leaves.
func sendBurst(s *schedule, start time.Time, n, size int, bps uint64, maxSpread time.Duration) time.Time {
	now := start
	for range n {
		now = now.Add(s.delay(now, size, bps, maxSpread))
	}
	return now
}

func TestScheduleSpreadsABurstAtTheRate(t *testing.T) {
	var s schedule
	start := time.Unix(1000, 0)
	// 1200 bytes at 4.8 Mbit/s: one packet every 2 ms.
	last := sendBurst(&s, start, 100, 1200, 4_800_000, 300*time.Millisecond)
	require.Equal(t, 198*time.Millisecond, last.Sub(start))
}

func TestScheduleSendsTheRestOfABurstAfterMaxSpread(t *testing.T) {
	var s schedule
	start := time.Unix(1000, 0)
	last := sendBurst(&s, start, 100, 1200, 4_800_000, 100*time.Millisecond)
	require.Equal(t, 100*time.Millisecond, last.Sub(start))
}

func TestScheduleSendsAPacketAfterAPauseAtOnce(t *testing.T) {
	var s schedule
	start := time.Unix(1000, 0)
	last := sendBurst(&s, start, 10, 1200, 4_800_000, 100*time.Millisecond)
	require.Zero(t, s.delay(last.Add(time.Second), 1200, 4_800_000, 100*time.Millisecond))
}

func TestScheduleWithoutRateDoesNotDelay(t *testing.T) {
	var s schedule
	start := time.Unix(1000, 0)
	last := sendBurst(&s, start, 100, 1200, 0, 100*time.Millisecond)
	require.Equal(t, start, last)
}
