package videoh264

import (
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/transcode/keyframe"
)

var CAT = gst.NewDebugCategory(
	"video-h264",
	gst.DebugColorNone,
	"video-h264 Element",
)

var properties = []*glib.ParamSpec{
	glib.NewUintParam(
		"video-width",
		"Video Width",
		"Maximum width of the encoded video frames",
		1,
		8192,
		1280,
		glib.ParameterWritable|glib.ParameterConstructOnly,
	),
	glib.NewUintParam(
		"video-height",
		"Video Height",
		"Maximum height of the encoded video frames",
		1,
		8192,
		720,
		glib.ParameterWritable|glib.ParameterConstructOnly,
	),
	glib.NewStringParam(
		"usage",
		"Usage",
		"Content type being encoded: camera or screenshare",
		nil,
		glib.ParameterWritable|glib.ParameterConstructOnly,
	),
	glib.NewUintParam(
		"framerate",
		"Video Framerate",
		"The framerate of the video frames",
		1,
		500,
		24,
		glib.ParameterWritable|glib.ParameterConstructOnly,
	),
}

const UsageScreenshare = "screenshare"

const (
	// paceFactor sets the pacing rate of the RTP output as a multiple of the
	// encoder bitrate.
	paceFactor            = 5
	cameraPaceSpread      = 100 * time.Millisecond
	screensharePaceSpread = 200 * time.Millisecond
	pacerQueueBytes       = 4 << 20

	// keyframeRequestMargin is added to the pacing spread and two round trips
	// to tell a device keyframe request sent before the last keyframe could
	// reach the device.
	keyframeRequestMargin = 300 * time.Millisecond
	maxKeyframeRequestRTT = time.Second
)

type VideoH264 struct {
	videoWidth     uint
	videoHeight    uint
	usage          string
	videoFramerate uint

	VideoConvert   *gst.Element
	VideoScale     *gst.Element
	ScaleFilter    *gst.Element
	X264Enc        *gst.Element
	H264RtpPayBin  *gst.Element
	PacerQueue     *gst.Element
	Pacer          *gst.Element
	RtpCodecFilter *gst.Element

	bitrateMu         sync.Mutex
	maxBitrate        uint
	curBitrate        uint
	lastBudget        uint
	lastBitrateAdjust time.Time
	limitWidth        uint
	limitHeight       uint
	scaleLevel        int
	lowSince          time.Time
	highSince         time.Time

	keyframeMu      sync.Mutex
	lastKeyframeReq time.Time
	lastKeyframeOut time.Time

	rttMs atomic.Int64
}

func (e *VideoH264) New() glib.GoObjectSubclass {
	return &VideoH264{}
}

func (e *VideoH264) ClassInit(klass *glib.ObjectClass) {
	class := gst.ToElementClass(klass)
	class.SetMetadata(
		"Video to H264 Encoder",
		"Video/Encoder",
		"Encodes raw video to H264 RTP",
		"Roomkit <roomkit-visio@numerique.gouv.fr>",
	)

	class.AddPadTemplate(gst.NewPadTemplate(
		"sink",
		gst.PadDirectionSink,
		gst.PadPresenceAlways,
		gst.NewCapsFromString("video/x-raw"),
	))

	class.AddPadTemplate(gst.NewPadTemplate(
		"src",
		gst.PadDirectionSource,
		gst.PadPresenceAlways,
		gst.NewCapsFromString("application/x-rtp, media=(string)video, encoding-name=(string)H264"),
	))

	class.InstallProperties(properties)
}

func (e *VideoH264) InstanceInit(instance *glib.Object) {
	e.videoWidth = 1280
	e.videoHeight = 720
	e.usage = "camera"
	e.videoFramerate = 24
}

