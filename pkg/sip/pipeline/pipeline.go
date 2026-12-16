package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/frostbyte73/core"
	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	"github.com/livekit/sip/pkg/config"
	"github.com/livekit/sip/pkg/sip/pipeline/debug"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/sipbin"
)

var CAT = gst.NewDebugCategory(
	"livekit-sip",
	gst.DebugColorFgGreen|gst.DebugColorBgBlack,
	"LiveKit SIP Pipeline",
)

type CallStats struct {
	Microphone        *sipbin.RTPSessionStats
	MicrophonePtCaps  map[int]string
	Camera            *sipbin.RTPSessionStats
	CameraPtCaps      map[int]string
	ScreenShare       *sipbin.RTPSessionStats
	ScreenSharePtCaps map[int]string
	TotalRxBytes      int64
	LastSR            time.Time
	OnHold            bool
	LevelFromDevice   *AudioLevel
	LevelToDevice     *AudioLevel
}

type Pipeline struct {
	pipeline  *gst.Pipeline
	ctx       context.Context
	cancel    context.CancelFunc
	sipCallID string
	closed    core.Fuse
	closeDone core.Fuse
	cleanup   func() error
	bus       *gst.Bus
	dtmfCh    chan DTMFEvent
	dtmfSeq   atomic.Uint64

	dumpCH   chan bool
	debugSrv *debug.Server

	videoWidth            uint
	videoHeight           uint
	videoFramerate        uint
	screenshareWidth      uint
	screenshareHeight     uint
	screenshareFramerate  uint
	lang                  string
	maxActiveParticipants int
	audioJitterMs         int
	videoJitterMs         int
	latencyWarned         atomic.Bool
	latencyRun            coalescedRun
	qosMu                 sync.Mutex
	qosLast               map[string]time.Time
	maxAudioParticipants  int
	dumpDot               bool
	dumpDir               string
	publishCoders         config.PublishCodecConfig

	stats     atomic.Pointer[CallStats]
	statsBusy atomic.Bool
	levels    audioLevels

	*SipIo
	*WebrtcIo
	*IOManager
}

type GstChain interface {
	Create() error
	Add() error
	Link() error
	Close() error
}

func (p *Pipeline) Pipeline() *gst.Pipeline {
	return p.pipeline
}

func (p *Pipeline) SetState(state gst.State) error {
	if p.Closed() {
		return fmt.Errorf("cannot set state on closed pipeline")
	}

	if state == gst.StateNull {
		return p.Close()
	}

	if err := p.Pipeline().SetState(state); err != nil {
		return fmt.Errorf("failed to set pipeline state: %w", err)
	}

	return nil
}

func (p *Pipeline) SetStateWait(state gst.State) error {
	if p.Closed() {
		return fmt.Errorf("cannot set state on closed pipeline")
	}

	if state == gst.StateNull {
		return p.Close()
	}

	if err := p.Pipeline().SetState(state); err != nil {
		return fmt.Errorf("failed to set pipeline state: %w", err)
	}

	cr, s := p.Pipeline().GetState(state, gst.ClockTime(time.Second*30))
	if cr != gst.StateChangeSuccess {
		return fmt.Errorf("failed to change pipeline state, wanted %s got %s: %s", state.String(), s.String(), cr.String())
	}
	if s != state {
		return fmt.Errorf("pipeline did not reach desired state, wanted %s got %s", state.String(), s.String())
	}

	return nil
}

func (p *Pipeline) GetStats() (*CallStats, error) {
	if p.Closed() {
		return p.stats.Load(), nil
	}
	return p.readStats()
}

