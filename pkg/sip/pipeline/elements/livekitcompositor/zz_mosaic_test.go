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

package livekitcompositor

import (
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"github.com/go-gst/go-gst/gst"
	"github.com/vopenia-io/go-pangocairo/cairo"
)

const (
	mosaicGreen = 0x00C800
	mosaicRed   = 0xC80000
	mosaicBlue  = 0x0000C8
)

var (
	frameWide     = cameraFrame{width: 640, height: 360, parN: 1, parD: 1}
	frameFourBy3  = cameraFrame{width: 640, height: 480, parN: 1, parD: 1}
	framePortrait = cameraFrame{width: 360, height: 640, parN: 1, parD: 1}
	frameSquare   = cameraFrame{width: 480, height: 480, parN: 1, parD: 1}
)

func tilesOf(w, h, n int) []image.Rectangle {
	tiles := make([]image.Rectangle, n)
	for i := range tiles {
		tiles[i] = cameraTileRect(w, h, i, n)
	}
	return tiles
}

func TestMosaic_SingleTileIsTheWholeFrame(t *testing.T) {
	for _, size := range [][2]int{{1280, 720}, {1920, 1080}, {720, 404}, {640, 360}} {
		if got, want := cameraTileRect(size[0], size[1], 0, 1), image.Rect(0, 0, size[0], size[1]); got != want {
			t.Errorf("%dx%d: tile %v, want %v", size[0], size[1], got, want)
		}
	}
}

func TestMosaic_TilesAt720p(t *testing.T) {
	want := map[int][]image.Rectangle{
		2: {image.Rect(0, 181, 636, 538), image.Rect(644, 181, 1280, 538)},
		3: {image.Rect(4, 0, 636, 356), image.Rect(644, 0, 1276, 356), image.Rect(4, 364, 636, 720)},
		4: {image.Rect(4, 0, 636, 356), image.Rect(644, 0, 1276, 356), image.Rect(4, 364, 636, 720), image.Rect(644, 364, 1276, 720)},
		6: {
			image.Rect(0, 120, 421, 356), image.Rect(429, 120, 850, 356), image.Rect(858, 120, 1279, 356),
			image.Rect(0, 364, 421, 600), image.Rect(429, 364, 850, 600), image.Rect(858, 364, 1279, 600),
		},
	}
	for n, tiles := range want {
		if got := tilesOf(1280, 720, n); !slices.Equal(got, tiles) {
			t.Errorf("%d tiles: %v, want %v", n, got, tiles)
		}
	}
}

func TestMosaic_GridKeepsOneGapAndTheTileRatio(t *testing.T) {
	for _, size := range [][2]int{{1280, 720}, {1920, 1080}, {1024, 576}, {720, 404}, {640, 360}, {352, 198}} {
		w, h := size[0], size[1]
		for n := 2; n <= 6; n++ {
			tiles := tilesOf(w, h, n)
			cols := int(math.Ceil(math.Sqrt(float64(n))))
			rows := (n + cols - 1) / cols
			tw, th := tiles[0].Dx(), tiles[0].Dy()
			if d := tw*9 - th*16; d <= -16 || d >= 16 {
				t.Errorf("%dx%d, %d tiles: %dx%d is not 16:9", w, h, n, tw, th)
			}
			for i, tile := range tiles {
				if tile.Dx() != tw || tile.Dy() != th || !tile.In(image.Rect(0, 0, w, h)) {
					t.Errorf("%dx%d, %d tiles: tile %d is %v", w, h, n, i, tile)
				}
				if i%cols > 0 && tile.Min.X-tiles[i-1].Max.X != cameraTileGap {
					t.Errorf("%dx%d, %d tiles: gap %d before tile %d", w, h, n, tile.Min.X-tiles[i-1].Max.X, i)
				}
				if i >= cols && tile.Min.Y-tiles[i-cols].Max.Y != cameraTileGap {
					t.Errorf("%dx%d, %d tiles: gap %d above tile %d", w, h, n, tile.Min.Y-tiles[i-cols].Max.Y, i)
				}
			}
			spareX := w - cols*tw - (cols-1)*cameraTileGap
			spareY := h - rows*th - (rows-1)*cameraTileGap
			if min(spareX, spareY) >= max(cols, rows) {
				t.Errorf("%dx%d, %d tiles: %d and %d px left, the grid does not reach the frame edges", w, h, n, spareX, spareY)
			}
			if tiles[0].Min.X != spareX/2 || tiles[0].Min.Y != spareY/2 {
				t.Errorf("%dx%d, %d tiles: grid at %v is not centered", w, h, n, tiles[0].Min)
			}
		}
	}
}

