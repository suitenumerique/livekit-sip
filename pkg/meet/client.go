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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/livekit/sip/pkg/config"
)

const (
	LobbyBypass   = "bypass"
	LobbyRequired = "required"
)

const (
	EntryWaiting  = "waiting"
	EntryAccepted = "accepted"
	EntryDenied   = "denied"
)

const bodyLimit = 16 << 10

var ErrNotFound = errors.New("no room found for this pin code")

type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("meet responded %d: %s", e.Code, e.Body)
}

func (e *StatusError) Is(target error) bool {
	return target == ErrNotFound && e.Code == http.StatusNotFound
}

type Client struct {
	joinURL         string
	requestEntryURL string
	cancelEntryURL  string
	token           string
	timeout         time.Duration
	http            *http.Client
}

func NewClient(conf config.MeetConfig) *Client {
	if conf.JoinURL == "" {
		return nil
	}
	c := &Client{
		joinURL:         conf.JoinURL,
		requestEntryURL: conf.RequestEntryURL,
		cancelEntryURL:  conf.CancelEntryURL,
		token:           conf.AuthToken,
		timeout:         conf.Timeout,
		http:            &http.Client{Timeout: conf.Timeout},
	}
	if c.requestEntryURL == "" {
		c.requestEntryURL = siblingURL(conf.JoinURL, "request-entry")
	}
	if c.cancelEntryURL == "" {
		c.cancelEntryURL = siblingURL(conf.JoinURL, "cancel-entry")
	}
	return c
}

func siblingURL(rawURL, name string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	trailing := strings.HasSuffix(u.Path, "/")
	p := strings.TrimSuffix(u.Path, "/")
	p = p[:strings.LastIndex(p, "/")+1] + name
	if trailing {
		p += "/"
	}
	u.Path = p
	return u.String()
}

type JoinResult struct {
	Lobby string
}

func (c *Client) Join(ctx context.Context, pin string) (JoinResult, error) {
	in := struct {
		PinCode string `json:"pin_code"`
	}{PinCode: pin}
	var out struct {
		Lobby string `json:"lobby"`
	}
	err := c.post(ctx, c.joinURL, in, &out)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest {
		err = fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if err != nil {
		return JoinResult{}, err
	}
	if out.Lobby == "" {
		out.Lobby = LobbyBypass
	}
	return JoinResult{Lobby: out.Lobby}, nil
}

type EntryRequest struct {
	PinCode       string `json:"pin_code"`
	ParticipantID string `json:"participant_id,omitempty"`
	Username      string `json:"username"`
	SIPURI        string `json:"sip_uri,omitempty"`
}

type EntryStatus struct {
	Status        string
	ParticipantID string
	AdminsPresent *bool
	Color         string
}

func (c *Client) RequestEntry(ctx context.Context, req EntryRequest) (EntryStatus, error) {
	var out struct {
		Status        string `json:"status"`
		ParticipantID string `json:"participant_id"`
		ID            string `json:"id"`
		AdminsPresent *bool  `json:"admins_present"`
		Color         string `json:"color"`
	}
	if err := c.post(ctx, c.requestEntryURL, req, &out); err != nil {
		return EntryStatus{}, err
	}
	st := EntryStatus{
		Status:        out.Status,
		ParticipantID: out.ParticipantID,
		AdminsPresent: out.AdminsPresent,
		Color:         out.Color,
	}
	if st.ParticipantID == "" {
		st.ParticipantID = out.ID
	}
	return st, nil
}

func (c *Client) CancelEntry(ctx context.Context, pin, participantID string) error {
	in := struct {
		PinCode       string `json:"pin_code"`
		ParticipantID string `json:"participant_id"`
	}{PinCode: pin, ParticipantID: participantID}
	return c.post(ctx, c.cancelEntryURL, in, nil)
}

func (c *Client) post(ctx context.Context, endpoint string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, bodyLimit))
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}