func (e *VideoH264) Constructed(instance *glib.Object) {
	self := gst.ToGstBin(instance)
	var err error

	wself := glib.WeakRefInit(self)
	eweak := weak.Make(e)

	e.VideoConvert, err = gst.NewElementWithProperties("videoconvert", map[string]interface{}{})
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create videoconvert element\nerr=%v", err))
		self.Error("Failed to create videoconvert element", err)
		return
	}

	e.VideoScale, err = gst.NewElementWithProperties("videoscale", map[string]interface{}{
		"add-borders": true,
	})
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create videoscale element\nerr=%v", err))
		self.Error("Failed to create videoscale element", err)
		return
	}

	// No pixel-aspect-ratio constraint: with PAR=1/1 + a range on both
	// dimensions, videoscale ends up picking odd widths (e.g. 853 for a
	// 1280x720 source targeting [1,854]x[1,480]) and x264enc refuses to
	// initialize on odd widths. Without the PAR constraint videoscale
	// fills the range exactly and picks even dimensions.
	// format=I420: x264enc takes 4:2:0 only.
	e.ScaleFilter, err = gst.NewElementWithProperties("capsfilter", map[string]interface{}{
		"caps": scaleCaps(e.videoWidth, e.videoHeight),
	})
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create scale capsfilter\nerr=%v", err))
		self.Error("Failed to create scale capsfilter", err)
		return
	}
	e.limitWidth = e.videoWidth
	e.limitHeight = e.videoHeight

	defaultBitrate := uint(2048)
	if e.videoHeight*e.videoWidth >= 1920*1080 {
		defaultBitrate = 8192
	} else if e.videoHeight*e.videoWidth >= 1280*720 {
		defaultBitrate = 4096
	}

	x264Props := map[string]interface{}{
		"speed-preset":                int(2),  // superfast
		"tune":                        uint(4), // zerolatency
		"threads":                     uint(4),
		"sliced-threads":              true,
		"key-int-max":                 uint(200),
		"bframes":                     uint(0),
		"vbv-buf-capacity":            uint(1000),
		"bitrate":                     uint(defaultBitrate),
		"min-force-key-unit-interval": uint64(time.Second),
	}
	if e.usage == UsageScreenshare {
		// Slides: veryfast with the stillimage tune, two slices, no lookahead
		// and no mb-tree, UMH motion search over 64 px, an IDR at least every
		// 15 s, a VBV holding 1 s of bitrate, QP capped at 40 and forced
		// keyframes at most every 2 s after the last keyframe.
		x264Props["speed-preset"] = int(3) // veryfast
		x264Props["tune"] = uint(1)        // stillimage
		x264Props["sliced-threads"] = true
		x264Props["threads"] = uint(2)
		x264Props["rc-lookahead"] = int(0)
		x264Props["mb-tree"] = false
		x264Props["me"] = int(2) // umh
		x264Props["subme"] = uint(4)
		x264Props["option-string"] = "merange=64"
		x264Props["key-int-max"] = uint(15 * e.videoFramerate)
		x264Props["vbv-buf-capacity"] = uint(1000)
		x264Props["qp-max"] = uint(40)
		x264Props["min-force-key-unit-interval"] = uint64(2 * time.Second)
	}
	e.X264Enc, err = gst.NewElementWithProperties("x264enc", x264Props)
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create x264enc element\nerr=%v", err))
		self.Error("Failed to create x264enc element", err)
		return
	}
	e.watchKeyframes(self)

	e.H264RtpPayBin, err = gst.NewElementWithProperties("h264rtppaybin", map[string]interface{}{
		"allow-high": e.usage == UsageScreenshare,
	})
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create h264rtppaybin element\nerr=%v", err))
		self.Error("Failed to create h264rtppaybin element", err)
		return
	}
	if _, err := e.H264RtpPayBin.Connect("max-resolution", func(_ *gst.Element, w, h int) {
		self := gst.ToGstBin(wself.Get())
		if self == nil {
			return
		}
		e := eweak.Value()
		if e == nil {
			return
		}
		w = max(1, min(w, int(e.videoWidth)))
		h = max(1, min(h, int(e.videoHeight)))
		e.bitrateMu.Lock()
		e.limitWidth = uint(w)
		e.limitHeight = uint(h)
		e.applyScale(self)
		e.bitrateMu.Unlock()
	}); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to connect max-resolution signal\nerr=%v", err))
		self.Error("Failed to connect max-resolution signal", err)
	}

	e.PacerQueue, err = gst.NewElementWithProperties("queue", map[string]interface{}{
		"max-size-buffers": uint(0),
		"max-size-bytes":   uint(pacerQueueBytes),
		"max-size-time":    uint64(0),
	})
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create pacer queue element\nerr=%v", err))
		self.Error("Failed to create pacer queue element", err)
		return
	}

	e.Pacer, err = gst.NewElementWithProperties("rtppacer", map[string]interface{}{
		"bitrate":    defaultBitrate * paceFactor,
		"max-spread": uint(e.paceSpread().Milliseconds()),
	})
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create rtppacer element\nerr=%v", err))
		self.Error("Failed to create rtppacer element", err)
		return
	}

	e.RtpCodecFilter, err = gst.NewElementWithProperties("rtpcapscodecfilter", map[string]interface{}{
		"caps": gst.NewCapsFromString("application/x-rtp, media=(string)video, encoding-name=(string)H264"),
	})
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to create RTP codec filter element\nerr=%v", err))
		self.Error("Failed to create RTP codec filter element", err)
		return
	}
	if _, err := e.RtpCodecFilter.GetStaticPad("sink").Connect("notify::caps", func(pad *gst.Pad, _ *glib.ParamSpec) {
		self := gst.ToGstBin(wself.Get())
		if self == nil {
			return
		}
		e := eweak.Value()
		if e == nil {
			return
		}
		caps := pad.CurrentCaps()
		if caps == nil || caps.IsEmpty() {
			return
		}
		s := caps.GetStructureAt(0)
		bitrate := 0
		if v, err := s.GetString("max-br"); err == nil {
			if n, convErr := strconv.Atoi(v); convErr == nil && n > 0 {
				bitrate = n
			}
		}
		if v, err := s.GetString("max-bandwidth"); err == nil {
			if n, convErr := strconv.Atoi(v); convErr == nil && n > 0 && (bitrate == 0 || n < bitrate) {
				bitrate = n
			}
		}
		if bitrate > 0 {
			e.bitrateMu.Lock()
			e.maxBitrate = uint(bitrate)
			e.curBitrate = capsBitrate(uint(bitrate), e.curBitrate, !e.lastBitrateAdjust.IsZero())
			target := e.curBitrate
			e.bitrateMu.Unlock()
			if err := e.X264Enc.SetProperty("bitrate", target); err != nil {
				self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to set x264enc bitrate\nerr=%v", err))
				self.Error("Failed to set x264enc bitrate", err)
			} else {
				self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Updated x264enc bitrate\nbitrate=%d\nsdp_kbps=%d", target, bitrate))
				e.setPacingRate(self, target)
			}
		}
		e.requestEncoderKeyframe(self)
		if e.usage == UsageScreenshare {
			e.scheduleFollowUpKeyframe(wself, eweak)
		}
	}); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to connect notify::caps signal\nerr=%v", err))
		self.Error("Failed to connect notify::caps signal", err)
	}

	if err := self.AddMany(
		e.VideoConvert,
		e.VideoScale,
		e.ScaleFilter,
		e.X264Enc,
		e.H264RtpPayBin,
		e.PacerQueue,
		e.Pacer,
		e.RtpCodecFilter,
	); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to add elements to bin\nerr=%v", err))
		self.Error("Failed to add elements to bin", err)
		return
	}

	if err := gst.ElementLinkMany(
		e.VideoConvert,
		e.VideoScale,
		e.ScaleFilter,
		e.X264Enc,
		e.H264RtpPayBin,
		e.PacerQueue,
		e.Pacer,
		e.RtpCodecFilter,
	); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to link elements\nerr=%v", err))
		self.Error("Failed to link elements", err)
		return
	}

	elemClass := gst.ToElementClass(self.Class())

	ghostSink := gst.NewGhostPadFromTemplate("sink", e.VideoConvert.GetStaticPad("sink"), elemClass.GetPadTemplate("sink"))
	self.AddPad(ghostSink.Pad)

	ghostSrc := gst.NewGhostPadFromTemplate("src", e.RtpCodecFilter.GetStaticPad("src"), elemClass.GetPadTemplate("src"))
	self.AddPad(ghostSrc.Pad)

	ghostSrc.Pad.AddProbe(gst.PadProbeTypeEventUpstream, func(_ *gst.Pad, info *gst.PadProbeInfo) gst.PadProbeReturn {
		ev := info.GetEvent()
		if ev == nil {
			return gst.PadProbeOK
		}
		self := gst.ToGstBin(wself.Get())
		e := eweak.Value()
		if self == nil || e == nil {
			return gst.PadProbeOK
		}
		switch {
		case ev.HasName("vopenia-link-feedback"):
			e.onLinkFeedback(self, ev.GetStructure())
		case ev.HasName("GstForceKeyUnit") && e.keyframeInFlight(time.Now()):
			self.Log(CAT, gst.LevelDebug, "Ignored a device keyframe request sent before the last keyframe could arrive")
			return gst.PadProbeDrop
		}
		return gst.PadProbeOK
	})
}

