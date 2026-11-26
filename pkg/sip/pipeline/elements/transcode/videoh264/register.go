package videoh264

import (
	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/rtppacer"
)

// Register installs video-h264 and the rtppacer element it uses.
func Register() bool {
	if !rtppacer.Register() {
		return false
	}
	return gst.RegisterElement(
		nil,
		"video-h264",
		gst.RankNone,
		&VideoH264{},
		gst.ExtendsBin,
	)
}
