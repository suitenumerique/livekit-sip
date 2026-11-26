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

package rtppacer

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/go-gst/go-gst/gst/base"
)

var CAT = gst.NewDebugCategory(
	"rtppacer",
	gst.DebugColorNone,
	"RTP packet pacer",
)

const defaultMaxSpread = 200 * time.Millisecond

var properties = []*glib.ParamSpec{
	glib.NewUintParam(
		"bitrate",
		"Bitrate",
		"Rate in kbit/s at which packets leave the pacer, 0 lets them through without delay",
		0,
		1_000_000,
		0,
		glib.ParameterWritable,
	),
	glib.NewUintParam(
		"max-spread",
		"Maximum Spread",
		"Longest time in ms over which a burst is spread, the rest of the burst leaves without delay",
		1,
		10_000,
		uint(defaultMaxSpread.Milliseconds()),
		glib.ParameterWritable,
	),
}

// RtpPacer is a passthrough filter that holds each RTP packet until the
// configured rate allows it to leave. It runs in the streaming thread of the
// element upstream of it, which must be a queue.
type RtpPacer struct {
	kbps      atomic.Uint64
	maxSpread atomic.Int64
	sched     schedule
}

func (e *RtpPacer) New() glib.GoObjectSubclass {
	return &RtpPacer{}
}

func (e *RtpPacer) ClassInit(klass *glib.ObjectClass) {
	class := gst.ToElementClass(klass)
	class.SetMetadata(
		"RTP Pacer",
		"Filter/Network/RTP",
		"Spaces RTP packets at a configured rate",
		"Roomkit <roomkit-visio@numerique.gouv.fr>",
	)

	caps := gst.NewCapsFromString("application/x-rtp")
	class.AddPadTemplate(gst.NewPadTemplate("sink", gst.PadDirectionSink, gst.PadPresenceAlways, caps))
	class.AddPadTemplate(gst.NewPadTemplate("src", gst.PadDirectionSource, gst.PadPresenceAlways, caps))

	class.InstallProperties(properties)
}

func (e *RtpPacer) InstanceInit(instance *glib.Object) {
	self := base.ToGstBaseTransform(instance)
	self.SetPassthrough(true)
	self.SetTransformIPOnPassthrough(true)
	e.maxSpread.Store(int64(defaultMaxSpread))
}

func (e *RtpPacer) SetProperty(instance *glib.Object, id uint, value *glib.Value) {
	self := base.ToGstBaseTransform(instance)
	param := properties[id]
	gv, err := value.GoValue()
	if err != nil {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Error getting property value\nproperty=%s\nerr=%v", param.Name(), err))
		return
	}
	val, ok := gv.(uint)
	if !ok {
		self.Log(CAT, gst.LevelError, fmt.Sprintf("Invalid property type\nproperty=%s\ntype=%T", param.Name(), gv))
		return
	}
	switch param.Name() {
	case "bitrate":
		e.kbps.Store(uint64(val))
	case "max-spread":
		e.maxSpread.Store(int64(time.Duration(val) * time.Millisecond))
	}
}

func (e *RtpPacer) TransformIP(self *base.GstBaseTransform, buf *gst.Buffer) gst.FlowReturn {
	kbps := e.kbps.Load()
	if kbps == 0 {
		return gst.FlowOK
	}
	d := e.sched.delay(time.Now(), int(buf.GetSize()), kbps*1000, time.Duration(e.maxSpread.Load()))
	if d > 0 {
		time.Sleep(d)
	}
	return gst.FlowOK
}
