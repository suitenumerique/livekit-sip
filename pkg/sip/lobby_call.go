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

package sip

import (
	"context"
	"errors"
	"time"

	"github.com/livekit/protocol/livekit"
	"github.com/livekit/psrpc"
	"github.com/livekit/sipgo/sip"

	meetapi "github.com/livekit/sip/pkg/meet"
	"github.com/livekit/sip/pkg/sip/lobby"
	"github.com/livekit/sip/pkg/sip/pipeline"
	"github.com/livekit/sip/pkg/stats"
)

const (
	lobbyUnavailableAfter = 20 * time.Second
	lobbyDeniedHold       = 5 * time.Second

	attrMeetLobby = "meet.lobby"
	attrMeetColor = "color"
)

func (c *inboundCall) meetJoin(ctx context.Context, pin string) (lobbyRequired bool, _ error) {
	m := c.s.meet
	if m == nil || pin == "" {
		return false, nil
	}
	enabled := c.s.conf.Meet.LobbyEnabled
	start := time.Now()
	res, err := m.Join(ctx, pin)
	switch {
	case err == nil:
		c.log().Infow("meet join succeeded", "pinLength", len(pin), "lobby", res.Lobby, "duration", time.Since(start))
		return enabled && res.Lobby == meetapi.LobbyRequired, nil
	case !enabled || errors.Is(err, meetapi.ErrNotFound):
		c.log().Warnw("meet join failed, continuing to dispatch", err, "pinLength", len(pin), "duration", time.Since(start))
		return false, nil
	}
	c.log().Warnw("meet join failed, lobby cannot be checked", err, "pinLength", len(pin), "duration", time.Since(start))
	return false, err
}

type lobbyUI struct {
	c      *inboundCall
	medias *MediaOrchestrator
	scr    promptScreens
}

func (u lobbyUI) Show(v lobby.View) {
	u.medias.ShowScreen(u.scr.lobby(v))
}

func (u lobbyUI) Play(ctx context.Context, p lobby.Prompt) {
	err := u.medias.PlayAudio(ctx, u.c.s.res.lobbyFd(p))
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled) || errors.Is(err, pipeline.ErrPipelineClosed):
		u.c.log().Infow("Cannot play audio", "error", err)
	default:
		u.c.log().Errorw("Cannot play audio", err)
	}
}

func (c *inboundCall) participantFromSIP(ctx context.Context, req *sip.Request, p *ParticipantConfig) {
	id, name := p.Identity, p.Name
	sipParticipant(req, string(c.cc.ID()), p)
	if p.Identity != id {
		c.state.Update(ctx, func(info *livekit.SIPCallInfo) {
			info.ParticipantIdentity = p.Identity
		})
	}
	if p.Identity != id || p.Name != name {
		c.log().Infow("SIP participant", "participant", p.Identity, "participantName", p.Name)
	}
}

func lobbyUsername(p *ParticipantConfig) string {
	if p.Name != "" {
		return p.Name
	}
	return p.Identity
}

func (c *inboundCall) lobbyWait(ctx context.Context, req *sip.Request, scr promptScreens, pin string, disp *CallDispatch) (bool, error) {
	ctx, span := Tracer.Start(ctx, "sip.inbound.lobbyWait")
	defer span.End()

	c.mmu.Lock()
	medias := c.medias
	c.mmu.Unlock()
	if medias == nil {
		c.closeWithHangup(ctx)
		return false, nil
	}

	keys := make(chan byte, cap(c.dtmf))
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case ev, ok := <-c.dtmf:
				if !ok {
					return
				}
				select {
				case keys <- ev.Digit:
				default:
				}
			}
		}
	}()

	p := &disp.Room.Participant
	c.participantFromSIP(ctx, req, p)
	from := c.cc.From()
	caller := lobby.Caller{
		Pin:      pin,
		Username: lobbyUsername(p),
		SIPURI:   from.String(),
	}
	conf := lobby.Config{
		PollInterval:     c.s.conf.Meet.LobbyPollInterval,
		Timeout:          c.s.conf.Meet.LobbyTimeout,
		RetryWindow:      c.s.conf.Meet.LobbyRetryWindow,
		UnavailableAfter: lobbyUnavailableAfter,
		DeniedHold:       lobbyDeniedHold,
		CancelTimeout:    c.s.conf.Meet.Timeout,
	}
	events := lobby.Events{
		Keys:        keys,
		Cancelled:   c.cc.Cancelled(),
		MediaClosed: medias.Closed(),
	}
	c.log().Infow("Waiting in the meet lobby", "username", caller.Username)

	res := lobby.Run(ctx, conf, c.s.meet, lobbyUI{c: c, medias: medias, scr: scr}, events, caller, c.log())
	switch res.Outcome {
	case lobby.Accepted:
		if p.Attributes == nil {
			p.Attributes = make(map[string]string)
		}
		p.Attributes[attrMeetLobby] = "accepted"
		if res.Color != "" {
			p.Attributes[attrMeetColor] = res.Color
		}
		return true, nil
	case lobby.Denied:
		c.close(ctx, callDropped, stats.ClientError("lobby-denied"))
		return false, psrpc.NewErrorf(psrpc.PermissionDenied, "entry denied by the organiser")
	case lobby.NoAnswer:
		c.close(ctx, callDropped, stats.ClientError("lobby-timeout"))
		return false, psrpc.NewErrorf(psrpc.DeadlineExceeded, "nobody answered the entry request")
	case lobby.Cancelled:
		c.closeWithCancelled(ctx)
		return false, nil
	case lobby.HungUp:
		c.closeWithHangup(ctx)
		return false, nil
	case lobby.MediaClosed:
		c.close(ctx, callDropped, stats.ServerError("media-closed"))
		return false, psrpc.NewErrorf(psrpc.Canceled, "media closed while waiting in the lobby")
	}
	c.close(ctx, callDropped, stats.ServerError("lobby-unavailable"))
	return false, psrpc.NewErrorf(psrpc.Unavailable, "meet lobby unavailable")
}
