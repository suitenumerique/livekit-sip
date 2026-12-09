package livekitcompositor

import (
	_ "embed"
	"errors"
	"fmt"
	"image"
	"math"
	"sync/atomic"
	"time"
	"weak"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/livekitbin/livekittracks"
	"github.com/samber/lo"
	"github.com/vopenia-io/go-pangocairo/cairo"
	"github.com/vopenia-io/go-pangocairo/pango"
)

type LivekitCompositorCamera struct {
	ticker *time.Ticker

	Compositor *gst.Element
	Overlay    *gst.Element
	Filter     *gst.Element

	// KeepalivePad is never linked: it keeps the compositor from resetting its
	// output timeline when the last participant pad is released.
	KeepalivePad *gst.Pad

	overlayCache atomic.Pointer[overlayCache]

	// Pango objects reused across draw callbacks (single streaming thread).
	pangoLayout *pango.Layout
	pangoBold   *pango.FontDescription
	pangoSans   *pango.FontDescription

	screenRaster *screenRaster
	screenShown  *Screen
	screenAlone  *Screen
}

func (e *LivekitCompositor) initCamera(self *gst.Bin) error {
	if e.LivekitCompositorCamera != nil {
		return nil
	}

	// Camera with its ticker and a first overlay cache.
	e.LivekitCompositorCamera = &LivekitCompositorCamera{
		ticker: time.NewTicker(100 * time.Millisecond),
	}
	e.refreshOverlayCache()

	eweak := weak.Make(e)
	wself := glib.WeakRefInit(self)
	var err error

	e.LivekitCompositorCamera.Compositor, err = gst.NewElementWithProperties("compositor", map[string]interface{}{
		"force-live":           true,
		"ignore-inactive-pads": true,
		"background":           int(1), // black
	})
	if err != nil {
		return err
	}

	e.LivekitCompositorCamera.Overlay, err = gst.NewElementWithProperties("cairooverlay", map[string]interface{}{})
	if err != nil {
		return err
	}
	e.LivekitCompositorCamera.Overlay.Connect("draw", func(overlay *gst.Element, cr *cairo.Context, timestamp gst.ClockTime) {
		e := eweak.Value()
		self := gst.ToGstBin(wself.Get())
		if e == nil || self == nil {
			return
		}

		e.cameraOverlayDrawCallback(self, overlay, cr, timestamp)
	})

	e.LivekitCompositorCamera.Filter, err = gst.NewElementWithProperties("capsfilter", map[string]interface{}{
		"caps": gst.NewCapsFromString(fmt.Sprintf("video/x-raw, format=BGRx, colorimetry=sRGB, width=%d, height=%d, framerate=%d/1", e.videoWidth, e.videoHeight, e.videoFramerate)),
	})
	if err != nil {
		return err
	}

	if err := self.AddMany(
		e.LivekitCompositorCamera.Compositor,
		e.LivekitCompositorCamera.Overlay,
		e.LivekitCompositorCamera.Filter); err != nil {
		return err
	}

	if err := gst.ElementLinkMany(
		e.LivekitCompositorCamera.Compositor,
		e.LivekitCompositorCamera.Overlay,
		e.LivekitCompositorCamera.Filter); err != nil {
		return err
	}

	class := gst.ToElementClass(self.Class())
	gpad := gst.NewGhostPadFromTemplate(fmt.Sprintf("src_%d", livekit.TrackSource_CAMERA), e.LivekitCompositorCamera.Filter.GetStaticPad("src"), class.GetPadTemplate("src_%u"))
	if gpad == nil {
		return fmt.Errorf("failed to create ghost pad for camera source")
	}
	if !gpad.SetActive(true) {
		return fmt.Errorf("failed to activate ghost pad for camera source")
	}
	if !self.AddPad(gpad.Pad) {
		return fmt.Errorf("failed to add ghost pad for camera source to bin")
	}

	e.LivekitCompositorCamera.KeepalivePad = e.LivekitCompositorCamera.Compositor.GetRequestPad("sink_0")
	if e.LivekitCompositorCamera.KeepalivePad == nil {
		return fmt.Errorf("failed to request keepalive sink pad from compositor")
	}

	// Downstream elements first.
	if !e.LivekitCompositorCamera.Filter.SyncStateWithParent() {
		self.Log(CAT, gst.LevelWarning, "Failed to sync state of filter with parent")
	}
	if !e.LivekitCompositorCamera.Overlay.SyncStateWithParent() {
		self.Log(CAT, gst.LevelWarning, "Failed to sync state of overlay with parent")
	}
	if !e.LivekitCompositorCamera.Compositor.SyncStateWithParent() {
		self.Log(CAT, gst.LevelWarning, "Failed to sync state of compositor with parent")
	}

	ticker := e.LivekitCompositorCamera.ticker
	go func() {
		for {
			select {
			case <-e.ctx.Done():
				return
			case <-ticker.C:
				e := eweak.Value()
				if e == nil {
					return
				}
				e.mu.Lock()
				e.refreshOverlayCache()
				e.mu.Unlock()
			}
		}
	}()

	return nil
}

