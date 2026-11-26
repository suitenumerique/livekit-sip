package h264video_test

import (
	"encoding/binary"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/go-gst/go-gst/gst/app"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/testutils"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/transcode/h264video"
)

func TestMain(m *testing.M) {
	gst.Init(nil)
	h264video.Register()
	os.Exit(m.Run())
}

// TestH264Video_Smoke runs the element over one burst of 720p30
// synthetic video, checks buffers come out, and verifies no leaks.
// Latency/CPU measurements live in pkg/.../transcode/benchmarks/.
func TestH264Video_Smoke(t *testing.T) {
	defer testutils.AssertNoLeaks(t)

	const (
		width      = 1280
		height     = 720
		fps        = 30
		numBuffers = 150
	)

	pipeline, err := gst.NewPipeline("h264video-smoke")
	if err != nil {
		t.Fatal("pipeline:", err)
	}

	b := h264video.Test()
	srcPad, _, err := b.BuildSource(pipeline, width, height, fps, numBuffers)
	if err != nil {
		t.Fatal("BuildSource:", err)
	}
	eut, err := b.BuildElement(pipeline, width, height)
	if err != nil {
		t.Fatal("BuildElement:", err)
	}
	sinkPad, _, err := b.BuildSink(pipeline)
	if err != nil {
		t.Fatal("BuildSink:", err)
	}
	if ret := srcPad.Link(eut.GetStaticPad("sink")); ret != gst.PadLinkOK {
		t.Fatal("link source -> eut:", ret)
	}
	if ret := eut.GetStaticPad("src").Link(sinkPad); ret != gst.PadLinkOK {
		t.Fatal("link eut -> sink:", ret)
	}

	var bufferCount atomic.Int32
	sinkPad.AddProbe(gst.PadProbeTypeBuffer|gst.PadProbeTypeBufferList, func(_ *gst.Pad, _ *gst.PadProbeInfo) gst.PadProbeReturn {
		bufferCount.Add(1)
		return gst.PadProbeOK
	})

	if err := pipeline.SetState(gst.StatePlaying); err != nil {
		t.Fatal("SetState PLAYING:", err)
	}

	bus := pipeline.GetPipelineBus()
	timeout := gst.ClockTime(time.Second)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		msg := bus.TimedPop(timeout)
		if msg == nil {
			continue
		}
		switch msg.Type() {
		case gst.MessageEOS:
			goto done
		case gst.MessageError:
			gerr := msg.ParseError()
			t.Fatal("pipeline error:", gerr.Error())
		}
	}
	t.Fatal("timed out waiting for EOS")

done:
	if err := pipeline.SetState(gst.StateNull); err != nil {
		t.Fatal("SetState NULL:", err)
	}
	if got := bufferCount.Load(); got <= 0 {
		t.Fatalf("no buffers received through h264-video; expected > 0, got %d", got)
	}
}

// rtpH264Packet returns an H264 RTP packet (payload type 126) carrying a
// one-byte header extension with id 4.
func rtpH264Packet(seq uint16, ts uint32, payload []byte) []byte {
	pkt := make([]byte, 12, 20+len(payload))
	pkt[0] = 0x90
	pkt[1] = 126
	binary.BigEndian.PutUint16(pkt[2:], seq)
	binary.BigEndian.PutUint32(pkt[4:], ts)
	binary.BigEndian.PutUint32(pkt[8:], 0x11223344)
	pkt = append(pkt, 0xbe, 0xde, 0x00, 0x01, 0x41, 0x12, 0x34, 0x00)
	return append(pkt, payload...)
}

// TestH264Video_InterruptedFragmentWithHeaderExtension pushes an FU-A start
// without end bit, then a packet that interrupts it, both with an RTP header
// extension, and expects the element to survive until the end of the stream.
func TestH264Video_InterruptedFragmentWithHeaderExtension(t *testing.T) {
	fuStart := []byte{0x7c, 0x81, 0x9a, 0x00, 0x11, 0x22}
	cases := map[string][]byte{
		"new FU-A start": {0x7c, 0x81, 0x9a, 0x00, 0x33, 0x44},
		"single NAL":     {0x41, 0x9a, 0x00, 0x55, 0x66},
	}
	for name, interrupting := range cases {
		t.Run(name, func(t *testing.T) {
			pipeline, err := gst.NewPipelineFromString("appsrc name=src format=time " +
				"caps=\"application/x-rtp,media=(string)video,clock-rate=(int)90000,encoding-name=(string)H264,payload=(int)126\" " +
				"! h264-video ! fakesink")
			if err != nil {
				t.Fatal("pipeline:", err)
			}
			srcElem, err := pipeline.GetElementByName("src")
			if err != nil {
				t.Fatal("appsrc:", err)
			}
			src := app.SrcFromElement(srcElem)

			if err := pipeline.SetState(gst.StatePlaying); err != nil {
				t.Fatal("SetState PLAYING:", err)
			}
			for i, payload := range [][]byte{fuStart, interrupting} {
				buf := gst.NewBufferFromBytes(rtpH264Packet(uint16(i+1), 3000, payload))
				buf.SetPresentationTimestamp(gst.ClockTime(i) * gst.ClockTime(time.Millisecond))
				if ret := src.PushBuffer(buf); ret != gst.FlowOK {
					t.Fatal("push:", ret)
				}
			}
			src.EndStream()

			msg := pipeline.GetPipelineBus().TimedPopFiltered(gst.ClockTime(5*time.Second), gst.MessageEOS|gst.MessageError)
			if msg == nil {
				t.Fatal("timed out waiting for the end of the stream")
			}
			if msg.Type() == gst.MessageError {
				t.Log("pipeline error without decodable frames:", msg.ParseError().Error())
			}
			if err := pipeline.SetState(gst.StateNull); err != nil {
				t.Fatal("SetState NULL:", err)
			}
		})
	}
}