func TestMosaic_VideoRectFollowsTheCompositor(t *testing.T) {
	cases := []struct {
		tile  image.Rectangle
		frame cameraFrame
		want  image.Rectangle
	}{
		{image.Rect(0, 181, 636, 538), frameWide, image.Rect(0, 181, 636, 538)},
		{image.Rect(644, 181, 1280, 538), frameFourBy3, image.Rect(724, 181, 1200, 538)},
		{image.Rect(4, 0, 636, 356), frameWide, image.Rect(4, 0, 636, 355)},
		{image.Rect(4, 364, 636, 720), framePortrait, image.Rect(220, 364, 420, 720)},
		{image.Rect(0, 364, 421, 600), frameSquare, image.Rect(92, 364, 328, 600)},
		{image.Rect(0, 0, 1280, 720), framePortrait, image.Rect(437, 0, 842, 720)},
		{image.Rect(0, 0, 720, 404), cameraFrame{width: 1280, height: 720, parN: 1, parD: 1}, image.Rect(1, 0, 719, 404)},
		{image.Rect(0, 0, 1280, 720), cameraFrame{width: 720, height: 576, parN: 64, parD: 45}, image.Rect(0, 0, 1280, 720)},
	}
	for _, c := range cases {
		if got := cameraVideoRect(c.tile, c.frame); got != c.want {
			t.Errorf("%+v in %v: %v, want %v", c.frame, c.tile, got, c.want)
		}
	}
}

func TestMosaic_BackgroundCoversAllButTheVideo(t *testing.T) {
	frames := []cameraFrame{frameWide, frameFourBy3, framePortrait, {}, {}, frameSquare}
	for _, size := range [][2]int{{1280, 720}, {720, 404}} {
		w, h := size[0], size[1]
		for n := 1; n <= 6; n++ {
			infos := make([]participantOverlayInfo, n)
			for i := range infos {
				infos[i].frame = frames[i]
			}
			if n >= 5 {
				infos[4].noCamera = true
			}
			background, _ := cameraDecoration(w, h, infos)

			var covered []image.Rectangle
			for i, info := range infos {
				tile := cameraTileRect(w, h, i, n)
				switch {
				case info.noCamera:
					covered = append(covered, tile)
				case info.frame.width > 0:
					covered = append(covered, cameraVideoRect(tile, info.frame))
				}
			}
			area := 0
			for _, c := range covered {
				area += c.Dx() * c.Dy()
			}
			for i, r := range background {
				area += r.Dx() * r.Dy()
				if r.Empty() || !r.In(image.Rect(0, 0, w, h)) {
					t.Errorf("%dx%d, %d tiles: background piece %v", w, h, n, r)
				}
				for _, o := range background[i+1:] {
					if r.Overlaps(o) {
						t.Errorf("%dx%d, %d tiles: background pieces %v and %v overlap", w, h, n, r, o)
					}
				}
				for _, c := range covered {
					if r.Overlaps(c) {
						t.Errorf("%dx%d, %d tiles: background %v paints over %v", w, h, n, r, c)
					}
				}
			}
			if area != w*h {
				t.Errorf("%dx%d, %d tiles: video and background cover %d px, want %d", w, h, n, area, w*h)
			}
		}
	}

	if background, _ := cameraDecoration(1280, 720, []participantOverlayInfo{{frame: frameWide}}); len(background) != 0 {
		t.Errorf("a single 16:9 camera gets a background: %v", background)
	}
}