func (e *LivekitCompositor) requestNewCameraSinkPad(self *gst.Bin, templ *gst.PadTemplate, name string) *gst.Pad {
	if err := e.initCamera(self); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to initialize camera compositor\nerr=%v", err))
		return nil
	}

	var session, ssrc, pt int
	if _, err := fmt.Sscanf(name, "sink_%d_%d_%d", &session, &ssrc, &pt); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Invalid pad name\nname=%s", name))
		return nil
	}

	if e.LivekitCompositorCamera.Compositor.GetStaticPad(fmt.Sprintf("sink_%d", ssrc)) != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Sink pad for SSRC already exists, cannot create another one\nssrc=%d", ssrc))
		return nil
	}

	sink := e.LivekitCompositorCamera.Compositor.GetRequestPad(fmt.Sprintf("sink_%d", ssrc))
	if sink == nil {
		self.Log(CAT, gst.LevelError, "Failed to request new sink pad from patchbay")
		return nil
	}

	if err := errors.Join(
		sink.SetProperty("xpos", int(0)),
		sink.SetProperty("ypos", int(0)),
		sink.SetProperty("width", int(e.videoWidth)),
		sink.SetProperty("height", int(e.videoHeight)),
		sink.SetProperty("max-last-buffer-repeat", uint64(math.MaxUint64)),
		sink.SetProperty("repeat-after-eos", true),
		sink.SetProperty("sizing-policy", int(1)), // keep-aspect-ratio
		sink.SetProperty("alpha", float64(0)),
		sink.SetProperty("zorder", uint(1)),
	); err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Failed to set position and size for camera sink pad\nerr=%v", err))
		return nil
	}

	gpad := gst.NewGhostPadFromTemplate(name, sink, templ)
	if gpad == nil {
		self.Log(CAT, gst.LevelError, "Failed to create ghost pad for camera sink")
		return nil
	}

	if !gpad.SetActive(true) {
		self.Log(CAT, gst.LevelError, "Failed to activate ghost pad for camera sink")
		return nil
	}
	if !self.AddPad(gpad.Pad) {
		self.Log(CAT, gst.LevelError, "Failed to add ghost pad for camera sink to bin")
		return nil
	}

	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Created new camera sink pad\npad=%s", gpad.GetName()))

	e.refreshOverlayCache()

	return gpad.Pad
}

func (e *LivekitCompositor) releaseCameraSinkPad(self *gst.Bin, gpad *gst.GhostPad) {
	if e.LivekitCompositorCamera == nil {
		self.Log(CAT, gst.LevelWarning, "Attempted to release camera sink pad but camera compositor is not initialized")
		return
	}

	target := gpad.GetTarget()
	if target == nil {
		self.Log(CAT, gst.LevelWarning, "Attempted to release camera sink pad but it has no target")
		return
	}

	if info, err := livekittracks.PadGetTrackSourceInfo(target); err == nil {
		_, ok := e.tracks[info.Source][info.ParticipantSID]
		if ok {
			delete(e.tracks[info.Source], info.ParticipantSID)
		}
	}

	e.LivekitCompositorCamera.Compositor.ReleaseRequestPad(target)

	if !self.RemovePad(gpad.Pad) {
		self.Log(CAT, gst.LevelWarning, "Failed to remove ghost pad for camera sink from bin")
		return
	}

	self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Released camera sink pad\npad=%s", gpad.GetName()))

	e.refreshOverlayCache()

	e.cleanupCamera(self)
}

