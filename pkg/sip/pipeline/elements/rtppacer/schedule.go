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

import "time"

// schedule spaces packets at a given rate. next is the earliest send time of
// the next packet, burstStart the send time of the first packet of the
// current burst.
type schedule struct {
	next       time.Time
	burstStart time.Time
}

// delay returns how long to hold a packet of size bytes that reaches the
// pacer at now, so that packets leave at bitsPerSecond. Once a burst has been
// spread over maxSpread, the rest of it leaves without delay.
func (s *schedule) delay(now time.Time, size int, bitsPerSecond uint64, maxSpread time.Duration) time.Duration {
	if bitsPerSecond == 0 || size <= 0 {
		return 0
	}
	if !s.next.After(now) {
		s.next = now
		s.burstStart = now
	}
	sendAt := s.next
	if sendAt.Sub(s.burstStart) > maxSpread {
		sendAt = now
	}
	s.next = sendAt.Add(time.Duration(uint64(size) * 8 * uint64(time.Second) / bitsPerSecond))
	return sendAt.Sub(now)
}
