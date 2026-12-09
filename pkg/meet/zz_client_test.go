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

package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/config"
)

const testPin = "1234567890"

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewClient(config.MeetConfig{
		JoinURL:   srv.URL + "/api/v1.0/roomkit/join/",
		AuthToken: "secret",
		Timeout:   time.Second,
	})
}

func TestNewClientDisabled(t *testing.T) {
	require.Nil(t, NewClient(config.MeetConfig{}))
}

func TestSiblingURL(t *testing.T) {
	require.Equal(t, "https://meet.example/api/v1.0/roomkit/request-entry/",
		siblingURL("https://meet.example/api/v1.0/roomkit/join/", "request-entry"))
	require.Equal(t, "https://meet.example/api/v1.0/roomkit/cancel-entry",
		siblingURL("https://meet.example/api/v1.0/roomkit/join", "cancel-entry"))
	require.Equal(t, "http://localhost:8071/x/request-entry/?a=1",
		siblingURL("http://localhost:8071/x/join/?a=1", "request-entry"))
}

func TestExplicitURLsAreKept(t *testing.T) {
	c := NewClient(config.MeetConfig{
		JoinURL:         "https://a.example/join/",
		RequestEntryURL: "https://b.example/ask/",
		CancelEntryURL:  "https://c.example/drop/",
	})
	require.Equal(t, "https://b.example/ask/", c.requestEntryURL)
	require.Equal(t, "https://c.example/drop/", c.cancelEntryURL)
}

func TestJoin(t *testing.T) {
	var got map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, "/api/v1.0/roomkit/join/", req.URL.Path)
		require.Equal(t, "application/json", req.Header.Get("Content-Type"))
		require.Equal(t, "Bearer secret", req.Header.Get("Authorization"))
		require.NoError(t, json.NewDecoder(req.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"status":"success","lobby":"required"}`))
	})
	res, err := c.Join(context.Background(), testPin)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"pin_code": testPin}, got)
	require.Equal(t, LobbyRequired, res.Lobby)
}

func TestJoinWithoutLobbyFieldIsBypass(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success"}`))
	})
	res, err := c.Join(context.Background(), testPin)
	require.NoError(t, err)
	require.Equal(t, LobbyBypass, res.Lobby)

	c = newTestClient(t, func(w http.ResponseWriter, req *http.Request) {})
	res, err = c.Join(context.Background(), testPin)
	require.NoError(t, err)
	require.Equal(t, LobbyBypass, res.Lobby)
}

func TestJoinUnknownPin(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusBadRequest} {
		c := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"detail":"No room found for this PIN code."}`))
		})
		_, err := c.Join(context.Background(), "12")
		require.ErrorIs(t, err, ErrNotFound)
		var se *StatusError
		require.ErrorAs(t, err, &se)
		require.Equal(t, code, se.Code)
		require.Contains(t, err.Error(), "No room found")
	}
}

func TestJoinFailures(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"detail":"Could not create dispatch rule."}`))
	})
	_, err := c.Join(context.Background(), testPin)
	var se *StatusError
	require.ErrorAs(t, err, &se)
	require.Equal(t, http.StatusInternalServerError, se.Code)
	require.Contains(t, se.Body, "dispatch rule")
	require.NotErrorIs(t, err, ErrNotFound)

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		time.Sleep(500 * time.Millisecond)
	}))
	defer slow.Close()
	c = NewClient(config.MeetConfig{JoinURL: slow.URL, Timeout: 50 * time.Millisecond})
	start := time.Now()
	_, err = c.Join(context.Background(), testPin)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNotFound)
	require.Less(t, time.Since(start), 400*time.Millisecond)
}

type fakeRoomkit struct {
	t        *testing.T
	mu       sync.Mutex
	minted   []string
	requests []map[string]any
	cancels  []map[string]any
	accept   int
}