func (e *LivekitCompositor) findPadForParticipant(self *gst.Bin, sid string, kind livekit.TrackSource) (*gst.Pad, livekittracks.TrackSourceInfo, bool) {
	if info, ok := e.tracks[kind][sid]; ok {
		pname := fmt.Sprintf("sink_%d_%d_%d", kind, info.SSRC, info.PT)
		if pad := self.GetStaticPad(pname); pad != nil {
			return pad, info, true
		}
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("No pad for stored track source info, rescanning sink pads\nsid=%s\nsource=%s\nexpected_pad=%s", sid, kind.String(), pname))
	}

	pads, err := self.GetSinkPads()
	if err != nil {
		return nil, livekittracks.TrackSourceInfo{}, false
	}
	for _, pad := range pads {
		var s, ssrc, pt int
		if _, scanErr := fmt.Sscanf(pad.GetName(), "sink_%d_%d_%d", &s, &ssrc, &pt); scanErr != nil {
			continue
		}
		if livekit.TrackSource(s) != kind {
			continue
		}
		info, infoErr := livekittracks.PadGetTrackSourceInfo(pad)
		if infoErr != nil || info.ParticipantSID != sid {
			continue
		}
		e.tracks[kind][sid] = info
		return pad, info, true
	}

	return nil, livekittracks.TrackSourceInfo{}, false
}

func (e *LivekitCompositor) applyCameraLayout(self *gst.Bin, layout []string) {
	if e.LivekitCompositorCamera == nil || len(layout) == 0 {
		return
	}

	type PadInfo struct {
		pad  *gst.Pad
		info livekittracks.TrackSourceInfo
	}

	for _, participantSID := range e.currentLayout {
		pad, _, ok := e.findPadForParticipant(self, participantSID, livekit.TrackSource_CAMERA)
		if !ok {
			continue
		}

		if !lo.Contains(layout, participantSID) {
			self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Participant SID is in current layout but not in new layout, hiding camera track\nsid=%s", participantSID))
			e.hideCameraTrack(self, pad)
			continue
		}
	}

	for i, participantSID := range layout {
		pad, _, ok := e.findPadForParticipant(self, participantSID, livekit.TrackSource_CAMERA)
		if !ok {
			self.Log(CAT, gst.LevelDebug, fmt.Sprintf("No camera pad found for participant SID, skipping layout for this participant\nsid=%s", participantSID))
			continue
		}

		if err := e.cameraPadSetPosSize(pad, i, len(layout)); err != nil {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set position and size for camera pad for participant SID\nsid=%s\nerr=%v", participantSID, err))
			continue
		}

		self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Activated camera path for participant SID at layout position\nsid=%s\nposition=%d", participantSID, i))

		e.refreshOverlayCache()
	}
}

func (e *LivekitCompositor) hideCameraTrack(self *gst.Bin, pad *gst.Pad) {
	gpad := pad.AsGhostPad()
	if gpad == nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to cast pad to ghost pad when hiding camera track\npad=%s", pad.GetName()))
		return
	}
	target := gpad.GetTarget()
	if target == nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to get target pad for ghost pad when hiding camera track\npad=%s", gpad.GetName()))
		return
	}

	if err := target.SetProperty("alpha", float64(0)); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set alpha property to 0 for pad when hiding camera track\npad=%s\nerr=%v", target.GetName(), err))
	}
}

const (
	cameraTileGap     = 8
	cameraBorderWidth = 3
)

func cameraComputeSize(videoWidth, videoHeight int, idx int, nTrack int) (width, height, x, y int) {
	if nTrack <= 1 {
		return videoWidth, videoHeight, 0, 0
	}

	cols := int(math.Ceil(math.Sqrt(float64(nTrack))))
	rows := int(math.Ceil(float64(nTrack) / float64(cols)))

	width = (videoWidth - (cols-1)*cameraTileGap) / cols
	height = (videoHeight - (rows-1)*cameraTileGap) / rows
	if width*9 > height*16 {
		width = height * 16 / 9
	} else {
		height = width * 9 / 16
	}

	x = (videoWidth-cols*width-(cols-1)*cameraTileGap)/2 + (idx%cols)*(width+cameraTileGap)
	y = (videoHeight-rows*height-(rows-1)*cameraTileGap)/2 + (idx/cols)*(height+cameraTileGap)

	return
}

