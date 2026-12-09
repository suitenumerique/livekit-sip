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

package livekitcompositor

import (
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCameraLabelBottom_LabelsStayAboveTheBottomBand(t *testing.T) {
	const tileInset = 8.0
	for _, size := range [][2]int{{1920, 1080}, {1280, 720}, {1024, 576}, {640, 360}, {352, 198}} {
		w, h := size[0], size[1]
		scale := math.Min(float64(w)/screenRefW, float64(h)/screenRefH)
		bandTop := float64(h) - (screenFooterBottom+cameraLabelClearance)*scale
		for n := 1; n <= 6; n++ {
			for idx := 0; idx < n; idx++ {
				_, th, _, y := cameraComputeSize(w, h, idx, n)
				bottom := cameraLabelBottom(float64(y+th)-tileInset, w, h)
				msg := fmt.Sprintf("%dx%d tiles=%d idx=%d", w, h, n, idx)
				require.LessOrEqual(t, bottom, bandTop, msg)
				require.LessOrEqual(t, bottom, float64(h)*0.9, msg)
				require.GreaterOrEqual(t, bottom-muteIconBoxSize, float64(y)+tileInset, msg)
			}
		}
	}
}

func TestCameraLabelBottom_OnlyLabelsNearTheBottomEdgeMove(t *testing.T) {
	const tileInset = 8.0
	labelBottom := func(idx, n int) (natural, placed float64) {
		_, th, _, y := cameraComputeSize(1280, 720, idx, n)
		natural = float64(y+th) - tileInset
		return natural, cameraLabelBottom(natural, 1280, 720)
	}
	limit := 720 - (screenFooterBottom+cameraLabelClearance)*720/screenRefH

	_, placed := labelBottom(0, 1)
	require.InDelta(t, limit, placed, 1e-9)

	natural, placed := labelBottom(0, 4)
	require.Equal(t, natural, placed)
	for idx := 2; idx < 4; idx++ {
		_, placed = labelBottom(idx, 4)
		require.InDelta(t, limit, placed, 1e-9)
	}
	for idx := 0; idx < 2; idx++ {
		natural, placed = labelBottom(idx, 2)
		require.Equal(t, natural, placed)
	}
	for idx := 0; idx < 6; idx++ {
		natural, placed = labelBottom(idx, 6)
		require.Equal(t, natural, placed)
	}

	require.InDelta(t, limit, cameraLabelBottom(720-12, 1280, 720), 1e-9)
}