func (f *fakeRoomkit) handler(w http.ResponseWriter, req *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		f.t.Error(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch req.URL.Path {
	case "/api/v1.0/roomkit/request-entry/":
		f.requests = append(f.requests, body)
		id, ok := body["participant_id"].(string)
		if !ok {
			id = fmt.Sprintf("p%d:signature", len(f.minted)+1)
			f.minted = append(f.minted, id)
		}
		status := EntryWaiting
		if len(f.requests) >= f.accept {
			status = EntryAccepted
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": status, "participant_id": id, "admins_present": true, "color": "hsl(212, 61%, 44%)",
		})
	case "/api/v1.0/roomkit/cancel-entry/":
		f.cancels = append(f.cancels, body)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestRequestEntryKeepsTheParticipantIDOfMeet(t *testing.T) {
	f := &fakeRoomkit{t: t, accept: 3}
	c := newTestClient(t, f.handler)
	req := EntryRequest{PinCode: testPin, Username: "Room 1", SIPURI: "sip:room1@example.com"}

	st, err := c.RequestEntry(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, EntryWaiting, st.Status)
	require.Equal(t, "p1:signature", st.ParticipantID)
	require.NotNil(t, st.AdminsPresent)
	require.True(t, *st.AdminsPresent)

	req.ParticipantID = st.ParticipantID
	st, err = c.RequestEntry(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, EntryWaiting, st.Status)
	st, err = c.RequestEntry(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, EntryAccepted, st.Status)
	require.Equal(t, "p1:signature", st.ParticipantID)
	require.Equal(t, "hsl(212, 61%, 44%)", st.Color)
	require.NoError(t, c.CancelEntry(context.Background(), testPin, st.ParticipantID))

	require.Equal(t, []string{"p1:signature"}, f.minted)
	require.Len(t, f.requests, 3)
	require.Equal(t, map[string]any{"pin_code": testPin, "username": "Room 1", "sip_uri": "sip:room1@example.com"}, f.requests[0])
	for _, r := range f.requests[1:] {
		require.Equal(t, "p1:signature", r["participant_id"])
		require.Equal(t, "Room 1", r["username"])
	}
	require.Equal(t, []map[string]any{{"pin_code": testPin, "participant_id": "p1:signature"}}, f.cancels)
}

func TestRequestEntryReadsTheWebIDField(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(`{"status":"waiting","id":"p7:signature","username":"Room 1","color":"hsl(1, 2%, 3%)"}`))
	})
	st, err := c.RequestEntry(context.Background(), EntryRequest{PinCode: testPin, Username: "Room 1"})
	require.NoError(t, err)
	require.Equal(t, "p7:signature", st.ParticipantID)
	require.Nil(t, st.AdminsPresent)

	c = newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(`{"status":"denied","participant_id":"p8","id":"p9"}`))
	})
	st, err = c.RequestEntry(context.Background(), EntryRequest{PinCode: testPin, Username: "Room 1"})
	require.NoError(t, err)
	require.Equal(t, EntryDenied, st.Status)
	require.Equal(t, "p8", st.ParticipantID)
}

func TestRequestEntryFailures(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	_, err := c.RequestEntry(context.Background(), EntryRequest{PinCode: testPin, Username: "Room 1"})
	require.ErrorIs(t, err, ErrNotFound)

	c = newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"participant_id":["Invalid participant credential."]}`))
	})
	_, err = c.RequestEntry(context.Background(), EntryRequest{PinCode: testPin, ParticipantID: "x", Username: "Room 1"})
	require.NotErrorIs(t, err, ErrNotFound)
	var se *StatusError
	require.ErrorAs(t, err, &se)
	require.Equal(t, http.StatusBadRequest, se.Code)
}

func TestCancelEntry(t *testing.T) {
	var got map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, "/api/v1.0/roomkit/cancel-entry/", req.URL.Path)
		require.Equal(t, "Bearer secret", req.Header.Get("Authorization"))
		require.NoError(t, json.NewDecoder(req.Body).Decode(&got))
		w.WriteHeader(http.StatusNoContent)
	})
	require.NoError(t, c.CancelEntry(context.Background(), testPin, "p1:signature"))
	require.Equal(t, map[string]any{"pin_code": testPin, "participant_id": "p1:signature"}, got)
}