func (p *Pipeline) getStats(pipeline *gst.Pipeline, bin statsEmitter) (*CallStats, error) {
	structureVal, err := bin.Emit("stats")
	if err != nil {
		pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to emit stats signal\nerr=%v", err))
		return nil, err
	}
	if structureVal == nil {
		return nil, fmt.Errorf("received nil stats structure")
	}

	structure, ok := structureVal.(*gst.Structure)
	if !ok {
		pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to convert stats signal result to GstStructure\ntype=%T\nvalue=%v", structureVal, structureVal))
		return nil, fmt.Errorf("failed to convert stats signal result to GstStructure")
	}

	stats := &CallStats{}
	for _, stats := range []struct {
		kind   livekit.TrackSource
		stats  **sipbin.RTPSessionStats
		ptCaps *map[int]string
	}{
		{livekit.TrackSource_MICROPHONE, &stats.Microphone, &stats.MicrophonePtCaps},
		{livekit.TrackSource_CAMERA, &stats.Camera, &stats.CameraPtCaps},
		{livekit.TrackSource_SCREEN_SHARE, &stats.ScreenShare, &stats.ScreenSharePtCaps},
	} {
		statsVal, err := structure.GetValue(stats.kind.String())
		if err != nil || statsVal == nil {
			continue
		}
		av, ok := statsVal.(glib.ArbitraryValue)
		if !ok {
			pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Expected ArbitraryValue\nkind=%s\ntype=%T\nvalue=%v", stats.kind.String(), statsVal, statsVal))
			continue
		}
		sessionStats, ok := av.Data.(*sipbin.RTPSessionStats)
		if !ok {
			pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Wrong inner type\nkind=%s\ntype=%T", stats.kind.String(), av.Data))
			continue
		}
		if sessionStats != nil {
			*stats.stats = sessionStats
		}
		*stats.ptCaps = make(map[int]string)
		capsVal, err := structure.GetValue(fmt.Sprintf("%s-caps", stats.kind.String()))
		if err != nil || capsVal == nil {
			continue
		}
		caps, ok := capsVal.(*gst.Caps)
		if !ok {
			pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Expected GstCaps\nkind=%s\ntype=%T\nvalue=%v", stats.kind.String(), capsVal, capsVal))
			continue
		}
		for i := range caps.GetSize() {
			st := caps.GetStructureAt(i)
			pt, err := st.GetInt("payload")
			if err != nil {
				pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to get payload type from caps structure\nkind=%s\nstructure_index=%d\nerr=%v", stats.kind.String(), i, err))
				continue
			}
			(*stats.ptCaps)[pt] = st.String()
			st = nil
		}
		caps = nil
	}
	totalRxBytes, _ := structure.GetInt64("total-rx-bytes")
	lastSr, _ := structure.GetInt64("last-sr")
	stats.TotalRxBytes = totalRxBytes
	if lastSr > 0 {
		stats.LastSR = time.Unix(0, lastSr)
	}

	stats.OnHold, _ = structure.GetBool("on-hold")
	stats.LevelFromDevice = p.levels.fromDevice.snapshot()
	stats.LevelToDevice = p.levels.toDevice.snapshot()
	pipeline.Log(CAT, gst.LevelDebug, fmt.Sprintf("Received call stats update\nstats=%+v", stats))
	p.stats.Store(stats)
	return stats, nil
}

var pid = os.Getpid()

const earlyCleanupTimeout = 5 * time.Second