func cameraTileRect(videoWidth, videoHeight, idx, nTrack int) image.Rectangle {
	w, h, x, y := cameraComputeSize(videoWidth, videoHeight, idx, nTrack)
	return image.Rect(x, y, x+w, y+h)
}

type cameraFrame struct {
	width, height int
	parN, parD    int
}

func cameraVideoRect(tile image.Rectangle, f cameraFrame) image.Rectangle {
	// Same arithmetic as the compositor keep-aspect-ratio sizing policy.
	padW, padH := tile.Dx(), tile.Dy()
	darN, darD := int64(f.width)*int64(f.parN), int64(f.height)*int64(f.parD)
	if darN <= 0 || darD <= 0 || padW <= 0 || padH <= 0 {
		return image.Rectangle{}
	}
	if darN*int64(padH) == int64(padW)*darD {
		return tile
	}
	srcH := int(int64(padW) * darD / darN)
	if srcH == 0 {
		return image.Rectangle{}
	}
	srcRatio := float64(padW) / float64(srcH)
	dstRatio := float64(padW) / float64(padH)
	w, h := padW, padH
	switch {
	case srcRatio > dstRatio:
		h = int(float64(padW) / srcRatio)
	case srcRatio < dstRatio:
		w = int(float64(padH) * srcRatio)
	}
	x := tile.Min.X + (padW-w)/2
	y := tile.Min.Y + (padH-h)/2
	return image.Rect(x, y, x+w, y+h)
}

func (c *LivekitCompositorCamera) cameraFrameOf(ssrc uint) cameraFrame {
	if c.Compositor == nil {
		return cameraFrame{}
	}
	pad := c.Compositor.GetStaticPad(fmt.Sprintf("sink_%d", ssrc))
	if pad == nil {
		return cameraFrame{}
	}
	caps := pad.CurrentCaps()
	if caps == nil || caps.IsEmpty() {
		return cameraFrame{}
	}
	s := caps.GetStructureAt(0)
	width, errW := s.GetInt("width")
	height, errH := s.GetInt("height")
	if errW != nil || errH != nil || width <= 0 || height <= 0 {
		return cameraFrame{}
	}
	parN, parD, err := s.GetFraction("pixel-aspect-ratio")
	if err != nil || parN <= 0 || parD <= 0 {
		parN, parD = 1, 1
	}
	return cameraFrame{width: width, height: height, parN: parN, parD: parD}
}

func cameraDecoration(videoWidth, videoHeight int, infos []participantOverlayInfo) (background, borders []image.Rectangle) {
	n := len(infos)
	if n == 0 {
		return nil, nil
	}
	covered := make([]image.Rectangle, 0, n)
	for idx, info := range infos {
		tile := cameraTileRect(videoWidth, videoHeight, idx, n)
		switch {
		case info.noCamera:
			covered = append(covered, tile)
		case info.frame.width > 0:
			covered = append(covered, cameraVideoRect(tile, info.frame))
		}
		if n > 1 && info.audioLevel > 0 {
			borders = append(borders, subtractRects(tile, []image.Rectangle{tile.Inset(cameraBorderWidth)})...)
		}
	}
	return subtractRects(image.Rect(0, 0, videoWidth, videoHeight), covered), borders
}

func subtractRects(area image.Rectangle, holes []image.Rectangle) []image.Rectangle {
	out := []image.Rectangle{area}
	for _, hole := range holes {
		next := make([]image.Rectangle, 0, len(out)+3)
		for _, r := range out {
			in := r.Intersect(hole)
			if in.Empty() {
				next = append(next, r)
				continue
			}
			if in.Min.Y > r.Min.Y {
				next = append(next, image.Rect(r.Min.X, r.Min.Y, r.Max.X, in.Min.Y))
			}
			if in.Max.Y < r.Max.Y {
				next = append(next, image.Rect(r.Min.X, in.Max.Y, r.Max.X, r.Max.Y))
			}
			if in.Min.X > r.Min.X {
				next = append(next, image.Rect(r.Min.X, in.Min.Y, in.Min.X, in.Max.Y))
			}
			if in.Max.X < r.Max.X {
				next = append(next, image.Rect(in.Max.X, in.Min.Y, r.Max.X, in.Max.Y))
			}
		}
		out = next
	}
	return out
}

