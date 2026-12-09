package livekitcompositor_test

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/livekitbin/livekittracks"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/testutils"
)

// attachScreensharePresenter mirrors attachCameraParticipant for the
// screenshare session (TrackSource_SCREEN_SHARE = 3): a live videotestsrc
// linked to a `sink_3_<ssrc>_<pt>` ghost pad of the compositor.
func attachScreensharePresenter(t *testing.T, pipeline *gst.Pipeline, compositor *gst.Element, sid string, ssrc uint, colorIdx int) *cameraParticipant {
	t.Helper()
	return attachScreensharePresenterAt(t, pipeline, compositor, sid, ssrc, colorIdx, 15)
}

// attachScreensharePresenterAt is attachScreensharePresenter with the presenter frame rate as a parameter.
func attachScreensharePresenterAt(t *testing.T, pipeline *gst.Pipeline, compositor *gst.Element, sid string, ssrc uint, colorIdx int, fps int) *cameraParticipant {
	t.Helper()
	const pt uint = 97
	colors := videotestsrcColors[colorIdx%len(videotestsrcColors)]

	src, err := gst.NewElementWithProperties("videotestsrc", map[string]any{
		"is-live":          true,
		"pattern":          18,
		"foreground-color": colors[0],
		"background-color": colors[1],
	})
	if err != nil {
		t.Fatalf("failed to create videotestsrc: %v", err)
	}
	caps, err := gst.NewElement("capsfilter")
	if err != nil {
		t.Fatalf("failed to create capsfilter: %v", err)
	}
	caps.SetProperty("caps", gst.NewCapsFromString("video/x-raw,format=I420,width=320,height=240,framerate=15/1"))
	if fps > 0 && fps < 15 {
		// Announced at 15 fps, delivered at fps, like the decoder bins on a static screen.
		keep, seen := 15/fps, 0
		src.GetStaticPad("src").AddProbe(gst.PadProbeTypeBuffer, func(_ *gst.Pad, _ *gst.PadProbeInfo) gst.PadProbeReturn {
			seen++
			if seen%keep != 1 {
				return gst.PadProbeDrop
			}
			return gst.PadProbeOK
		})
	}
	chain := []*gst.Element{src, caps}
	if err := pipeline.AddMany(chain...); err != nil {
		t.Fatalf("failed to add screenshare source elements: %v", err)
	}
	if err := gst.ElementLinkMany(chain...); err != nil {
		t.Fatalf("failed to link screenshare source chain: %v", err)
	}
	sinkName := fmt.Sprintf("sink_%d_%d_%d", livekit.TrackSource_SCREEN_SHARE, ssrc, pt)
	sinkPad := compositor.GetRequestPad(sinkName)
	if sinkPad == nil {
		t.Fatalf("failed to request screenshare sink pad %s", sinkName)
	}
	capsSrc := caps.GetStaticPad("src")
	if ret := capsSrc.Link(sinkPad); ret != gst.PadLinkOK {
		t.Fatalf("failed to link screenshare source to %s: %v", sinkName, ret)
	}
	// Presenters are attached while the pipeline plays: a live source that
	// starts before it is linked stops with not-linked and never delivers.
	for _, e := range chain {
		if !e.SyncStateWithParent() {
			t.Logf("warning: failed to sync %s with parent", e.GetName())
		}
	}

	info := livekittracks.TrackSourceInfo{
		ParticipantSID:  sid,
		ParticipantName: sid,
		TrackSID:        sid + "-share",
		Source:          livekit.TrackSource_SCREEN_SHARE,
		Kind:            "video",
		MimeType:        "video/x-raw",
		SSRC:            ssrc,
		PT:              pt,
	}
	capsSrc.AddProbe(gst.PadProbeTypeBuffer|gst.PadProbeTypeBufferList, func(p *gst.Pad, _ *gst.PadProbeInfo) gst.PadProbeReturn {
		structure := info.Structure()
		runtime.SetFinalizer(structure, nil)
		p.PushEvent(gst.NewCustomEvent(gst.EventTypeCustomDownstreamSticky, structure))
		return gst.PadProbeRemove
	})
	return &cameraParticipant{Src: src, Caps: caps, SinkPad: sinkPad}
}