func (e *VideoH264) SetProperty(instance *glib.Object, id uint, value *glib.Value) {
	self := gst.ToGstBin(instance)
	param := properties[id]
	switch param.Name() {
	case "video-width":
		gv, err := value.GoValue()
		if err != nil {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Error getting video-width property value\nerr=%v", err))
			return
		}
		val, ok := gv.(uint)
		if !ok {
			self.Log(CAT, gst.LevelError, "Invalid type for video-width property")
			return
		}
		if val > 0xFFFF {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Invalid value for video-width property\nvalue=%d", val))
			return
		}
		e.videoWidth = val
	case "video-height":
		gv, err := value.GoValue()
		if err != nil {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Error getting video-height property value\nerr=%v", err))
			return
		}
		val, ok := gv.(uint)
		if !ok {
			self.Log(CAT, gst.LevelError, "Invalid type for video-height property")
			return
		}
		if val > 0xFFFF {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Invalid value for video-height property\nvalue=%d", val))
			return
		}
		e.videoHeight = val
	case "usage":
		gv, err := value.GoValue()
		if err != nil {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Error getting usage property value\nerr=%v", err))
			return
		}
		val, ok := gv.(string)
		if !ok {
			self.Log(CAT, gst.LevelError, "Invalid type for usage property")
			return
		}
		if val == "" {
			return
		}
		if val != "camera" && val != UsageScreenshare {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Invalid value for usage property\nvalue=%s", val))
			return
		}
		e.usage = val
	case "framerate":
		gv, err := value.GoValue()
		if err != nil {
			self.Log(CAT, gst.LevelError, fmt.Sprintf("Error getting framerate property value\nerr=%v", err))
			return
		}
		val, ok := gv.(uint)
		if !ok {
			self.Log(CAT, gst.LevelError, "Invalid type for framerate property")
			return
		}
		e.videoFramerate = val
	}
}

