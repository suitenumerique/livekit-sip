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

package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMaxAudioParticipantsDefault(t *testing.T) {
	for _, tc := range []struct{ in, want int }{
		{in: 0, want: DefaultMaxAudioParticipants},
		{in: 3, want: 3},
		{in: -1, want: -1},
	} {
		conf := &Config{MaxAudioParticipants: tc.in}
		require.NoError(t, conf.Init())
		require.Equal(t, tc.want, conf.MaxAudioParticipants)
	}
}

func TestMeetTimeoutDefault(t *testing.T) {
	for _, tc := range []struct{ in, want time.Duration }{
		{in: 0, want: DefaultMeetTimeout},
		{in: -time.Second, want: DefaultMeetTimeout},
		{in: 2 * time.Second, want: 2 * time.Second},
	} {
		conf := &Config{Meet: MeetConfig{Timeout: tc.in}}
		require.NoError(t, conf.Init())
		require.Equal(t, tc.want, conf.Meet.Timeout)
	}
}