func screenshareSrcPad(compositor *gst.Element) *gst.Pad {
	return compositor.GetStaticPad(fmt.Sprintf("src_%d", livekit.TrackSource_SCREEN_SHARE))
}

func linkCompositorScreenshareOut(t *testing.T, compositor *gst.Element, sinkHead *gst.Element) {
	t.Helper()
	srcPad := screenshareSrcPad(compositor)
	if srcPad == nil {
		t.Fatal("compositor src_3 pad not found — was a screenshare sink pad requested first?")
	}
	if ret := srcPad.Link(sinkHead.GetStaticPad("sink")); ret != gst.PadLinkOK {
		t.Fatalf("failed to link compositor src_3 to sink: %v", ret)
	}
}

// A presenter switch (B starts, then A is released) must keep the screenshare
// output pad and the frames flowing: no teardown, no BFCP floor churn.
func TestScreenshare_PresenterSwitchKeepsSrcPad(t *testing.T) {
	defer testutils.AssertNoLeaks(t)

	pipeline, compositor := newPipeline(t, "test-screenshare-switch")
	alice := attachScreensharePresenter(t, pipeline, compositor, "alice", 3001, 0)
	sink := newFakeSink(t, pipeline)
	linkCompositorScreenshareOut(t, compositor, sink.Convert)

	if err := pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatalf("failed to set PLAYING: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if sink.Count.Load() == 0 {
		t.Fatal("no screenshare frames from the first presenter")
	}

	bob := attachScreensharePresenter(t, pipeline, compositor, "bob", 3002, 1)
	time.Sleep(300 * time.Millisecond)
	alice.release(compositor)
	before := sink.Count.Load()
	time.Sleep(1500 * time.Millisecond)

	if screenshareSrcPad(compositor) == nil {
		t.Fatal("src_3 was removed during a presenter switch")
	}
	if produced := sink.Count.Load() - before; produced == 0 {
		t.Fatal("no screenshare frames after the presenter switch")
	} else {
		t.Logf("%d frames after the switch", produced)
	}

	bob.release(compositor)
	if err := pipeline.SetState(gst.StateNull); err != nil {
		t.Fatalf("failed to set NULL: %v", err)
	}
	alice.cleanup()
	bob.cleanup()
	sink.cleanup()
	compositor = nil
	pipeline = nil
	_, _ = compositor, pipeline
}

