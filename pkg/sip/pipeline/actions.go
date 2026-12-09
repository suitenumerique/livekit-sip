package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/transcode/keyframe"
	"golang.org/x/sys/unix"
)

var ErrPipelineClosed = errors.New("pipeline closed")

var roomJoinTimeout = 30 * time.Second

// sipBin returns the SIP bin of a pipeline that has not started closing.
func (p *Pipeline) sipBin() (*gst.Element, error) {
	if p == nil || p.Closed() {
		return nil, ErrPipelineClosed
	}
	sio := p.SipIo
	if sio == nil {
		return nil, ErrPipelineClosed
	}
	sipBin := sio.SipBin
	if sipBin == nil {
		return nil, ErrPipelineClosed
	}
	return sipBin, nil
}

func (p *Pipeline) EmitOfferSDP(offer string) (string, error) {
	sipBin, err := p.sipBin()
	if err != nil {
		return "", err
	}
	res, err := sipBin.Emit("offer-sdp", offer)
	if err != nil {
		return "", fmt.Errorf("failed to emit offer-sdp: %w", err)
	}
	answer, ok := res.(string)
	if !ok {
		return "", fmt.Errorf("offer-sdp did not return a string")
	}
	return answer, nil
}

func (p *Pipeline) EmitAnswerSDP(answer string) error {
	sipBin, err := p.sipBin()
	if err != nil {
		return err
	}
	if _, err := sipBin.Emit("answer-sdp", answer); err != nil {
		return fmt.Errorf("failed to emit answer-sdp: %w", err)
	}
	return nil
}

func (p *Pipeline) EmitAckSDP(sdp string) error {
	sipBin, err := p.sipBin()
	if err != nil {
		return err
	}
	if _, err := sipBin.Emit("ack-sdp", sdp); err != nil {
		return fmt.Errorf("failed to emit ack-sdp: %w", err)
	}
	return nil
}

// EmitOfferAborted releases the negotiation state held by an outgoing offer
// whose re-INVITE failed.
func (p *Pipeline) EmitOfferAborted() error {
	sipBin, err := p.sipBin()
	if err != nil {
		return err
	}
	if _, err := sipBin.Emit("abort-offer"); err != nil {
		return fmt.Errorf("failed to emit abort-offer: %w", err)
	}
	return nil
}

func (p *Pipeline) ForceKeyframeToDevice() (int, error) {
	sipBin, err := p.sipBin()
	if err != nil {
		return 0, err
	}
	requested := 0
	for _, kind := range []livekit.TrackSource{livekit.TrackSource_CAMERA, livekit.TrackSource_SCREEN_SHARE} {
		pad := sipBin.GetStaticPad(fmt.Sprintf("send_rtp_sink_%d", int(kind)))
		if pad == nil {
			continue
		}
		if keyframe.PushForceKeyUnit(pad) {
			requested++
		}
	}
	return requested, nil
}

func (p *Pipeline) EmitCreateOfferSDP() (string, error) {
	sipBin, err := p.sipBin()
	if err != nil {
		return "", err
	}
	res, err := sipBin.Emit("create-offer-sdp")
	if err != nil {
		return "", fmt.Errorf("failed to emit create-offer-sdp: %w", err)
	}
	offer, ok := res.(string)
	if !ok {
		return "", fmt.Errorf("create-offer-sdp did not return a string")
	}
	return offer, nil
}

func (p *Pipeline) SendOfferCh() <-chan string {
	return p.SipIo.sendOfferCh
}

