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

package sipbin

import (
	"sync"
	"time"
)

const receiverReportStaleAfter = 10 * time.Second

type receiverReportKey struct {
	ssrc       uint32
	senderSSRC uint32
}

type receiverReportState struct {
	report    ReceiverReport
	changedAt time.Time
}

type receiverReportTracker struct {
	mu   sync.Mutex
	seen map[receiverReportKey]receiverReportState
}

func (r *receiverReportTracker) current(st *RTPSessionStats, now time.Time) []ReceiverReport {
	if st == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	seen := make(map[receiverReportKey]receiverReportState)
	var latest time.Time
	for _, src := range st.Sources {
		for _, rr := range src.ReceivedRR {
			key := receiverReportKey{ssrc: rr.SSRC, senderSSRC: rr.SenderSSRC}
			state, ok := r.seen[key]
			if !ok || state.report != rr {
				state = receiverReportState{report: rr, changedAt: now}
			}
			seen[key] = state
			if state.changedAt.After(latest) {
				latest = state.changedAt
			}
		}
	}
	r.seen = seen
	if latest.IsZero() || now.Sub(latest) > receiverReportStaleAfter {
		return nil
	}

	// Only the reports renewed at the latest change.
	var out []ReceiverReport
	for _, src := range st.Sources {
		for _, rr := range src.ReceivedRR {
			if seen[receiverReportKey{ssrc: rr.SSRC, senderSSRC: rr.SenderSSRC}].changedAt.Equal(latest) {
				out = append(out, rr)
			}
		}
	}
	return out
}