// The reverse interleaving: A is released before B's pad exists. The output
// chain must survive the gap (grace period) and serve B without a rebuild.
func TestScreenshare_GapBetweenPresentersKeepsSrcPad(t *testing.T) {
	defer testutils.AssertNoLeaks(t)

	pipeline, compositor := newPipeline(t, "test-screenshare-gap")
	alice := attachScreensharePresenter(t, pipeline, compositor, "alice", 3011, 0)
	sink := newFakeSink(t, pipeline)
	linkCompositorScreenshareOut(t, compositor, sink.Convert)

	if err := pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatalf("failed to set PLAYING: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)

	alice.release(compositor)
	time.Sleep(1500 * time.Millisecond) // an app-driven switch: shorter than the grace period
	if screenshareSrcPad(compositor) == nil {
		t.Fatal("src_3 was removed right after the last presenter left")
	}
	bob := attachScreensharePresenter(t, pipeline, compositor, "bob", 3012, 1)
	before := sink.Count.Load()
	time.Sleep(2 * time.Second)
	if screenshareSrcPad(compositor) == nil {
		t.Fatal("src_3 was removed although a new presenter arrived within the grace period")
	}
	if produced := sink.Count.Load() - before; produced == 0 {
		t.Fatal("no screenshare frames from the second presenter")
	}

	bob.release(compositor)
	if err := pipeline.SetState(gst.StateNull); err != nil {
		t.Fatalf("failed to set NULL: %v", err)
	}
	alice.cleanup()
	bob.cleanup()
	sink.cleanup()
	compositor = nil
	pipeline = nil
	_, _ = compositor, pipeline
}

// A presenter sending one frame per second (a static shared screen) must still
// produce a steady output at the screenshare framerate.
func TestScreenshare_SparsePresenterIsRepeated(t *testing.T) {
	defer testutils.AssertNoLeaks(t)

	pipeline, compositor := newPipeline(t, "test-screenshare-sparse")
	alice := attachScreensharePresenterAt(t, pipeline, compositor, "alice", 3021, 0, 1)
	sink := newFakeSink(t, pipeline)
	linkCompositorScreenshareOut(t, compositor, sink.Convert)

	if err := pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatalf("failed to set PLAYING: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	before := sink.Count.Load()
	time.Sleep(2 * time.Second)
	produced := sink.Count.Load() - before
	t.Logf("%d frames in 2 s from a 1 fps presenter", produced)
	if produced < 20 {
		t.Fatalf("expected a steady output around 15 fps, got %d frames in 2 s", produced)
	}

	alice.release(compositor)
	if err := pipeline.SetState(gst.StateNull); err != nil {
		t.Fatalf("failed to set NULL: %v", err)
	}
	alice.cleanup()
	sink.cleanup()
	compositor = nil
	pipeline = nil
	_, _ = compositor, pipeline
}

func keepOneFrameIn(p *cameraParticipant, every int) {
	seen := 0
	p.Src.GetStaticPad("src").AddProbe(gst.PadProbeTypeBuffer, func(_ *gst.Pad, _ *gst.PadProbeInfo) gst.PadProbeReturn {
		seen++
		if seen%every != 1 {
			return gst.PadProbeDrop
		}
		return gst.PadProbeOK
	})
}

func TestScreenshare_StaticLatestPresenterKeepsTheOutput(t *testing.T) {
	defer testutils.AssertNoLeaks(t)
	stop := runMainLoop(t)
	defer stop()

	pipeline, compositor := newPipeline(t, "test-screenshare-static-latest")
	bob := attachScreensharePresenter(t, pipeline, compositor, "bob", 3061, 2)
	sink := newFakeSink(t, pipeline)
	linkCompositorScreenshareOut(t, compositor, sink.Convert)
	out := watchScreenshareOutput(t, compositor)

	if err := pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatalf("failed to set PLAYING: %v", err)
	}
	time.Sleep(time.Second)
	if luma := out.luma.Load(); luma < 80 {
		t.Fatalf("output does not show the first presenter: luma=%d", luma)
	}

	// One frame every 3 s: a static shared screen.
	alice := attachScreensharePresenter(t, pipeline, compositor, "alice", 3062, 1)
	keepOneFrameIn(alice, 45)
	time.Sleep(500 * time.Millisecond)

	olderShown := 0
	for range 60 {
		time.Sleep(100 * time.Millisecond)
		if out.luma.Load() >= 80 {
			olderShown++
		}
	}
	if olderShown > 0 {
		t.Fatalf("the older presenter came back in %d of 60 samples while the latest one was still published", olderShown)
	}

	alice.release(compositor)
	deadline := time.Now().Add(time.Second)
	for out.luma.Load() < 80 {
		if time.Now().After(deadline) {
			t.Fatalf("the older presenter did not come back within 1 s of the latest one leaving: luma=%d", out.luma.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := compositorElementCount(t, compositor, "videotestsrc"); n != 0 {
		t.Fatalf("end of screenshare message shown although a presenter remains (%d sources)", n)
	}

	bob.release(compositor)
	if err := pipeline.SetState(gst.StateNull); err != nil {
		t.Fatalf("failed to set NULL: %v", err)
	}
	alice.cleanup()
	bob.cleanup()
	sink.cleanup()
	compositor = nil
	pipeline = nil
	_, _ = compositor, pipeline
}
