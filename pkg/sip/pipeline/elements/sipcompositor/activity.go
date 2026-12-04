package sipcompositor

import (
	"fmt"
	"sync"
	"time"
	"weak"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/transcode/keyframe"
)

const selectorSilence = 2 * time.Second

// SelectorSwitchMessage is the element message posted when an input-selector
// switches to another branch.
const SelectorSwitchMessage = "input-selector-switched"

// selectorActivity tracks per-branch buffer activity on an input-selector.
type selectorActivity struct {
	mu         sync.Mutex
	lastBuffer map[string]time.Time
	activeName string
	latestWins bool
	seq        uint64
	order      map[string]uint64
}

func (a *selectorActivity) register(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastBuffer == nil {
		a.lastBuffer = make(map[string]time.Time)
	}
	if a.order == nil {
		a.order = make(map[string]uint64)
	}
	a.seq++
	a.order[name] = a.seq
	if a.activeName == "" {
		a.activeName = name
	}
}

func (a *selectorActivity) observe(name string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastBuffer == nil {
		a.lastBuffer = make(map[string]time.Time)
	}
	a.lastBuffer[name] = now
	if a.activeName == "" {
		a.activeName = name
		return false
	}
	if name == a.activeName {
		return false
	}
	if a.latestWins {
		if a.order[name] <= a.order[a.activeName] {
			return false
		}
	} else if last, ok := a.lastBuffer[a.activeName]; ok && now.Sub(last) <= selectorSilence {
		return false
	}
	a.activeName = name
	return true
}

func (a *selectorActivity) setActive(name string) {
	a.mu.Lock()
	a.activeName = name
	a.mu.Unlock()
}

func (a *selectorActivity) forget(name string) {
	a.mu.Lock()
	delete(a.lastBuffer, name)
	delete(a.order, name)
	if a.activeName == name {
		a.activeName = ""
	}
	a.mu.Unlock()
}

// watchSelectorSink installs a buffer probe on a selector sink pad. When a
// buffer arrives on a non-active branch, the selector switches to that branch
// and a keyframe is requested from it: with latestWins if the branch was added
// after the active one, otherwise if the active branch has been silent for
// more than selectorSilence.
func watchSelectorSink(self *gst.Bin, e *SipCompositor, sink *gst.Pad, label string, branchName string, branch func(*SipCompositor) (*gst.Element, *selectorActivity)) {
	wself := glib.WeakRefInit(self)
	eweak := weak.Make(e)

	if _, act := branch(e); act != nil {
		act.register(sink.GetName())
	}

	sink.AddProbe(gst.PadProbeTypeBuffer, func(pad *gst.Pad, info *gst.PadProbeInfo) gst.PadProbeReturn {
		e := eweak.Value()
		if e == nil {
			return gst.PadProbeOK
		}
		selector, act := branch(e)
		if selector == nil || act == nil {
			return gst.PadProbeOK
		}

		name := pad.GetName()
		if !act.observe(name, time.Now()) {
			return gst.PadProbeOK
		}

		if err := selector.SetProperty("active-pad", pad); err != nil {
			if self := gst.ToGstBin(wself.Get()); self != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set active-pad on %s input-selector\nerr=%v", label, err))
			}
			return gst.PadProbeOK
		}
		if self := gst.ToGstBin(wself.Get()); self != nil {
			self.Log(CAT, gst.LevelInfo, fmt.Sprintf("Switched %s input-selector to active branch\npad=%s", label, name))
			st := gst.NewStructure(SelectorSwitchMessage)
			_ = st.SetValue("kind", label)
			_ = st.SetValue("branch", branchName)
			_ = st.SetValue("pad", name)
			self.PostMessage(gst.NewElementMessage(self, st.Transfer()))
		}
		keyframe.PushForceKeyUnit(pad)
		return gst.PadProbeOK
	})
}
