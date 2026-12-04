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

package sipcompositor

import (
	"testing"
	"time"
)

func TestSelectorActivity_LatestWins_NewerBranchTakesOver(t *testing.T) {
	a := &selectorActivity{latestWins: true}
	now := time.Now()

	a.register("sink_0")
	if a.observe("sink_0", now) {
		t.Fatal("first branch should not report a switch")
	}
	a.register("sink_1")
	if !a.observe("sink_1", now.Add(10*time.Millisecond)) {
		t.Fatal("newer branch should take over while the older one is still active")
	}
	if a.activeName != "sink_1" {
		t.Fatalf("active branch %q, want sink_1", a.activeName)
	}
	for i := range 5 {
		if a.observe("sink_0", now.Add(time.Duration(i+1)*time.Second)) {
			t.Fatalf("older branch took the selector back at step %d", i)
		}
	}
	if a.activeName != "sink_1" {
		t.Fatalf("active branch %q, want sink_1", a.activeName)
	}
}

func TestSelectorActivity_LatestWins_OlderBranchAfterNewerIsForgotten(t *testing.T) {
	a := &selectorActivity{latestWins: true}
	now := time.Now()

	a.register("sink_0")
	a.observe("sink_0", now)
	a.register("sink_1")
	a.observe("sink_1", now)
	a.forget("sink_1")
	a.setActive("sink_0")
	if a.observe("sink_0", now.Add(time.Second)) {
		t.Fatal("remaining branch is already active, no switch expected")
	}
	a.register("sink_2")
	if !a.observe("sink_2", now.Add(2*time.Second)) {
		t.Fatal("a branch added after the remaining one should take over")
	}
}

func TestSelectorActivity_LatestWins_StaticNewerBranchKeepsSelector(t *testing.T) {
	a := &selectorActivity{latestWins: true}
	now := time.Now()

	a.register("sink_0")
	a.observe("sink_0", now)
	a.register("sink_1")
	a.observe("sink_1", now)
	if a.observe("sink_0", now.Add(10*time.Second)) {
		t.Fatal("older branch took over while the newer one was silent")
	}
}

func TestSelectorActivity_SilenceRule_Unchanged(t *testing.T) {
	a := &selectorActivity{}
	now := time.Now()

	a.register("sink_0")
	a.observe("sink_0", now)
	a.register("sink_1")
	if a.observe("sink_1", now.Add(selectorSilence/2)) {
		t.Fatal("switched while the active branch was not silent")
	}
	if !a.observe("sink_1", now.Add(selectorSilence+time.Millisecond)) {
		t.Fatal("did not switch after the active branch went silent")
	}
	if a.activeName != "sink_1" {
		t.Fatalf("active branch %q, want sink_1", a.activeName)
	}
}
