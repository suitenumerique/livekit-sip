package sip

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/media-sdk/dtmf"
	"github.com/livekit/protocol/logger"
	"github.com/livekit/sip/pkg/sip/meeting"
	"github.com/livekit/sip/pkg/sip/pipeline"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/livekitcompositor"
	"github.com/livekit/sipgo/sip"
)

var (
	ErrWrongState  = errors.New("media orchestrator in wrong state")
	ErrMediaClosed = errors.New("media orchestrator closed")
)

const (
	RtpMediaTimeout              = 30 * time.Second
	RtpMediaTimeoutCheckInterval = 10 * time.Second
)

type MediaState int

const (
	MediaStateFailed MediaState = iota - 1
	MediaStateNew
	MediaStateOK
	MediaStateReady
	MediaStateStarted
	MediaStateStopped
)

func (ms MediaState) String() string {
	switch ms {
	case MediaStateFailed:
		return "failed"
	case MediaStateNew:
		return "new"
	case MediaStateReady:
		return "ready"
	case MediaStateStarted:
		return "started"
	case MediaStateStopped:
		return "stopped"
	default:
		return "unknown"
	}
}

type CallHandler interface {
	SendReInvite(ctx context.Context, offer []byte) (*sip.Response, error)
	ResetRtpTimeout()
}

type MediaOrchestrator struct {
	ctx       context.Context
	cancel    context.CancelFunc
	log       logger.Logger
	sipCallID string
	opts      *MediaOptions
	handler   CallHandler
	closed    atomic.Bool

	pipeline *pipeline.Pipeline

	stats    atomic.Pointer[pipeline.CallStats]
	activity rtpActivity
	stall    rtpStall

	state MediaState
	wg    sync.WaitGroup

	dtmfHandler func(ev dtmf.Event)
	micHandler  func(st meeting.MicState)

	lastFastUpdate atomic.Int64
}

func NewMediaOrchestrator(log logger.Logger, ctx context.Context, handler CallHandler, sipCallID string, opts *MediaOptions) (*MediaOrchestrator, error) {
	ctx, cancel := context.WithCancel(ctx)
	o := &MediaOrchestrator{
		ctx:       ctx,
		cancel:    cancel,
		log:       log,
		sipCallID: sipCallID,
		opts:      opts,
		handler:   handler,
		state:     MediaStateNew,
	}

	if err := o.init(); err != nil {
		return nil, err
	}
	return o, nil

}

func (o *MediaOrchestrator) init() error {

	if err := o.okStates(MediaStateNew); err != nil {
		return err
	}

	p, err := pipeline.New(o.ctx, o.log, pipeline.SipOpt{
		IP:                    o.opts.IP.String(),
		PortStart:             uint16(o.opts.Ports.Start),
		PortEnd:               uint16(o.opts.Ports.End),
		VideoWidth:            o.opts.VideoWidth,
		VideoHeight:           o.opts.VideoHeight,
		Framerate:             o.opts.Framerate,
		ScreenshareWidth:      o.opts.ScreenshareWidth,
		ScreenshareHeight:     o.opts.ScreenshareHeight,
		ScreenshareFramerate:  o.opts.ScreenshareFramerate,
		Lang:                  o.opts.Lang,
		MaxActiveParticipants: o.opts.MaxActiveParticipants,
		AudioJitterMs:         o.opts.AudioJitterMs,
		VideoJitterMs:         o.opts.VideoJitterMs,
		MaxAudioParticipants:  o.opts.MaxAudioParticipants,
		Gst:                   o.opts.Gst,
		PublishCodecs:         o.opts.PublishCodecs,
	}, o.sipCallID)
	if err != nil {
		return fmt.Errorf("could not create pipeline: %w", err)
	}
	o.pipeline = p

	o.wg.Add(1)
	go o.loopEvents()

	if err := o.pipeline.SetState(gst.StateReady); err != nil {
		return fmt.Errorf("failed to set pipeline to ready state: %w", err)
	}
	o.rtpTimeout()

	o.state = MediaStateOK

	return nil
}