func (p *Pipeline) Close() error {
	if !p.closed.Break() {
		<-p.closeDone.Watch()
		return nil
	}
	defer p.closeDone.Break()
	pipeline := p.pipeline
	pipeline.Log(CAT, gst.LevelDebug, "Closing pipeline")

	if _, err := p.readStats(); errors.Is(err, ErrCallTimeout) || errors.Is(err, ErrStatsBusy) {
		pipeline.Log(CAT, gst.LevelWarning, "Timeout collecting the final call stats, closing without them")
	}

	p.cancel()

	// Chain elements read once for the teardown goroutine.
	sipBin := p.SipIo.SipBin
	livekitBin := p.WebrtcIo.LivekitBin
	sipController := p.IOManager.SipController
	livekitController := p.IOManager.LivekitController

	done := make(chan struct{})
	var err error
	var step atomic.Value
	step.Store("pipeline")
	go func() {
		defer close(done)

		sipBin.SetLockedState(true)
		livekitBin.SetLockedState(true)
		sipController.SetLockedState(true)
		livekitController.SetLockedState(true)

		pipeline.Log(CAT, gst.LevelDebug, "Pipline SetState NULL")
		err = errors.Join(err, pipeline.SetState(gst.StateNull))
		pipeline.Log(CAT, gst.LevelDebug, "Pipline SetState NULL complete")

		step.Store("sipbin")
		pipeline.Log(CAT, gst.LevelDebug, "SipBin SetState NULL")
		err = errors.Join(err, sipBin.SetState(gst.StateNull))
		pipeline.Log(CAT, gst.LevelDebug, "SipBin SetState NULL complete")

		step.Store("livekit-controller")
		pipeline.Log(CAT, gst.LevelDebug, "LivekitController SetState NULL")
		err = errors.Join(err, livekitController.SetState(gst.StateNull))
		pipeline.Log(CAT, gst.LevelDebug, "LivekitController SetState NULL complete")

		step.Store("livekitbin")
		pipeline.Log(CAT, gst.LevelDebug, "LivekitBin SetState NULL")
		err = errors.Join(err, livekitBin.SetState(gst.StateNull))
		pipeline.Log(CAT, gst.LevelDebug, "LivekitBin SetState NULL complete")

		step.Store("sip-controller")
		pipeline.Log(CAT, gst.LevelDebug, "SipController SetState NULL")
		err = errors.Join(err, sipController.SetState(gst.StateNull))
		pipeline.Log(CAT, gst.LevelDebug, "SipController SetState NULL complete")

		step.Store("unlock")
		sipBin.SetLockedState(false)
		livekitBin.SetLockedState(false)
		sipController.SetLockedState(false)
		livekitController.SetLockedState(false)

		pipeline.Log(CAT, gst.LevelDebug, fmt.Sprintf("Pipeline set to null state complete\npid=%d\nerr=%v", pid, err))
	}()

	closed := false
	select {
	case <-done:
		closed = true
	case <-time.After(10 * time.Second):
	}
	if !closed {
		logStuckClose(pipeline, step.Load().(string))
		p.disconnectRoom()
		pipeline.Log(CAT, gst.LevelWarning, "Timeout waiting for pipeline to set to null state, sending flush event")
		go func() {
			pipeline.SendEvent(gst.NewFlushStartEvent())
			flushed := flushSinkPads(pipeline)
			pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Sent flush start to the sink pads of a stuck pipeline\npads=%d", flushed))
		}()
		select {
		case <-done:
			closed = true
		case <-time.After(5 * time.Second):
		}
	}
	if !closed {
		pipeline.Log(CAT, gst.LevelWarning, "Timeout waiting for pipeline to set to null state after flush start, sending flush stop event")
		go func() {
			pipeline.SendEvent(gst.NewFlushStopEvent(true))
		}()
		select {
		case <-done:
			closed = true
		case <-time.After(5 * time.Second):
		}
	}
	if !closed {
		pipeline.Log(CAT, gst.LevelWarning, "Timeout waiting for pipeline to set to null state after flush stop, trying to break clock")
		go func() {
			pipeline.SetBaseTime(0)
			pipeline.SetStartTime(gst.ClockTimeNone)
		}()
		select {
		case <-done:
			closed = true
		case <-time.After(5 * time.Second):
		}
	}

	var keep []*gst.Element
	if !closed {
		keep = p.captureElements()
	}

	var earlyCleanupDone chan struct{}
	if !closed && p.cleanup != nil {
		pipeline.Log(CAT, gst.LevelWarning, "Failed to set pipeline to null state after breaking clock, trying early cleanup")
		cleanup := p.cleanup
		p.cleanup = nil // prevent double cleanup
		earlyCleanupDone = make(chan struct{})
		if err, timeout := Bounded("early-cleanup", earlyCleanupTimeout, func() error {
			defer close(earlyCleanupDone)
			return cleanup()
		}); timeout != nil {
			pipeline.Log(CAT, gst.LevelError, "Timeout running the early cleanup of a stuck pipeline")
		} else if err != nil {
			pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed timeout cleanup before setting pipeline to null state\nerr=%v", err))
		}
		select {
		case <-done:
			closed = true
		case <-time.After(5 * time.Second):
		}
	}

	if !closed {
		total := parkElements(keep)
		go quiesceElements(pipeline, keep)
		pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to set pipeline to null state after breaking clock: timeout waiting for null state\nstep=%s\nparked_elements=%d\nparked_total=%d", step.Load().(string), len(keep), total))
		return fmt.Errorf("failed to set pipeline to null state")
	}

	pipeline.Log(CAT, gst.LevelDebug, "Pipeline set to null state")

	if p.cleanup != nil {
		pipeline.Log(CAT, gst.LevelDebug, "Running pipeline cleanup")
		if err := p.cleanup(); err != nil {
			pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed timeout cleanup before setting pipeline to null state\nerr=%v", err))
		}
		pipeline.Log(CAT, gst.LevelDebug, "Pipeline cleanup complete")
	}

	if p.debugSrv != nil {
		p.debugSrv.Stop(context.Background())
	}

	p.CloseBus()
	pipeline.Log(CAT, gst.LevelDebug, "Pipeline bus closed")

	time.Sleep(100 * time.Millisecond) // give some time to settle
	pipeline.Log(CAT, gst.LevelInfo, "Pipeline closed")

	if earlyCleanupDone != nil {
		select {
		case <-earlyCleanupDone:
		default:
			pipeline.Log(CAT, gst.LevelWarning, "Early cleanup still running, keeping the pipeline reference")
			return nil
		}
	}
	p.pipeline = nil

	return nil
}