func TestMosaic_SpeakerBorderIsInsideAndFixed(t *testing.T) {
	speaking := participantOverlayInfo{audioLevel: 0.05, frame: frameWide}
	quiet := participantOverlayInfo{frame: frameWide}

	if _, borders := cameraDecoration(1280, 720, []participantOverlayInfo{speaking}); len(borders) != 0 {
		t.Errorf("a single tile gets a speaker border: %v", borders)
	}

	_, borders := cameraDecoration(1280, 720, []participantOverlayInfo{quiet, speaking})
	tile := cameraTileRect(1280, 720, 1, 2)
	inner := tile.Inset(cameraBorderWidth)
	area := 0
	for _, r := range borders {
		if !r.In(tile) || r.Overlaps(inner) {
			t.Errorf("border piece %v outside the band %d px inside %v", r, cameraBorderWidth, tile)
		}
		area += r.Dx() * r.Dy()
	}
	if want := tile.Dx()*tile.Dy() - inner.Dx()*inner.Dy(); area != want {
		t.Errorf("border covers %d px, want %d", area, want)
	}

	loud := speaking
	loud.audioLevel = 1
	if _, loudBorders := cameraDecoration(1280, 720, []participantOverlayInfo{quiet, loud}); !slices.Equal(borders, loudBorders) {
		t.Errorf("the border follows the audio level: %v then %v", borders, loudBorders)
	}
}

func drawMosaic(t *testing.T, w, h int, infos []participantOverlayInfo, colors []uint32) *cairo.Surface {
	t.Helper()
	registerFonts()
	e := &LivekitCompositor{videoWidth: uint(w), videoHeight: uint(h), lang: "fr"}
	e.LivekitCompositorCamera = &LivekitCompositorCamera{}
	t.Cleanup(e.LivekitCompositorCamera.releasePango)
	cache := &overlayCache{infos: infos, vW: w, vH: h, nTracks: len(infos), ParticipantCount: len(infos)}
	cache.background, cache.borders = cameraDecoration(w, h, infos)
	e.LivekitCompositorCamera.overlayCache.Store(cache)

	surface := cairo.CreateImageSurface(cairo.FORMAT_RGB24, w, h)
	cr := cairo.Create(surface)
	cr.SetSourceRGB(0, 0, 0)
	cr.Paint()
	for i, info := range infos {
		if info.frame.width == 0 {
			continue
		}
		video := cameraVideoRect(cameraTileRect(w, h, i, len(infos)), info.frame)
		fillRects(cr, []image.Rectangle{video}, hexRGB(colors[i]))
	}

	e.cameraOverlayDrawCallback(gst.NewBin("mosaic-test"), nil, cr, 0)
	if status := cr.Status(); status != cairo.STATUS_SUCCESS {
		t.Fatalf("cairo status %v", status)
	}
	surface.Flush()
	return surface
}

func blackPixels(surf *cairo.Surface) int {
	w, h := surf.GetWidth(), surf.GetHeight()
	stride := cairo.FormatStrideForWidth(cairo.FORMAT_RGB24, w)
	data := unsafe.Slice((*byte)(surf.GetData()), stride*h)
	n := 0
	for y := range h {
		for x := range w {
			i := y*stride + x*4
			if data[i] == 0 && data[i+1] == 0 && data[i+2] == 0 {
				n++
			}
		}
	}
	return n
}