func (o *MediaOrchestrator) isRtpStalled() bool {
	o.UpdateStats()
	if o.stats.Load() == nil {
		return false
	}
	if o.stats.Load().OnHold {
		return false
	}
	return o.activity.stalled(time.Now(), RtpMediaTimeout)
}

func (o *MediaOrchestrator) rtpTimeout() {
	ticker := time.NewTicker(RtpMediaTimeoutCheckInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-o.ctx.Done():
				return
			case <-ticker.C:
				if !o.isRtpStalled() {
					o.handler.ResetRtpTimeout()
				}
			}
		}
	}()
}

func (o *MediaOrchestrator) UpdateStats() {
	if o != nil && o.pipeline != nil {
		stats, err := o.pipeline.GetStats()
		if errors.Is(err, pipeline.ErrStatsBusy) {
			return
		}
		if err != nil {
			o.log.Errorw("failed to get pipeline stats", err)
			return
		}
		if stats == nil {
			return
		}
		now := time.Now()
		o.activity.observe(stats, now)
		for _, ev := range o.stall.observe(stats, now) {
			o.logRtpStall(ev)
		}
		o.stats.Store(stats)
	}
}

func (o *MediaOrchestrator) logRtpStall(ev rtpStallEvent) {
	if ev.Resumed {
		o.log.Infow("device RTP resumed", "kind", ev.Kind, "ssrc", ev.Source.SSRC, "stalledFor", ev.Duration, "packetsReceived", ev.Source.PacketsReceived)
		return
	}
	entered, notCounted := int64(-1), int64(-1)
	if ev.Rx != nil {
		if n, ok := ev.Rx.InBySSRC[ev.Source.SSRC]; ok {
			entered = int64(n)
			notCounted = entered - int64(ev.Source.PacketsReceived)
		}
	}
	var branches []pipeline.RecvBranch
	if o.pipeline != nil && !o.pipeline.Closed() {
		branches = o.pipeline.RecvBranches(uint(ev.Session), ev.Source.SSRC)
	}
	o.log.Errorw("device RTP stopped while its RTCP sender reports continue", nil,
		"kind", ev.Kind,
		"ssrc", ev.Source.SSRC,
		"rtpFrom", ev.Source.RTPFrom,
		"rtcpFrom", ev.Source.RTCPFrom,
		"packetsReceived", ev.Source.PacketsReceived,
		"srPacketCount", ev.Source.SRPacketCount,
		"srPacketsSinceLastCheck", ev.SRDelta,
		"enteredRtpbin", entered,
		"notCountedByRtpSession", notCounted,
		"rx", ev.Rx,
		"branches", branches,
	)
}

func (o *MediaOrchestrator) Stats() *pipeline.CallStats {
	if o == nil {
		return nil
	}
	stats := o.stats.Load()
	if stats == nil {
		o.UpdateStats()
		stats = o.stats.Load()
	}
	return stats
}

func (o *MediaOrchestrator) okStates(allowed ...MediaState) error {
	if o.closed.Load() {
		return ErrMediaClosed
	}
	if slices.Contains(allowed, o.state) {
		return nil
	}
	return fmt.Errorf("invalid state: %s, expected one of %v: %w", o.state, allowed, ErrWrongState)
}

func (o *MediaOrchestrator) close() {
	o.wg.Go(func() {
		if err := o.pipeline.Close(); err != nil {
			o.log.Errorw("failed to close pipeline", err)
		}
	})
}

func (o *MediaOrchestrator) Close() error {
	o.closed.Store(true)
	o.cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		o.wg.Wait()
	}()

	select {
	case <-done:
		pipeline.ForceMemoryRelease()
		o.log.Debugw("media orchestrator closed")
		return nil
	case <-time.After(2 * time.Minute):
		o.log.Warnw("timeout waiting for media orchestrator to close", nil)
		return fmt.Errorf("timeout waiting for media orchestrator to close")
	}
}