// followUpKeyframeDelay is when the slides encoder sends one more IDR after
// its stream is negotiated.
const followUpKeyframeDelay = 2 * time.Second

// scheduleFollowUpKeyframe requests one IDR followUpKeyframeDelay after the
// slides stream is negotiated, for a device that switches to content late
// (BFCP floor, layout change) without asking for a keyframe.
func (e *VideoH264) scheduleFollowUpKeyframe(wself *glib.WeakRef, eweak weak.Pointer[VideoH264]) {
	time.AfterFunc(followUpKeyframeDelay, func() {
		self := gst.ToGstBin(wself.Get())
		e := eweak.Value()
		if self == nil || e == nil {
			return
		}
		e.requestEncoderKeyframe(self)
	})
}

// watchKeyframes logs every keyframe request reaching x264enc and the size
// of every keyframe it emits.
func (e *VideoH264) watchKeyframes(self *gst.Bin) {
	pad := e.X264Enc.GetStaticPad("src")
	if pad == nil {
		return
	}
	wself := glib.WeakRefInit(self)
	pad.AddProbe(gst.PadProbeTypeEventUpstream, func(_ *gst.Pad, info *gst.PadProbeInfo) gst.PadProbeReturn {
		if ev := info.GetEvent(); ev != nil && ev.HasName("GstForceKeyUnit") {
			if self := gst.ToGstBin(wself.Get()); self != nil {
				self.Log(CAT, gst.LevelInfo, "Keyframe request reached encoder")
			}
		}
		return gst.PadProbeOK
	})
	eweak := weak.Make(e)
	var lastKeyframe time.Time
	pad.AddProbe(gst.PadProbeTypeBuffer, func(_ *gst.Pad, info *gst.PadProbeInfo) gst.PadProbeReturn {
		buf := info.GetBuffer()
		if buf == nil || buf.HasFlags(gst.BufferFlagDeltaUnit) {
			return gst.PadProbeOK
		}
		now := time.Now()
		if e := eweak.Value(); e != nil {
			e.keyframeMu.Lock()
			e.lastKeyframeOut = now
			e.keyframeMu.Unlock()
		}
		var since time.Duration
		if !lastKeyframe.IsZero() {
			since = now.Sub(lastKeyframe)
		}
		lastKeyframe = now
		if self := gst.ToGstBin(wself.Get()); self != nil {
			self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Encoded keyframe\nsize=%d\nsince_ms=%d", buf.GetSize(), since.Milliseconds()))
		}
		return gst.PadProbeOK
	})
}