func (p *Pipeline) Closed() bool {
	return p.closed.IsBroken()
}

func New(ctx context.Context, log logger.Logger, sipOpt SipOpt, sipCallID string) (*Pipeline, error) {
	log.Debugw("Creating pipeline")
	pipeline, err := gst.NewPipeline("")
	if err != nil {
		return nil, fmt.Errorf("failed to create gst pipeline: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)

	p := &Pipeline{
		pipeline:              pipeline,
		ctx:                   ctx,
		cancel:                cancel,
		dtmfCh:                make(chan DTMFEvent, 10),
		dumpCH:                make(chan bool, 1024),
		qosLast:               make(map[string]time.Time),
		videoWidth:            sipOpt.VideoWidth,
		videoHeight:           sipOpt.VideoHeight,
		videoFramerate:        sipOpt.Framerate,
		screenshareWidth:      sipOpt.ScreenshareWidth,
		screenshareHeight:     sipOpt.ScreenshareHeight,
		screenshareFramerate:  sipOpt.ScreenshareFramerate,
		lang:                  sipOpt.Lang,
		maxActiveParticipants: sipOpt.MaxActiveParticipants,
		audioJitterMs:         sipOpt.AudioJitterMs,
		videoJitterMs:         sipOpt.VideoJitterMs,
		maxAudioParticipants:  sipOpt.MaxAudioParticipants,
		sipCallID:             sipCallID,
		dumpDot:               sipOpt.Gst.DumpDot,
		dumpDir:               sipOpt.Gst.DumpDir,
		publishCoders:         sipOpt.PublishCodecs,
	}
	p.cleanup = p.cleanupChains

	p.SetLogHandler()

	p.pipeline.Log(CAT, gst.LevelDebug, "Setting up bus")
	p.SetupBus()

	p.debugSrv = debug.NewServer(":8888", p.dumpCH)
	if err := p.debugSrv.Start(); err != nil {
		p.pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to start debug server\nerr=%v", err))
	}
	p.pipeline.Connect("deep-element-added", func(_ any, _ any, child *gst.Element) {
		p.debugSrv.OnElementAdded(child)
	})
	p.pipeline.Connect("deep-element-removed", func(_ any, _ any, child *gst.Element) {
		p.debugSrv.OnElementRemoved(child)
	})

	p.pipeline.Log(CAT, gst.LevelDebug, "Adding SIP IO chain")
	p.SipIo, err = AddChain(p, NewSipInput(log, p, sipOpt))
	if err != nil {
		p.pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to add SIP IO chain\nerr=%v", err))
		p.abortNew()
		return nil, err
	}

	p.pipeline.Log(CAT, gst.LevelDebug, "Adding Webrtc IO chain")
	p.WebrtcIo, err = AddChain(p, NewWebrtcIo(log, p))
	if err != nil {
		p.pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to add WebRTC IO chain\nerr=%v", err))
		p.abortNew()
		return nil, err
	}

	p.pipeline.Log(CAT, gst.LevelDebug, "Adding IO chain")
	p.IOManager, err = AddChain(p, NewIOChain(log, p))
	if err != nil {
		p.pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to add IO chain\nerr=%v", err))
		p.abortNew()
		return nil, err
	}

	// p.Log.Debugw("Adding WebRTC to SIP chain")
	// p.WebrtcToSip, err = AddChain(p, NewWebrtcToSipChain(log, p))
	// if err != nil {
	// 	p.Log.Errorw("Failed to add WebRTC to SIP chain", err)
	// 	return nil, err
	// }

	p.pipeline.Log(CAT, gst.LevelDebug, "Linking chains")
	if err := LinkChains(p,
		p.SipIo,
		p.WebrtcIo,
		// p.SipToWebrtc,
		// p.WebrtcToSip,
		p.IOManager,
	); err != nil {
		p.pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to link chains\nerr=%v", err))
		p.abortNew()
		return nil, err
	}

	go func() {
		<-p.ctx.Done()
		p.Close()
	}()

	p.pipeline.Log(CAT, gst.LevelDebug, "Pipeline created")

	return p, nil
}

func (p *Pipeline) abortNew() {
	p.closed.Break()
	defer p.closeDone.Break()
	p.cancel()
	if p.debugSrv != nil {
		p.debugSrv.Stop(context.Background())
	}
	if err := p.pipeline.SetState(gst.StateNull); err != nil {
		p.pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to set a pipeline that could not be built to null state\nerr=%v", err))
	}
	p.CloseBus()
}

func (p *Pipeline) cleanupChains() error {
	p.pipeline.Log(CAT, gst.LevelDebug, "Closing pipeline chains")

	p.pipeline.Log(CAT, gst.LevelDebug, "Closing SIP IO")
	if p.SipIo != nil {
		if err := p.SipIo.Close(); err != nil {
			return fmt.Errorf("failed to close SIP IO: %w", err)
		}
		p.SipIo = nil
	}

	p.pipeline.Log(CAT, gst.LevelDebug, "Closing WebRTC IO")
	if p.WebrtcIo != nil {
		if err := p.WebrtcIo.Close(); err != nil {
			return fmt.Errorf("failed to close WebRTC IO: %w", err)
		}
		p.WebrtcIo = nil
	}

	p.pipeline.Log(CAT, gst.LevelDebug, "Closing IO chain")
	if p.IOManager != nil {
		if err := p.IOManager.Close(); err != nil {
			return fmt.Errorf("failed to close IO chain: %w", err)
		}
		p.IOManager = nil
	}

	p.pipeline.Log(CAT, gst.LevelDebug, "Pipeline chains closed")
	return nil
}

func AddChain[C GstChain](p *Pipeline, chain C) (C, error) {
	var zero C

	p.pipeline.Log(CAT, gst.LevelDebug, "Adding chain to pipeline")
	if err := chain.Create(); err != nil {
		return zero, fmt.Errorf("failed to create chain: %w", err)
	}

	p.pipeline.Log(CAT, gst.LevelDebug, "Adding chain elements to pipeline")
	if err := chain.Add(); err != nil {
		return zero, fmt.Errorf("failed to add chain to pipeline: %w", err)
	}

	p.pipeline.Log(CAT, gst.LevelDebug, "Chain added to pipeline")
	return chain, nil
}

func LinkChains(p *Pipeline, chains ...GstChain) error {
	for i, chain := range chains {
		p.pipeline.Log(CAT, gst.LevelDebug, fmt.Sprintf("Linking chain in pipeline\nchain_index=%d", i))
		if err := chain.Link(); err != nil {
			typ := reflect.TypeOf(chain)
			p.pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to link chain in pipeline\nindex=%d\nchain_type=%s\nerr=%v", i, typ.String(), err))
			return fmt.Errorf("failed to link chain %s in pipeline: %w", typ.String(), err)
		}
	}
	return nil
}