func (o *MediaOrchestrator) NewOffer() ([]byte, error) {
	// if err := o.okStates(MediaStateOK, MediaStateReady); err != nil {
	// 	return nil, err
	// }
	if o.closed.Load() {
		return nil, ErrMediaClosed
	}
	offer, err := o.pipeline.EmitCreateOfferSDP()
	if err != nil {
		return nil, fmt.Errorf("failed to emit create-offer-sdp: %w", err)
	}
	o.logLocalPorts("offer", offer)
	return []byte(offer), nil
}

func (o *MediaOrchestrator) AnswerSDP(offer []byte) (answer []byte, err error) {
	if err := o.okStates(MediaStateOK, MediaStateReady, MediaStateStarted); err != nil {
		return nil, err
	}
	return o.answerSDP(offer)
}

func (o *MediaOrchestrator) answerSDP(offerData []byte) ([]byte, error) {
	answerStr, err := o.pipeline.EmitOfferSDP(string(offerData))
	if err != nil {
		o.log.Errorw("failed to emit offer-sdp", err)
		return nil, err
	}
	if answerStr == "" {
		o.log.Errorw("offer-sdp returned an empty answer", nil)
		return nil, fmt.Errorf("offer-sdp returned an empty answer")
	}

	o.state = MediaStateReady
	o.logLocalPorts("answer", answerStr)

	return []byte(answerStr), nil
}

func (o *MediaOrchestrator) SetAnswerSDP(answer []byte) error {
	if err := o.okStates(MediaStateFailed, MediaStateOK, MediaStateReady, MediaStateStarted); err != nil {
		return err
	}
	if err := o.pipeline.EmitAnswerSDP(string(answer)); err != nil {
		return err
	}
	// Outbound offer/answer negotiation is now complete: we created the offer
	// (NewOffer) and have applied the remote's answer. Advance to Ready so
	// Start() can move the pipeline to PLAYING, mirroring answerSDP() on the
	// inbound path. Without this the orchestrator stays in OK and Start()'s
	// okStates(MediaStateReady) check rejects it, leaving the pipeline in READY.
	o.state = MediaStateReady
	return nil
}

func (o *MediaOrchestrator) AckSDP(req *sip.Request, tx sip.ServerTransaction) error {
	if err := o.okStates(MediaStateOK, MediaStateReady, MediaStateStarted); err != nil {
		return err
	}

	return o.ackSDP(req, tx)
}

func (o *MediaOrchestrator) ackSDP(req *sip.Request, _ sip.ServerTransaction) error {
	sdp := req.Body()
	if sdp == nil {
		sdp = []byte{}
	}

	if err := o.pipeline.EmitAckSDP(string(sdp)); err != nil {
		if errors.Is(err, pipeline.ErrPipelineClosed) {
			o.log.Infow("ACK SDP ignored, pipeline already closed")
			return ErrMediaClosed
		}
		o.log.Errorw("failed to emit ack-sdp", err)
		return err
	}

	o.log.Infow("ACKed SDP answer", "sdp", string(sdp))

	return nil
}

