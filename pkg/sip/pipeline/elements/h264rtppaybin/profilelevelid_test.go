package h264rtppaybin

import (
	"fmt"
	"testing"

	"github.com/go-gst/go-gst/gst"
)

func TestParseProfileLevelID(t *testing.T) {
	tests := []struct {
		plid      string
		wantProf  profile
		wantLevel uint8
		want1b    bool
		wantErr   bool
	}{
		// Constrained Baseline 3.1 — common WebRTC baseline
		{"42e01f", profileConstrainedBaseline, 31, false, false},
		// Baseline (no constraint) 3.1
		{"42001f", profileBaseline, 31, false, false},
		// Main 3.1
		{"4d001f", profileMain, 31, false, false},
		// 640c1f is constrained-high per RFC 6184 (csf4+csf5 set); it
		// parses as profile_idc=0x64 (profileConstrainedHigh) and the
		// encoder capsfilter maps it to constrained-baseline (see
		// gstH264ProfileName).
		{"640c1f", profileConstrainedHigh, 31, false, false},
		// High 4.2
		{"64002a", profileHigh, 42, false, false},
		// Level 1b (baseline family)
		{"42d00b", profileConstrainedBaseline, 11, true, false},
		// Malformed length
		{"640c", 0, 0, false, true},
		// Non-hex
		{"zzzzzz", 0, 0, false, true},
	}

	for _, tc := range tests {
		t.Run(tc.plid, func(t *testing.T) {
			got, err := parseProfileLevelID(tc.plid)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (parsed=%+v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.profile != tc.wantProf {
				t.Errorf("profile: got %d, want %d", got.profile, tc.wantProf)
			}
			if got.levelIDC != tc.wantLevel {
				t.Errorf("levelIDC: got %d, want %d", got.levelIDC, tc.wantLevel)
			}
			if got.isLevel1b != tc.want1b {
				t.Errorf("isLevel1b: got %v, want %v", got.isLevel1b, tc.want1b)
			}
		})
	}
}

func TestH264CapsStringForPLID(t *testing.T) {
	tests := []struct {
		plid        string
		wantProfile string
		wantLevel   string
	}{
		{"42e01f", "constrained-baseline", "3.1"},
		{"42001f", "baseline", "3.1"},
		{"4d001f", "main", "3.1"},
		{"640c1f", "constrained-baseline", "3.1"},
		{"64002a", "constrained-baseline", "4.2"},
		{"640c28", "constrained-baseline", "4"},
	}

	for _, tc := range tests {
		t.Run(tc.plid, func(t *testing.T) {
			parsed, err := parseProfileLevelID(tc.plid)
			if err != nil {
				t.Fatalf("failed to parse plid %q: %v", tc.plid, err)
			}
			s := h264CapsStringForPLID(parsed, false)
			if s == "" {
				t.Fatalf("got empty caps string for plid=%s", tc.plid)
			}
			caps := gst.NewCapsFromString(s)
			if caps == nil {
				t.Fatalf("failed to parse caps string %q", s)
			}

			if !gst.NewCapsFromString("video/x-h264,profile=(string)" + tc.wantProfile).CanIntersect(caps) {
				t.Errorf("expected profile=%q in %q", tc.wantProfile, caps.String())
			}
			if !gst.NewCapsFromString("video/x-h264,level=(string)" + tc.wantLevel).CanIntersect(caps) {
				t.Errorf("expected level=%q in %q", tc.wantLevel, caps.String())
			}
			if !gst.NewCapsFromString("video/x-h264,stream-format=(string)avc").CanIntersect(caps) {
				t.Errorf("expected stream-format=avc in %q", caps.String())
			}
			if !gst.NewCapsFromString("video/x-h264,alignment=(string)au").CanIntersect(caps) {
				t.Errorf("expected alignment=au in %q", caps.String())
			}
		})
	}
}

func TestH264CapsStringForPLID_Invalid(t *testing.T) {
	// Unknown profile/level combinations should yield empty caps.
	for _, plid := range []string{"000000", "ff00ff"} {
		parsed, err := parseProfileLevelID(plid)
		if err != nil {
			continue // parse failure is fine too
		}
		if got := h264CapsStringForPLID(parsed, false); got != "" {
			t.Errorf("plid=%q: expected empty, got %q", plid, got)
		}
	}
}

func TestMaxResolutionForLevel(t *testing.T) {
	tests := []struct {
		plid     string
		fps      int
		wantMinW int
		wantMinH int
	}{
		// Level 3.1: maxFS=3600 MBs. 16:9 -> ~1280x720 region.
		{"640c1f", 30, 900, 500},
		// Level 4.2: much higher, 1920x1088+ at 30fps
		{"64002a", 30, 1900, 1080},
		// Level 1.3: 396 MBs @ 16:9 -> ~448x224
		{"42c00d", 30, 400, 200},
	}
	for _, tc := range tests {
		t.Run(tc.plid, func(t *testing.T) {
			parsed, err := parseProfileLevelID(tc.plid)
			if err != nil {
				t.Fatalf("failed to parse plid %q: %v", tc.plid, err)
			}
			w, h, ok := maxResolutionForLevel(parsed.levelIDC, parsed.isLevel1b, tc.fps)
			if !ok {
				t.Fatalf("plid=%s: not ok", tc.plid)
			}
			if w < tc.wantMinW || h < tc.wantMinH {
				t.Errorf("plid=%s: got %dx%d, want at least %dx%d", tc.plid, w, h, tc.wantMinW, tc.wantMinH)
			}
		})
	}
}

func TestMaxResolutionForLevel_Invalid(t *testing.T) {
	// A plid whose level has no entry in h264Levels should return !ok.
	parsed, err := parseProfileLevelID("42e0ff")
	if err != nil {
		t.Skip("parse error, skipping")
	}
	if _, _, ok := maxResolutionForLevel(parsed.levelIDC, parsed.isLevel1b, 30); ok {
		t.Errorf("expected !ok for unknown level")
	}
}

func TestMaxResolutionForLevel_Exact16x9(t *testing.T) {
	tests := []struct {
		levelIDC uint8
		fps      int
		wantW    int
		wantH    int
	}{
		{13, 30, 416, 234},
		{30, 15, 848, 476},
		{31, 24, 1280, 720},
		{31, 30, 1280, 720},
		{32, 30, 1504, 846},
		{40, 30, 1920, 1080},
		{40, 60, 1360, 764},
		{41, 15, 1920, 1080},
		{41, 24, 1920, 1080},
		{42, 30, 1984, 1116},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("level%d_%dfps", tc.levelIDC, tc.fps), func(t *testing.T) {
			w, h, ok := maxResolutionForLevel(tc.levelIDC, false, tc.fps)
			if !ok {
				t.Fatalf("level %d: not ok", tc.levelIDC)
			}
			if w != tc.wantW || h != tc.wantH {
				t.Errorf("level %d at %d fps: got %dx%d, want %dx%d", tc.levelIDC, tc.fps, w, h, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestMaxResolutionForLevel_LargestThatFits(t *testing.T) {
	for _, l := range h264Levels {
		for _, fps := range []int{15, 24, 30} {
			w, h, ok := maxResolutionForLevel(l.levelIDC, l.isLevel1b, fps)
			if !ok {
				t.Errorf("level %d (1b=%t) at %d fps: not ok", l.levelIDC, l.isLevel1b, fps)
				continue
			}
			limit := int(min(l.maxFS, l.maxMBPS/uint32(fps)))
			if w%2 != 0 || h%2 != 0 {
				t.Errorf("level %d at %d fps: odd size %dx%d", l.levelIDC, fps, w, h)
			}
			if got := frameSizeInMBs(w, h); got > limit {
				t.Errorf("level %d at %d fps: %dx%d uses %d MBs, limit %d", l.levelIDC, fps, w, h, got, limit)
			}
			k := w / 16
			if got := frameSizeInMBs(16*(k+1), 9*(k+1)); got <= limit {
				t.Errorf("level %d at %d fps: %dx%d is not the largest 16:9 size, %dx%d uses %d MBs, limit %d", l.levelIDC, fps, w, h, 16*(k+1), 9*(k+1), got, limit)
			}
		}
	}
}

func TestMaxResolutionForLevel_CiscoSlidesOffer(t *testing.T) {
	parsed, err := parseProfileLevelID("428016")
	if err != nil {
		t.Fatalf("failed to parse plid: %v", err)
	}
	patched := patchProfileLevelID(parsed, 32400, 490000)
	if patched.levelIDC != 41 {
		t.Fatalf("expected level 41 after max-fs 32400 max-mbps 490000, got %d", patched.levelIDC)
	}
	w, h, ok := maxResolutionForLevel(patched.levelIDC, patched.isLevel1b, 15)
	if !ok || w != 1920 || h != 1080 {
		t.Errorf("got %dx%d ok=%t, want 1920x1080", w, h, ok)
	}
}

func TestPatchProfileLevelID(t *testing.T) {
	tests := []struct {
		name      string
		plid      string
		maxFs     int
		maxMbps   int
		wantLevel uint8
	}{
		// No patching when maxFs/maxMbps are zero.
		{"no_patch_zero", "42e01f", 0, 0, 31},
		// No patching when constraints are negative.
		{"no_patch_negative", "42e01f", -1, -1, 31},
		// Constraints that match level 5.1 should upgrade from 3.1.
		{"upgrade_to_51", "42e01f", 36864, 983040, 51},
		// Constraints matching level 4.2 (with 95% tolerance).
		{"upgrade_to_42", "42e01f", 8270, 496328, 42},
		// Constraints already at level — no upgrade needed.
		{"no_upgrade_at_level", "64002a", 3600, 108000, 42},
		// Constraints that fit level 3.0 thresholds should upgrade from
		// a lower starting level.
		{"upgrade_to_30", "42e00a", 1620, 40500, 30},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := parseProfileLevelID(tc.plid)
			if err != nil {
				t.Fatalf("failed to parse plid %q: %v", tc.plid, err)
			}
			result := patchProfileLevelID(parsed, tc.maxFs, tc.maxMbps)
			if result.levelIDC != tc.wantLevel {
				t.Errorf("levelIDC: got %d, want %d", result.levelIDC, tc.wantLevel)
			}
		})
	}
}
