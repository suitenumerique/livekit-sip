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
	"testing"

	"github.com/go-gst/go-gst/gst"
)

func TestGstLogLevel(t *testing.T) {
	if got := gstLogLevel("rtpsession", "generated empty RTCP messages for all the sources", gst.LevelError); got != gst.LevelWarning {
		t.Fatalf("empty RTCP generation logged at %v, want warning", got)
	}
	if got := gstLogLevel("rtpsession", "some other failure", gst.LevelError); got != gst.LevelError {
		t.Fatalf("other rtpsession error logged at %v, want error", got)
	}
	if got := gstLogLevel("rtpbin", "generated empty RTCP messages for all the sources", gst.LevelError); got != gst.LevelError {
		t.Fatalf("same message from another category logged at %v, want error", got)
	}
}