// CameraTileVideoSize returns the 16:9 video area of one tile when nTrack
// tiles share the composite.
func CameraTileVideoSize(videoWidth, videoHeight, nTrack int) (width, height int) {
	if nTrack < 1 {
		nTrack = 1
	}
	width, height, _, _ = cameraComputeSize(videoWidth, videoHeight, 0, nTrack)
	if width*9 > height*16 {
		width = height * 16 / 9
	} else {
		height = width * 9 / 16
	}
	return
}

func (e *LivekitCompositor) cameraPadSetPosSize(pad *gst.Pad, idx int, nTrack int) error {
	gpad := pad.AsGhostPad()
	if gpad == nil {
		return fmt.Errorf("failed to cast pad %s to ghost pad when setting position and size for camera track", pad.GetName())
	}
	target := gpad.GetTarget()
	if target == nil {
		return fmt.Errorf("failed to get target pad for ghost pad %s when setting position and size for camera track", gpad.GetName())
	}

	width, height, x, y := cameraComputeSize(int(e.videoWidth), int(e.videoHeight), idx, nTrack)

	// A width or height write makes the compositor rebuild the pad converter.
	err := errors.Join(
		setPadPropertyIfChanged(target, "xpos", x),
		setPadPropertyIfChanged(target, "ypos", y),
		setPadPropertyIfChanged(target, "width", int(width)),
		setPadPropertyIfChanged(target, "height", int(height)),
		setPadPropertyIfChanged(target, "alpha", float64(1)),
	)

	if err != nil {
		return fmt.Errorf("failed to set position and size for camera pad: %w", err)
	}
	return nil
}

func setPadPropertyIfChanged[T comparable](pad *gst.Pad, name string, want T) error {
	if cur, err := pad.GetProperty(name); err == nil {
		if v, ok := cur.(T); ok && v == want {
			return nil
		}
	}
	return pad.SetProperty(name, want)
}

func (e *LivekitCompositor) cleanupCamera(self *gst.Bin) {
	if e.LivekitCompositorCamera == nil {
		return
	}

	if self.GetCurrentState() == gst.StatePlaying {
		return
	}

	sinks, err := e.LivekitCompositorCamera.Compositor.GetSinkPads()
	if err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to get sink pads while handling pad-removed signal\nerr=%v", err))
		return
	}
	if len(sinks) > 2 {
		return
	}

	if err := e.LivekitCompositorCamera.Compositor.SetState(gst.StateNull); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set camera compositor state to null during cleanup\nerr=%v", err))
	}
	if err := e.LivekitCompositorCamera.Overlay.SetState(gst.StateNull); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set camera overlay state to null during cleanup\nerr=%v", err))
	}
	if err := e.LivekitCompositorCamera.Filter.SetState(gst.StateNull); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set camera filter state to null during cleanup\nerr=%v", err))
	}
	if err := self.RemoveMany(
		e.LivekitCompositorCamera.Compositor,
		e.LivekitCompositorCamera.Overlay,
		e.LivekitCompositorCamera.Filter); err != nil {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to remove camera compositor and filter from bin during cleanup\nerr=%v", err))
	}

	if pad := self.GetStaticPad(fmt.Sprintf("src_%d", livekit.TrackSource_CAMERA)); pad != nil {
		if !self.RemovePad(pad) {
			self.Log(CAT, gst.LevelWarning, "Failed to remove ghost pad for camera source from bin during cleanup")
		}
	}

	e.LivekitCompositorCamera.ticker.Stop()
	e.LivekitCompositorCamera.releaseScreenRaster()
	e.LivekitCompositorCamera.releasePango()

	e.LivekitCompositorCamera = nil
	self.Log(CAT, gst.LevelInfo, "Cleaned up camera compositor")
}
