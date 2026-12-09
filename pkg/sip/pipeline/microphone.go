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
	"fmt"

	"github.com/go-gst/go-gst/gst"

	"github.com/livekit/sip/pkg/sip/meeting"
)

func (p *Pipeline) Microphone() <-chan meeting.MicState {
	return p.micCh
}

func (p *Pipeline) microphoneChanged(st meeting.MicState) {
	select {
	case p.micCh <- st:
	default:
		CAT.Log(gst.LevelWarning, fmt.Sprintf("Microphone state channel full, dropping state\nmuted=%t\nremote=%t\nallowed=%t", st.Muted, st.Remote, st.Allowed))
	}
}

func (p *Pipeline) ToggleMicrophone() (meeting.MicToggle, error) {
	if p == nil || p.Closed() {
		return meeting.MicUnavailable, ErrPipelineClosed
	}
	wio := p.WebrtcIo
	if wio == nil || wio.LivekitBin == nil {
		return meeting.MicUnavailable, ErrPipelineClosed
	}
	res, err := wio.LivekitBin.Emit("toggle-microphone")
	if err != nil {
		return meeting.MicUnavailable, fmt.Errorf("failed to emit toggle-microphone: %w", err)
	}
	t, ok := res.(int)
	if !ok {
		return meeting.MicUnavailable, fmt.Errorf("toggle-microphone returned %T", res)
	}
	return meeting.MicToggle(t), nil
}