func (o *MediaOrchestrator) loopEvents() {
	defer o.wg.Done()
	// Resolve the channels once instead of dereferencing o.pipeline on each select iteration.
	sendOfferCh := o.pipeline.SendOfferCh()
	dtmfCh := o.pipeline.DTMF()
	micCh := o.pipeline.Microphone()
	var lastDTMF pipeline.DTMFEvent
	var pairs dtmfPairs
	for {
		select {
		case <-o.ctx.Done():
			o.close()
			return
		case offer := <-sendOfferCh:
			if err := o.handleSendOffer(offer); err != nil {
				o.log.Errorw("failed to handle send-offer-sdp", err)
			}
		case ev, ok := <-dtmfCh:
			if !ok {
				continue
			}
			if pairs.drop(&lastDTMF, ev) {
				o.log.Infow("Dropped DTMF event already received with another method", "method", dtmfMethodName(ev.Method))
				continue
			}
			if since, dup := duplicateDTMF(lastDTMF, ev); dup {
				o.log.Infow("Dropped duplicate DTMF event", "method", dtmfMethodName(ev.Method), "previousMethod", dtmfMethodName(lastDTMF.Method), "sinceLastMs", since.Milliseconds())
				continue
			}
			if ev.Method != lastDTMF.Method {
				o.log.Infow("DTMF method", "method", dtmfMethodName(ev.Method))
			}
			lastDTMF = ev
			pairs.add(ev)
			nb := ev.Number
			digit, ok := dtmfMap[nb]
			if !ok {
				o.log.Warnw("Received invalid DTMF number", nil, "number", nb)
				continue
			}
			if o.dtmfHandler == nil {
				continue
			}
			// TODO: do we need to set the other fields?
			o.dtmfHandler(dtmf.Event{
				Code:  byte(nb),
				Digit: digit,
			})
		case st := <-micCh:
			if o.micHandler != nil {
				o.micHandler(st)
			}
		}
	}
}

// abortOffer releases the pipeline negotiation state held by a failed
// outgoing offer.
func (o *MediaOrchestrator) abortOffer() {
	if o.closed.Load() {
		return
	}
	if err := o.pipeline.EmitOfferAborted(); err != nil {
		o.log.Errorw("failed to abort pending offer", err)
	}
}

func (o *MediaOrchestrator) handleSendOffer(offer string) error {
	o.logLocalPorts("reoffer", offer)
	resp, err := o.handler.SendReInvite(o.ctx, []byte(offer))
	// Bail if the orchestrator was closed during SendReInvite.
	if o.ctx.Err() != nil {
		return nil
	}
	if err != nil {
		o.log.Errorw("re-INVITE failed", err)
		o.abortOffer()
		return err
	}

	if resp.StatusCode != 200 {
		o.abortOffer()
		// 491 Request Pending = glare: the device sent its own re-INVITE
		// concurrently with ours. Expected — our offer is rolled back and the
		// device's re-INVITE is handled on the inbound path. Not an error.
		if resp.StatusCode == statusRequestPending {
			o.log.Infow("re-INVITE superseded by concurrent device re-INVITE (glare); rolled back", "status", resp.StatusCode)
			return nil
		}
		o.log.Errorw("re-INVITE rejected", nil, "status", resp.StatusCode)
		return fmt.Errorf("re-INVITE rejected with status %d", resp.StatusCode)
	}

	answerSDP := string(resp.Body())
	if answerSDP == "" {
		o.log.Errorw("re-INVITE 200 OK has no SDP body", nil)
		o.abortOffer()
		return fmt.Errorf("re-INVITE 200 OK has no SDP body")
	}

	if err := o.pipeline.EmitAnswerSDP(answerSDP); err != nil {
		o.log.Errorw("failed to emit answer-sdp after re-INVITE", err)
		return err
	}

	return nil
}

func (o *MediaOrchestrator) start() error {

	if err := o.pipeline.SetState(gst.StatePlaying); err != nil {
		return fmt.Errorf("failed to set pipeline to playing state: %w", err)
	}

	o.log.Infow("media orchestrator started")

	o.state = MediaStateStarted
	return nil
}

func (o *MediaOrchestrator) Start() (err error) {
	if err := o.okStates(MediaStateReady); err != nil {
		return err
	}
	return o.start()
}

const dtmfDuplicateWindow = 100 * time.Millisecond

func duplicateDTMF(last, ev pipeline.DTMFEvent) (time.Duration, bool) {
	since := ev.At.Sub(last.At)
	return since, !last.At.IsZero() && ev.Number == last.Number && since < dtmfDuplicateWindow
}

