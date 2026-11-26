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

package videoh264

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestKeyframeInFlight(t *testing.T) {
	t0 := time.Unix(1000, 0)

	e := &VideoH264{usage: UsageScreenshare}
	require.False(t, e.keyframeInFlight(t0), "no keyframe sent yet")

	e.lastKeyframeOut = t0
	e.rttMs.Store(20)
	// Slides: 200 ms spread + 2 x 20 ms + 300 ms = 540 ms.
	require.True(t, e.keyframeInFlight(t0.Add(500*time.Millisecond)))
	require.False(t, e.keyframeInFlight(t0.Add(600*time.Millisecond)))

	e.usage = "camera"
	// Camera: 100 ms spread + 2 x 20 ms + 300 ms = 440 ms.
	require.True(t, e.keyframeInFlight(t0.Add(400*time.Millisecond)))
	require.False(t, e.keyframeInFlight(t0.Add(500*time.Millisecond)))

	e.rttMs.Store(5000)
	// The round trip counts for at most 1 s: 100 ms + 2 s + 300 ms.
	require.True(t, e.keyframeInFlight(t0.Add(2300*time.Millisecond)))
	require.False(t, e.keyframeInFlight(t0.Add(2500*time.Millisecond)))
}
