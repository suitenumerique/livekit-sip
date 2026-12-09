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
	"os"
	"path/filepath"
	"testing"

	"github.com/vopenia-io/go-pangocairo/cairo"
)

const lobbyBody = "Vous entrerez dans la réunion dès qu’une personne aura accepté votre demande. Raccrochez pour annuler la demande."

func lobbyScreens() map[string]*Screen {
	return map[string]*Screen{
		"etape-6a": {Tone: ToneWaiting, Icon: IconUserPlus, Title: "En attente d’acceptation", Body: lobbyBody},
		"etape-6b": {Tone: ToneWaiting, Icon: IconUserSearch, Title: "En attente de l’organisateur", Body: lobbyBody},
		"etape-7":  {Tone: ToneSuccess, Icon: IconUserCheck, Title: "Demande acceptée", Body: "Vous allez rejoindre la réunion d’ici quelques secondes."},
		"etape-8":  {Tone: ToneError, Icon: IconUserX, Title: "Demande refusée", Body: "Votre demande de participation a été refusée. L’appel va se terminer."},
		"etape-9": {Icon: IconUser, Title: "Aucune réponse", Body: "Vous pouvez renvoyer la demande, ou raccrocher.",
			Footer: []ScreenHint{{Key: "1", Label: "Renvoyer la demande"}}},
	}
}

func toneHex(t ScreenTone) uint32 {
	c := t.color()
	return uint32(c.r*255+0.5)<<16 | uint32(c.g*255+0.5)<<8 | uint32(c.b*255+0.5)
}

func countColor(surf *cairo.Surface, x0, y0, x1, y1 int, hex uint32, tolerance int) int {
	n := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if colorIs(surf, x, y, hex, tolerance) {
				n++
			}
		}
	}
	return n
}

func TestScreen_LobbyWritesPNGWhenAsked(t *testing.T) {
	dir := os.Getenv("LKSIP_SCREENS_DIR")
	if dir == "" {
		t.Skip("LKSIP_SCREENS_DIR not set")
	}
	for name, s := range lobbyScreens() {
		r := renderTestScreen(t, s, 1280, 720)
		if err := r.surface.WriteToPNG(filepath.Join(dir, name+".png")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScreen_LobbyIconShapes(t *testing.T) {
	type probe struct {
		path int
		x, y float64
		in   bool
	}
	head := func(cx float64, path int) []probe {
		return []probe{{path, cx, 4.5, true}, {path, cx, 10.5, false}}
	}
	cases := map[ScreenIcon][]probe{
		IconUserPlus: append(head(13.5, 2),
			probe{0, 13.5, 22.5, true}, probe{0, 13.5, 28, false},
			probe{1, 28.5, 16.5, true}, probe{1, 24.5, 12, false}),
		IconUserSearch: append(head(15, 2),
			probe{0, 12.5, 22.5, true},
			probe{1, 25.5, 20.5, true}, probe{1, 25.5, 25.5, false}, probe{1, 31, 31, true}),
		IconUserCheck: append(head(13.5, 2),
			probe{0, 13.5, 22.5, true}, probe{0, 13.5, 28, false},
			probe{1, 27, 19.4, true}, probe{1, 30, 16.5, true}, probe{1, 30, 20, false}),
		IconUserX: append(head(13.5, 2),
			probe{0, 13.5, 22.5, true},
			probe{1, 29.25, 15.75, true}, probe{1, 26.5, 13, true}, probe{1, 29.25, 11.5, false}),
		IconUser: append(head(18, 1),
			probe{0, 18, 22.5, true}, probe{0, 18, 28, false}),
	}
	surface := cairo.CreateImageSurface(cairo.FORMAT_RGB24, 36, 36)
	cr := cairo.Create(surface)
	cr.SetFillRule(cairo.FILL_RULE_EVEN_ODD)
	for icon, probes := range cases {
		paths := iconPaths[icon]
		for _, p := range probes {
			if p.path >= len(paths) {
				t.Fatalf("%s: no path %d", icon, p.path)
			}
			cr.NewPath()
			traceSVGPath(cr, paths[p.path])
			if got := cr.InFill(p.x, p.y); got != p.in {
				t.Errorf("%s path %d: point %.2f,%.2f inside=%v, want %v", icon, p.path, p.x, p.y, got, p.in)
			}
		}
		for i, d := range paths {
			cr.NewPath()
			traceSVGPath(cr, d)
			x1, y1, x2, y2 := cr.FillExtents()
			if x1 < 0 || y1 < 0 || x2 > screenIconSize || y2 > screenIconSize || x2-x1 < 3 || y2-y1 < 3 {
				t.Errorf("%s path %d: extents %.1f,%.1f-%.1f,%.1f outside the icon box", icon, i, x1, y1, x2, y2)
			}
		}
	}
}

func TestScreen_LobbyScreensUseTheirTone(t *testing.T) {
	for name, s := range lobbyScreens() {
		surf := renderTestScreen(t, s, 1280, 720).surface
		tone := toneHex(s.Tone)
		if n := countColor(surf, 600, 230, 680, 330, tone, 8); n < 20 {
			t.Errorf("%s: %d icon pixels in the tone color %06x", name, n, tone)
		}
		if n := countColor(surf, 300, 370, 980, 480, tone, 16); n < 5 {
			t.Errorf("%s: %d body pixels in the tone color %06x", name, n, tone)
		}
		if n := countColor(surf, 300, 300, 980, 400, 0xEEF1F4, 4); n < 20 {
			t.Errorf("%s: %d title pixels in the ink color", name, n)
		}
	}
}

func TestScreen_LobbyBackgroundsMatchTheMockups(t *testing.T) {
	for _, tc := range []struct {
		name string
		want uint32
	}{
		{"etape-6a", 0x292220},
		{"etape-6b", 0x292220},
		{"etape-7", 0x1C262C},
		{"etape-8", 0x301D23},
		{"etape-9", 0x1E2336},
	} {
		surf := renderTestScreen(t, lobbyScreens()[tc.name], 1280, 720).surface
		if !colorIs(surf, 1220, 60, tc.want, 1) {
			r, g, b := pixel(surf, 1220, 60)
			t.Errorf("%s: top-right is %02x%02x%02x, want %06x", tc.name, r, g, b, tc.want)
		}
	}
}

func TestScreen_NoAnswerShowsTheRetryKey(t *testing.T) {
	surf := renderTestScreen(t, lobbyScreens()["etape-9"], 1280, 720).surface
	if n := countColor(surf, 440, 625, 640, 665, 0xEEF1F4, 8); n == 0 {
		t.Error("no key glyph in the footer")
	}
	if n := countColor(surf, 520, 625, 860, 665, 0xB2B9C7, 16); n < 5 {
		t.Errorf("%d label pixels in the footer", n)
	}
	surf = renderTestScreen(t, lobbyScreens()["etape-6a"], 1280, 720).surface
	if n := countColor(surf, 300, 600, 980, 700, 0xB2B9C7, 8); n != 0 {
		t.Errorf("the waiting screen has %d footer pixels", n)
	}
}
