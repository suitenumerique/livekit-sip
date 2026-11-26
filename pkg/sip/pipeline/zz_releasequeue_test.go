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
	"runtime"
	"testing"
	"time"
)

func TestReleaseQueue_RunsInOrderOutsideTheCaller(t *testing.T) {
	var q releaseQueue
	release := make(chan struct{})
	order := make(chan string, 3)
	q.add("a", func() { <-release; order <- "a" })
	q.add("b", func() { order <- "b" })
	q.add("c", func() { order <- "c" })
	close(release)
	if !q.waitAll(time.Second) {
		t.Fatal("queue not drained")
	}
	for _, want := range []string{"a", "b", "c"} {
		if got := <-order; got != want {
			t.Errorf("ran %s, want %s", got, want)
		}
	}
}

func TestReleaseQueue_WaitIsBoundedAndPerKey(t *testing.T) {
	var q releaseQueue
	release := make(chan struct{})
	defer close(release)
	q.add("stuck", func() { <-release })
	if q.wait("stuck", 10*time.Millisecond) {
		t.Error("wait returned true for a stuck release")
	}
	if !q.wait("other", 10*time.Millisecond) {
		t.Error("wait blocked on a key with no release")
	}
	if q.waitAll(10 * time.Millisecond) {
		t.Error("waitAll returned true with a stuck release")
	}
}

func TestReleaseQueue_WaitEndsWhenReleased(t *testing.T) {
	var q releaseQueue
	release := make(chan struct{})
	q.add("k", func() { <-release })
	go func() {
		time.Sleep(10 * time.Millisecond)
		close(release)
	}()
	if !q.wait("k", time.Second) {
		t.Fatal("wait timed out")
	}
	if !q.wait("k", 0) {
		t.Error("key still pending after its release")
	}
}

func TestReleaseQueue_ReAddAfterATimeoutKeepsTheNewestPending(t *testing.T) {
	var q releaseQueue
	first := make(chan struct{})
	second := make(chan struct{})
	q.add("k", func() { <-first })
	q.add("k", func() { <-second })
	close(first)
	time.Sleep(10 * time.Millisecond)
	if q.wait("k", 10*time.Millisecond) {
		t.Error("the first release cleared the pending entry of the second")
	}
	close(second)
	if !q.wait("k", time.Second) {
		t.Error("second release not seen")
	}
}

func TestReleaseQueue_DrainGoroutineEnds(t *testing.T) {
	var q releaseQueue
	before := runtime.NumGoroutine()
	for range 100 {
		q.add("k", func() {})
	}
	if !q.waitAll(time.Second) {
		t.Fatal("queue not drained")
	}
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Errorf("goroutines went from %d to %d", before, after)
	}
}