func TestMosaic_DrawSingleCameraEdgeToEdge(t *testing.T) {
	surf := drawMosaic(t, 1280, 720, []participantOverlayInfo{{name: "Alice", audioLevel: 0.5, frame: frameWide}}, []uint32{mosaicGreen})
	for _, p := range [][2]int{{0, 0}, {1, 360}, {640, 1}, {1279, 719}, {1278, 360}} {
		if !colorIs(surf, p[0], p[1], mosaicGreen, 0) {
			r, g, b := pixel(surf, p[0], p[1])
			t.Errorf("(%d,%d) is %02x%02x%02x, want the camera edge to edge", p[0], p[1], r, g, b)
		}
	}
	if n := blackPixels(surf); n != 0 {
		t.Errorf("%d black pixels", n)
	}

	portrait := drawMosaic(t, 1280, 720, []participantOverlayInfo{{name: "Alice", frame: framePortrait}}, []uint32{mosaicBlue})
	if !colorIs(portrait, 100, 360, 0x181B24, 0) || !colorIs(portrait, 1200, 10, 0x181B24, 0) {
		t.Error("the bands beside a portrait camera are not the background color")
	}
	if !colorIs(portrait, 640, 360, mosaicBlue, 0) {
		t.Error("the portrait camera is hidden")
	}
	if n := blackPixels(portrait); n != 0 {
		t.Errorf("%d black pixels beside a portrait camera", n)
	}
}

func TestMosaic_DrawGapsBandsAndSpeakerBorder(t *testing.T) {
	infos := []participantOverlayInfo{
		{name: "Alice", audioLevel: 0.5, frame: frameWide},
		{name: "Bob", frame: frameFourBy3},
	}
	surf := drawMosaic(t, 1280, 720, infos, []uint32{mosaicGreen, mosaicRed})

	expect := []struct {
		x, y  int
		color uint32
		what  string
	}{
		{640, 360, 0x181B24, "gap between tiles"},
		{640, 90, 0x181B24, "band above the grid"},
		{684, 360, 0x181B24, "band beside the 4:3 camera"},
		{0, 360, 0xA2B6FF, "speaker border, left"},
		{2, 360, 0xA2B6FF, "speaker border, left"},
		{3, 360, mosaicGreen, "speaker video inside the border"},
		{318, 181, 0xA2B6FF, "speaker border, top"},
		{318, 184, mosaicGreen, "speaker video under the border"},
		{635, 360, 0xA2B6FF, "speaker border, right"},
		{636, 360, 0x181B24, "gap after the speaker"},
		{962, 181, mosaicRed, "quiet tile without border"},
	}
	for _, e := range expect {
		if !colorIs(surf, e.x, e.y, e.color, 0) {
			r, g, b := pixel(surf, e.x, e.y)
			t.Errorf("%s at (%d,%d): %02x%02x%02x, want %06x", e.what, e.x, e.y, r, g, b, e.color)
		}
	}
	if n := blackPixels(surf); n != 0 {
		t.Errorf("%d black pixels", n)
	}

	mixed := drawMosaic(t, 1280, 720, []participantOverlayInfo{
		{name: "Zoé", noCamera: true},
		{name: "Bob", frame: frameFourBy3},
		{name: "Carol"},
	}, []uint32{0, mosaicRed, 0})
	if !colorIs(mixed, 320, 542, 0x181B24, 0) {
		t.Error("a camera without a frame yet is not the background color")
	}
	if n := blackPixels(mixed); n != 0 {
		t.Errorf("%d black pixels with a camera-off tile and a camera without frame", n)
	}
}

func TestMosaic_WritesPNGWhenAsked(t *testing.T) {
	dir := os.Getenv("LKSIP_SCREENS_DIR")
	if dir == "" {
		t.Skip("LKSIP_SCREENS_DIR not set")
	}
	all := []participantOverlayInfo{
		{name: "Alice", audioLevel: 0.5, frame: frameWide},
		{name: "Bob", muted: true, frame: frameFourBy3},
		{name: "Zoé", noCamera: true},
		{name: "Carol", frame: framePortrait},
		{name: "David", muted: true, frame: frameWide},
		{name: "Emma", frame: frameSquare},
	}
	colors := []uint32{mosaicGreen, mosaicRed, 0, mosaicBlue, 0x808080, 0xC0A000}
	for n := 1; n <= len(all); n++ {
		surf := drawMosaic(t, 1280, 720, all[:n], colors[:n])
		if err := surf.WriteToPNG(filepath.Join(dir, fmt.Sprintf("mosaique-%d.png", n))); err != nil {
			t.Fatal(err)
		}
	}
}
