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
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/livekit/protocol/logger"

	"github.com/livekit/sip/pkg/meet"
)

type View int

const (
	ViewWaiting View = iota
	ViewNoAdmin
	ViewAccepted
	ViewDenied
	ViewNoAnswer
)

type Prompt int

const (
	PromptWaiting Prompt = iota
	PromptNoAdmin
	PromptAccepted
	PromptDenied
	PromptNoAnswer
)

type UI interface {
	Show(v View)
	Play(ctx context.Context, p Prompt)
}

type Backend interface {
	RequestEntry(ctx context.Context, req meet.EntryRequest) (meet.EntryStatus, error)
	CancelEntry(ctx context.Context, pin, participantID string) error
}

type Events struct {
	Keys        <-chan byte
	Cancelled   <-chan struct{}
	MediaClosed <-chan struct{}
}

type Config struct {
	PollInterval     time.Duration
	Timeout          time.Duration
	RetryWindow      time.Duration
	UnavailableAfter time.Duration
	DeniedHold       time.Duration
	CancelTimeout    time.Duration
}

type Caller struct {
	Pin      string
	Username string
	SIPURI   string
}

type Outcome int

const (
	Accepted Outcome = iota
	Denied
	NoAnswer
	Unavailable
	HungUp
	Cancelled
	MediaClosed
)

func (o Outcome) String() string {
	switch o {
	case Accepted:
		return "accepted"
	case Denied:
		return "denied"
	case NoAnswer:
		return "no-answer"
	case Unavailable:
		return "unavailable"
	case HungUp:
		return "hung-up"
	case Cancelled:
		return "cancelled"
	case MediaClosed:
		return "media-closed"
	}
	return fmt.Sprintf("outcome(%d)", int(o))
}

type Result struct {
	Outcome Outcome
	Color   string
}

type session struct {
	conf    Config
	backend Backend
	ui      UI
	ev      Events
	caller  Caller
	log     logger.Logger

	queue         chan Prompt
	playing       sync.WaitGroup
	over          atomic.Bool
	noAdminPlayed bool
}

func Run(ctx context.Context, conf Config, backend Backend, ui UI, ev Events, caller Caller, log logger.Logger) Result {
	s := &session{conf: conf, backend: backend, ui: ui, ev: ev, caller: caller, log: log, queue: make(chan Prompt, 8)}
	go s.announce(ctx)
	defer s.stop()
	for {
		res, again := s.attempt(ctx)
		if !again {
			s.log.Infow("lobby ended", "outcome", res.Outcome.String())
			return res
		}
		s.log.Infow("lobby entry requested again")
	}
}

func (s *session) attempt(ctx context.Context) (Result, bool) {
	out, id, color := s.wait(ctx)
	switch out {
	case Accepted:
		s.ui.Show(ViewAccepted)
		s.playSync(ctx, PromptAccepted)
		return Result{Outcome: Accepted, Color: color}, false
	case Denied:
		s.ui.Show(ViewDenied)
		hold := time.NewTimer(s.conf.DeniedHold)
		defer hold.Stop()
		s.playSync(ctx, PromptDenied)
		select {
		case <-hold.C:
		case <-ctx.Done():
		}
		return Result{Outcome: Denied}, false
	case NoAnswer:
		s.cancel(ctx, id)
		return s.offerRetry(ctx)
	default:
		s.cancel(ctx, id)
		return Result{Outcome: out}, false
	}
}

func (s *session) wait(ctx context.Context) (out Outcome, id, color string) {
	view := ViewWaiting
	s.ui.Show(view)
	s.playAsync(PromptWaiting)

	deadline := time.NewTimer(s.conf.Timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(s.conf.PollInterval)
	defer ticker.Stop()

	var failingSince time.Time
	for {
		st, err := s.backend.RequestEntry(ctx, meet.EntryRequest{
			PinCode:       s.caller.Pin,
			ParticipantID: id,
			Username:      s.caller.Username,
			SIPURI:        s.caller.SIPURI,
		})
		if err == nil && st.ParticipantID != "" && st.ParticipantID != id {
			id = st.ParticipantID
			s.log.Infow("lobby entry registered", "participantID", logID(id), "username", s.caller.Username)
		}
		switch {
		case ctx.Err() != nil:
			return HungUp, id, ""
		case errors.Is(err, meet.ErrNotFound):
			s.log.Warnw("lobby entry request rejected", err, "participantID", logID(id))
			return Unavailable, id, ""
		case err != nil:
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			s.log.Warnw("lobby entry request failed", err, "participantID", logID(id), "failingFor", time.Since(failingSince))
			if time.Since(failingSince) >= s.conf.UnavailableAfter {
				return Unavailable, id, ""
			}
		default:
			failingSince = time.Time{}
			switch st.Status {
			case meet.EntryAccepted:
				return Accepted, id, st.Color
			case meet.EntryDenied:
				return Denied, id, ""
			}
			if id == "" {
				s.log.Warnw("lobby entry request returned no participant id", nil, "status", st.Status)
				return Unavailable, id, ""
			}
			if want := viewFor(st); want != view {
				view = want
				s.ui.Show(view)
				if view == ViewNoAdmin && !s.noAdminPlayed {
					s.noAdminPlayed = true
					s.playAsync(PromptNoAdmin)
				}
			}
		}

		for polled := false; !polled; {
			select {
			case <-ticker.C:
				polled = true
			case <-s.ev.Keys:
			case <-deadline.C:
				return NoAnswer, id, ""
			case <-ctx.Done():
				return HungUp, id, ""
			case <-s.ev.Cancelled:
				return Cancelled, id, ""
			case <-s.ev.MediaClosed:
				return MediaClosed, id, ""
			}
		}
	}
}

func viewFor(st meet.EntryStatus) View {
	if st.AdminsPresent != nil && !*st.AdminsPresent {
		return ViewNoAdmin
	}
	return ViewWaiting
}

func (s *session) offerRetry(ctx context.Context) (Result, bool) {
	s.ui.Show(ViewNoAnswer)
	s.playAsync(PromptNoAnswer)
	window := time.NewTimer(s.conf.RetryWindow)
	defer window.Stop()
	for {
		select {
		case key := <-s.ev.Keys:
			if key == '1' {
				return Result{}, true
			}
		case <-window.C:
			return Result{Outcome: NoAnswer}, false
		case <-ctx.Done():
			return Result{Outcome: HungUp}, false
		case <-s.ev.Cancelled:
			return Result{Outcome: Cancelled}, false
		case <-s.ev.MediaClosed:
			return Result{Outcome: MediaClosed}, false
		}
	}
}

func (s *session) cancel(ctx context.Context, id string) {
	if id == "" {
		return
	}
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), s.conf.CancelTimeout)
	defer stop()
	if err := s.backend.CancelEntry(ctx, s.caller.Pin, id); err != nil {
		s.log.Infow("lobby entry cancel failed", "participantID", logID(id), "error", err)
	}
}

func (s *session) announce(ctx context.Context) {
	for p := range s.queue {
		if !s.over.Load() {
			s.ui.Play(ctx, p)
		}
		s.playing.Done()
	}
}

func (s *session) stop() {
	s.over.Store(true)
	close(s.queue)
}

func (s *session) playAsync(p Prompt) {
	s.playing.Add(1)
	select {
	case s.queue <- p:
	default:
		s.playing.Done()
	}
}

func (s *session) playSync(ctx context.Context, p Prompt) {
	s.over.Store(true)
	s.playing.Wait()
	s.ui.Play(ctx, p)
}

func logID(id string) string {
	v, _, _ := strings.Cut(id, ":")
	return v
}