func (p *Pipeline) ConnectRoom(wsUrl, token string, attributes map[string]string) error {
	pipeline := p.pipeline
	wio := p.WebrtcIo
	if pipeline == nil || p.Closed() || wio == nil {
		return ErrPipelineClosed
	}
	lkBin := wio.LivekitBin
	if lkBin == nil {
		return ErrPipelineClosed
	}

	attr := gst.NewStructure("participant-attributes")

	for k, v := range attributes {
		if err := attr.SetValue(k, v); err != nil {
			pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("failed to set participant attribute\nkey=%s\nvalue=%s\nerr=%v", k, v, err))
		}
	}

	if err := lkBin.SetProperty("participant-attributes", attr); err != nil {
		return fmt.Errorf("failed to set participant attributes: %w", err)
	}

	pipeline.Log(CAT, gst.LevelInfo, fmt.Sprintf("Setting room options\nwsUrl=%s", wsUrl))
	if err := lkBin.SetProperty("ws-url", wsUrl); err != nil {
		return fmt.Errorf("failed to set ws-url property: %w", err)
	}
	if err := lkBin.SetProperty("token", token); err != nil {
		return fmt.Errorf("failed to set token property: %w", err)
	}

	success := make(chan bool, 1)
	go func() {
		select {
		case <-wio.Connected():
			success <- true
		case <-wio.Closed():
			success <- false
		case <-p.ctx.Done():
			success <- false
		}
	}()

	if _, err := lkBin.Emit("connect"); err != nil {
		return fmt.Errorf("failed to emit connect signal: %v", err)
	}

	timer := time.NewTimer(roomJoinTimeout)
	defer timer.Stop()
	select {
	case ok := <-success:
		if !ok {
			return fmt.Errorf("failed to join room")
		}
	case <-timer.C:
		return fmt.Errorf("timed out joining room after %s", roomJoinTimeout)
	}

	if err := lkBin.SetProperty("participant-attributes", attr); err != nil {
		return fmt.Errorf("failed to set participant attributes: %w", err)
	}

	pipeline.Log(CAT, gst.LevelInfo, fmt.Sprintf("Joined room successfully\nwsUrl=%s", wsUrl))

	return nil
}

var ErrAudioNotPlayed = errors.New("audio prompt not played")

func (p *Pipeline) PlayAudio(ctx context.Context, fd int) error {
	pipeline := p.pipeline
	if pipeline == nil {
		return fmt.Errorf("pipeline is not initialized")
	}
	iom := p.IOManager
	if p.Closed() || iom == nil {
		return ErrPipelineClosed
	}
	controller := iom.LivekitController
	if controller == nil {
		return ErrPipelineClosed
	}
	srcFd, err := unix.Open(
		fmt.Sprintf("/proc/self/fd/%d", fd),
		unix.O_RDONLY|unix.O_CLOEXEC,
		0,
	)
	if err != nil {
		return fmt.Errorf("failed to open per-call fd from master fd %d: %w", fd, err)
	}

	var pfds [2]int
	if err := unix.Pipe2(pfds[:], unix.O_CLOEXEC); err != nil {
		unix.Close(srcFd)
		return fmt.Errorf("pipe2: %w", err)
	}
	pipeR, pipeW := pfds[0], pfds[1]

	src := os.NewFile(uintptr(srcFd), "memfd-reader")
	wr := os.NewFile(uintptr(pipeW), "play-pipe-w")
	go func() {
		defer src.Close()
		defer wr.Close()

		if _, err := io.Copy(wr, src); err != nil {
			pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("failed to copy audio data to pipe\nerr=%v", err))
		}
	}()

	var PlayErr error
	done := make(chan struct{})
	go func() {
		played, err := controller.Emit("play-audio-fd", pipeR)
		if err != nil {
			PlayErr = fmt.Errorf("failed to emit play-audio-fd: %w", err)
		} else if ok, isBool := played.(bool); isBool && !ok {
			PlayErr = ErrAudioNotPlayed
		}
		pipeline.Log(CAT, gst.LevelDebug, fmt.Sprintf("play-audio-fd ended\nfd=%d\nerr=%v", pipeR, PlayErr))
		close(done)
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return PlayErr
	}
}

func (p *Pipeline) SetContext(ctx *gst.Context) {
	if p == nil || p.pipeline == nil {
		return
	}
	p.pipeline.SetContext(ctx)
}
