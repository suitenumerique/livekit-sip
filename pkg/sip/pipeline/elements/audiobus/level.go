// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// 	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package audiobus

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/go-gst/go-gst/gst"
)

const (
	LevelFromDevice = "level-from-device"
	LevelToDevice   = "level-to-device"
)

var levelSeq atomic.Uint64

func NewLevel(prefix string) (*gst.Element, error) {
	return gst.NewElementWithProperties("level", map[string]interface{}{
		"name":     fmt.Sprintf("%s-%d", prefix, levelSeq.Add(1)),
		"interval": uint64(time.Second),
	})
}