// keyframeInFlight reports whether the last keyframe left the encoder less
// than the pacing spread, two round trips and keyframeRequestMargin ago.
func (e *VideoH264) keyframeInFlight(now time.Time) bool {
	e.keyframeMu.Lock()
	last := e.lastKeyframeOut
	e.keyframeMu.Unlock()
	if last.IsZero() {
		return false
	}
	rtt := min(time.Duration(e.rttMs.Load())*time.Millisecond, maxKeyframeRequestRTT)
	return now.Sub(last) < e.paceSpread()+2*rtt+keyframeRequestMargin
}

// requestEncoderKeyframe sends an upstream force-key-unit event to x264enc,
// which consumes it without propagating it further upstream. Rate-limited to
// one request per second.
func (e *VideoH264) requestEncoderKeyframe(self *gst.Bin) {
	e.keyframeMu.Lock()
	now := time.Now()
	if !e.lastKeyframeReq.IsZero() && now.Sub(e.lastKeyframeReq) < time.Second {
		e.keyframeMu.Unlock()
		return
	}
	e.lastKeyframeReq = now
	e.keyframeMu.Unlock()

	enc := e.X264Enc
	if enc == nil {
		return
	}
	pad := enc.GetStaticPad("src")
	if pad == nil {
		return
	}
	if !keyframe.ForceKeyUnit(pad) {
		self.Log(CAT, gst.LevelDebug, "Force-key-unit event not handled by encoder")
		return
	}
	self.Log(CAT, gst.LevelInfo, "Requested encoder keyframe (force-key-unit)")
}

func (e *VideoH264) Finalize(instance *glib.Object) {
	self := gst.ToGstBin(instance)
	self.Log(CAT, gst.LevelDebug, "Finalizing VideoH264 element")

	e.VideoConvert = nil
	e.VideoScale = nil
	e.ScaleFilter = nil
	e.X264Enc = nil
	e.H264RtpPayBin = nil
	e.PacerQueue = nil
	e.Pacer = nil
	e.RtpCodecFilter = nil
}

func (e *VideoH264) paceSpread() time.Duration {
	if e.usage == UsageScreenshare {
		return screensharePaceSpread
	}
	return cameraPaceSpread
}

// setPacingRate paces the RTP output at paceFactor times the encoder bitrate.
func (e *VideoH264) setPacingRate(self *gst.Bin, kbps uint) {
	if e.Pacer == nil {
		return
	}
	if err := e.Pacer.SetProperty("bitrate", kbps*paceFactor); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to set pacing rate\nerr=%v", err))
	}
}

func (e *VideoH264) onLinkFeedback(self *gst.Bin, st *gst.Structure) {
	if st == nil {
		return
	}
	tmmbr := structIntField(st, "tmmbr-kbps")
	budget := structIntField(st, "budget-kbps")
	loss := structIntField(st, "fraction-lost")
	rtt := structIntField(st, "rtt-ms")
	if rtt > 0 {
		e.rttMs.Store(int64(rtt))
	}

	e.bitrateMu.Lock()
	defer e.bitrateMu.Unlock()

	if e.maxBitrate == 0 {
		return
	}
	if e.curBitrate == 0 {
		e.curBitrate = e.maxBitrate
	}

	now := time.Now()
	if !e.lastBitrateAdjust.IsZero() && now.Sub(e.lastBitrateAdjust) < 900*time.Millisecond {
		return
	}
	e.lastBitrateAdjust = now

	budgetRestored := budget > 0 && e.lastBudget > 0 && uint(budget) > e.lastBudget
	if budget > 0 {
		e.lastBudget = uint(budget)
	}

	const floor = uint(300)
	ceiling := e.maxBitrate
	if tmmbr > 0 && uint(tmmbr) < ceiling {
		ceiling = uint(tmmbr)
	}
	if budget > 0 && uint(budget) < ceiling {
		ceiling = uint(budget)
	}

	const rttHigh = 500
	target := e.curBitrate
	switch {
	case loss > 5 || rtt > rttHigh:
		target = target * 85 / 100
	case budgetRestored:
		// Our own split gave the budget back: the link carried that rate
		// before, so take it back at once.
		target = ceiling
	default:
		// Clean link: climb by 5% or a quarter of the headroom, whichever
		// is larger, so a released budget is reclaimed within seconds.
		step := target * 5 / 100
		if ceiling > target && (ceiling-target)/4 > step {
			step = (ceiling - target) / 4
		}
		target += step
	}
	if target > ceiling {
		target = ceiling
	}
	// The floor never overrides a smaller ceiling (tight session budgets).
	minRate := min(floor, ceiling)
	if minRate < 64 {
		minRate = 64
	}
	if target < minRate {
		target = minRate
	}

	e.adjustScale(self, now, target, ceiling)

	if target == e.curBitrate {
		return
	}

	e.curBitrate = target
	if err := e.X264Enc.SetProperty("bitrate", target); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to set adaptive x264enc bitrate\nerr=%v", err))
		return
	}
	e.setPacingRate(self, target)
	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Updated x264enc bitrate (adaptive)\nbitrate=%d\nceiling=%d\ntmmbr_kbps=%d\nbudget_kbps=%d\nfraction_lost=%d\nrtt_ms=%d\nbudget_restored=%t", target, ceiling, tmmbr, budget, loss, rtt, budgetRestored))
	if budgetRestored {
		e.requestEncoderKeyframe(self)
	}
}