const (
	dtmfMethodInfo        = 3
	dtmfCrossMethodWindow = 500 * time.Millisecond
	fastUpdateMinInterval = time.Second
)

type dtmfPairs struct {
	recent []pipeline.DTMFEvent
}

func (d *dtmfPairs) match(ev pipeline.DTMFEvent) bool {
	kept := d.recent[:0]
	found := false
	for _, prev := range d.recent {
		if ev.At.Sub(prev.At) >= dtmfCrossMethodWindow {
			continue
		}
		if !found && prev.Number == ev.Number && (prev.Method == dtmfMethodInfo) != (ev.Method == dtmfMethodInfo) {
			found = true
			continue
		}
		kept = append(kept, prev)
	}
	d.recent = kept
	return found
}

func (d *dtmfPairs) drop(last *pipeline.DTMFEvent, ev pipeline.DTMFEvent) bool {
	if !d.match(ev) {
		return false
	}
	if last.Number == ev.Number {
		// Restart the same-key window from the dropped copy.
		last.At = ev.At
	}
	return true
}

func (d *dtmfPairs) add(ev pipeline.DTMFEvent) {
	d.recent = append(d.recent, ev)
}

func dtmfMethodName(method int) string {
	switch method {
	case 1:
		return "rfc4733"
	case 2:
		return "inband"
	case dtmfMethodInfo:
		return "info"
	default:
		return strconv.Itoa(method)
	}
}

var dtmfMap = map[int]byte{
	0:  '0',
	1:  '1',
	2:  '2',
	3:  '3',
	4:  '4',
	5:  '5',
	6:  '6',
	7:  '7',
	8:  '8',
	9:  '9',
	10: '*',
	11: '#',
}

func (o *MediaOrchestrator) DtmfHandler(h func(ev dtmf.Event)) {
	o.dtmfHandler = h
}

func (o *MediaOrchestrator) InfoDTMF(number int) {
	if o.closed.Load() {
		return
	}
	select {
	case o.pipeline.DTMF() <- pipeline.DTMFEvent{Number: number, Method: dtmfMethodInfo, At: time.Now()}:
	default:
		o.log.Warnw("DTMF queue full, dropping INFO digit", nil)
	}
}

func (o *MediaOrchestrator) ForceKeyframeToDevice() {
	if o.closed.Load() {
		return
	}
	now := time.Now().UnixNano()
	last := o.lastFastUpdate.Load()
	if last != 0 && time.Duration(now-last) < fastUpdateMinInterval {
		o.log.Debugw("Ignoring fast update request, one was sent recently")
		return
	}
	if !o.lastFastUpdate.CompareAndSwap(last, now) {
		return
	}
	requested, err := o.pipeline.ForceKeyframeToDevice()
	if err != nil {
		o.log.Infow("Cannot request keyframe toward the device", "error", err)
		return
	}
	o.log.Infow("Requested keyframe toward the device", "streams", requested)
}

func (o *MediaOrchestrator) MicrophoneHandler(h func(st meeting.MicState)) {
	o.micHandler = h
}

func (o *MediaOrchestrator) ToggleMicrophone() meeting.MicToggle {
	if o == nil || o.pipeline == nil || o.closed.Load() {
		return meeting.MicUnavailable
	}
	t, err := o.pipeline.ToggleMicrophone()
	if err != nil {
		o.log.Debugw("cannot toggle the microphone", "error", err)
	}
	return t
}

func (o *MediaOrchestrator) ShowScreen(s livekitcompositor.Screen) {
	if o != nil && o.pipeline != nil {
		o.pipeline.SetContext(livekitcompositor.NewContextOverlayScreen(&s))
	}
}

func (o *MediaOrchestrator) HideScreen() {
	if o != nil && o.pipeline != nil {
		o.pipeline.SetContext(livekitcompositor.NewContextOverlayScreen(nil))
	}
}
