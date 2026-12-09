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

package lobby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/livekit/protocol/logger"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/config"
	"github.com/livekit/sip/pkg/meet"
)

type roomkit struct {
	t           *testing.T
	mu          sync.Mutex
	entries     map[string]bool
	sent        []string
	usernames   []string
	cancels     []string
	absentUntil int
	acceptAt    int
}

func (r *roomkit) serve(w http.ResponseWriter, req *http.Request) {
	var in struct {
		PinCode       string  `json:"pin_code"`
		ParticipantID *string `json:"participant_id"`
		Username      string  `json:"username"`
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
		r.t.Error(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch req.URL.Path {
	case "/api/v1.0/roomkit/request-entry/":
		id := ""
		if in.ParticipantID != nil {
			id = *in.ParticipantID
		}
		r.sent = append(r.sent, id)
		r.usernames = append(r.usernames, in.Username)
		if !r.entries[id] {
			id = fmt.Sprintf("%08d-0000-4000-8000-000000000000:sig", len(r.entries)+1)
			r.entries[id] = true
		}
		polls := len(r.sent)
		out := map[string]any{"participant_id": id, "status": meet.EntryWaiting, "admins_present": polls > r.absentUntil}
		if r.acceptAt > 0 && polls >= r.acceptAt {
			out["status"] = meet.EntryAccepted
			out["color"] = "hsl(212, 61%, 44%)"
		}
		_ = json.NewEncoder(w).Encode(out)
	case "/api/v1.0/roomkit/cancel-entry/":
		r.cancels = append(r.cancels, *in.ParticipantID)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (r *roomkit) polls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

func newRoomkit(t *testing.T, absentUntil, acceptAt int) (*roomkit, *meet.Client) {
	r := &roomkit{t: t, entries: map[string]bool{}, absentUntil: absentUntil, acceptAt: acceptAt}
	srv := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(srv.Close)
	return r, meet.NewClient(config.MeetConfig{JoinURL: srv.URL + "/api/v1.0/roomkit/join/", Timeout: time.Second})
}

func TestRunAgainstARoomkitServer(t *testing.T) {
	r, client := newRoomkit(t, 2, 6)
	ui := newFakeUI()
	res := Run(context.Background(), testConf, client, ui, Events{}, testCaller, logger.GetLogger())

	require.Equal(t, Result{Outcome: Accepted, Color: "hsl(212, 61%, 44%)"}, res)
	require.Equal(t, []View{ViewWaiting, ViewNoAdmin, ViewWaiting, ViewAccepted}, ui.views)
	require.Len(t, r.entries, 1)
	id := "00000001-0000-4000-8000-000000000000:sig"
	require.Equal(t, []string{"", id, id, id, id, id}, r.sent)
	for _, name := range r.usernames {
		require.Equal(t, testCaller.Username, name)
	}
	require.Empty(t, r.cancels)
}

func TestHangupCancelsOnARoomkitServer(t *testing.T) {
	r, client := newRoomkit(t, 0, 0)
	ctx, hangup := context.WithCancel(context.Background())
	go func() {
		for r.polls() < 3 {
			time.Sleep(time.Millisecond)
		}
		hangup()
	}()
	res := Run(ctx, testConf, client, newFakeUI(), Events{}, testCaller, logger.GetLogger())

	require.Equal(t, HungUp, res.Outcome)
	require.Len(t, r.entries, 1)
	require.Equal(t, []string{"00000001-0000-4000-8000-000000000000:sig"}, r.cancels)
}