func capsBitrate(sdpKbps, curKbps uint, adapted bool) uint {
	if adapted && curKbps > 0 && curKbps < sdpKbps {
		return curKbps
	}
	return sdpKbps
}

const (
	scaleDownAfter = 5 * time.Second
	scaleUpAfter   = 15 * time.Second
)

// adjustScale steps the output resolution one level down when the adaptive
// bitrate stays under 40% of the ceiling, and back up when it stays at or
// above 80%. Called with bitrateMu held.
func (e *VideoH264) adjustScale(self *gst.Bin, now time.Time, target, ceiling uint) {
	switch {
	case target*100 < ceiling*40:
		e.highSince = time.Time{}
		if e.lowSince.IsZero() {
			e.lowSince = now
			return
		}
		if now.Sub(e.lowSince) >= scaleDownAfter && e.scaleLevel < 2 {
			e.scaleLevel++
			e.lowSince = time.Time{}
			e.applyScale(self)
		}
	case target*100 >= ceiling*80:
		e.lowSince = time.Time{}
		if e.highSince.IsZero() {
			e.highSince = now
			return
		}
		if now.Sub(e.highSince) >= scaleUpAfter && e.scaleLevel > 0 {
			e.scaleLevel--
			e.highSince = time.Time{}
			e.applyScale(self)
		}
	default:
		e.lowSince = time.Time{}
		e.highSince = time.Time{}
	}
}

// applyScale sets the ScaleFilter to the level-limited resolution. Called
// with bitrateMu held.
func (e *VideoH264) applyScale(self *gst.Bin) {
	if e.ScaleFilter == nil {
		return
	}
	w, h := e.limitWidth, e.limitHeight
	switch e.scaleLevel {
	case 1:
		w, h = w*2/3, h*2/3
	case 2:
		w, h = w/2, h/2
	}
	w &^= 1
	h &^= 1
	if w < 160 || h < 90 {
		w, h = 160, 90
	}
	if err := e.ScaleFilter.SetProperty("caps", scaleCaps(w, h)); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to set scale filter caps\nerr=%v", err))
		return
	}
	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Updated encoder scale\nlevel=%d\nwidth=%d\nheight=%d", e.scaleLevel, w, h))
}

// scaleCaps bounds the encoder input to maxWidth x maxHeight with even
// dimensions only: x264enc refuses odd ones, which a screenshare sent at its
// native size can have.
func scaleCaps(maxWidth, maxHeight uint) *gst.Caps {
	return gst.NewCapsFromString(fmt.Sprintf("video/x-raw,width=[2,%d,2],height=[2,%d,2],format=I420", max(2, maxWidth&^1), max(2, maxHeight&^1)))
}

func structIntField(st *gst.Structure, key string) int {
	v, err := st.GetValue(key)
	if err != nil {
		return 0
	}
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case uint:
		return int(n)
	case uint32:
		return int(n)
	default:
		return 0
	}
}
