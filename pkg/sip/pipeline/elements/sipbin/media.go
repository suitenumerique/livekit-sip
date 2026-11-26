package sipbin

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-gst/go-gst/gst"
	"github.com/go-gst/go-gst/gst/gstsdp"
	"github.com/go-gst/go-gst/gst/rtp"
	"github.com/livekit/protocol/livekit"
)

func (e *SipBin) extractMediaCases(self *gst.Bin, media *gstsdp.Media, kind livekit.TrackSource) {
	self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Extracting media cases\nmedia=%s\nformats=%d", media.GetMedia(), media.FormatsLen()))
	for i := 0; ; i++ {
		format := media.GetAttributeValN("rtpmap", i)
		if format == "" {
			self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Finished extracting media cases\nmedia=%s\nformats=%d", media.GetMedia(), i))
			break
		}
		self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Processing rtpmap format\nformat=%s", format))

		ptStr, rest, ok := strings.Cut(format, " ")
		if !ok {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Invalid rtpmap format\nformat=%s", format))
			continue
		}
		pt, err := strconv.Atoi(ptStr)
		if err != nil {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Invalid payload type in rtpmap attribute\npt=%s\nerr=%v", ptStr, err))
			continue
		}
		if pt < 0 || pt > 127 {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Payload type out of range in rtpmap attribute\npt=%d", pt))
			continue
		}
		if rest == "" {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Missing encoding in rtpmap attribute\nformat=%s", format))
			continue
		}
		encoding, _, ok := strings.Cut(rest, "/")
		if !ok {
			encoding = rest
		}
		if encoding == "" {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Empty encoding in rtpmap attribute\nformat=%s", format))
			continue
		}

		if encoding == strings.ToLower(encoding) {
			if encCase, exist := e.encodingCase[kind][uint8(pt)]; exist && encCase != EncodingCaseLower {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Conflicting encoding case for payload type\npt=%d\nexisting=%v\nencoding=%s", pt, e.encodingCase[kind][uint8(pt)], encoding))
				continue
			}
			e.encodingCase[kind][uint8(pt)] = EncodingCaseLower
		} else if encoding == strings.ToUpper(encoding) {
			if encCase, exist := e.encodingCase[kind][uint8(pt)]; exist && encCase != EncodingCaseUpper {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Conflicting encoding case for payload type\npt=%d\nexisting=%v\nencoding=%s", pt, e.encodingCase[kind][uint8(pt)], encoding))
				continue
			}
			e.encodingCase[kind][uint8(pt)] = EncodingCaseUpper
		}

		self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Extracted encoding case for payload type\npt=%d\nencoding=%s\ncase=%v", pt, encoding, e.encodingCase[kind][uint8(pt)]))
	}
}

func (e *SipBin) normalizeEncodingName(self *gst.Bin, kind livekit.TrackSource, caps *gst.Caps) *gst.Caps {
	res := caps.Copy()

	for i := range res.GetSize() {
		structure := res.GetStructureAt(i)
		encoding, err := structure.GetString("encoding-name")
		if err != nil || encoding == "" {
			continue
		}

		payload, err := structure.GetInt("payload")
		if err != nil || payload < 0 || payload > 127 {
			continue
		}
		encCase, exist := e.encodingCase[kind][uint8(payload)]
		if !exist {
			if !strings.EqualFold(encoding, "OPUS") && !strings.EqualFold(encoding, "TELEPHONE-EVENT") {
				continue
			}
			encCase = EncodingCaseLower
		}
		switch encCase {
		case EncodingCaseLower:
			encoding = strings.ToLower(encoding)
		case EncodingCaseUpper:
			encoding = strings.ToUpper(encoding)
		}
		if err := structure.SetString("encoding-name", encoding); err != nil {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set encoding-name value on caps structure\nerr=%v", err))
			continue
		}
		self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Normalized encoding name for payload type\npt=%d\nstructure=%s", payload, structure.String()))
	}
	return res
}

func (e *SipBin) makeOfferMedia(self *gst.Bin, kind livekit.TrackSource, idx int, proto string) (*gstsdp.Media, error) {
	var targetMedia string
	switch kind {
	case livekit.TrackSource_CAMERA, livekit.TrackSource_SCREEN_SHARE:
		targetMedia = "video"
	case livekit.TrackSource_MICROPHONE, livekit.TrackSource_SCREEN_SHARE_AUDIO:
		targetMedia = "audio"
	default:
		return nil, fmt.Errorf("unsupported track source: %d", kind)
	}

	media, err := gstsdp.NewMedia()
	if err != nil {
		return nil, fmt.Errorf("failed to create SDP media: %w", err)
	}

	targetCaps := make([]*gst.Caps, 0, len(e.formats))
	for _, caps := range e.formats {
		for i := range caps.GetSize() {
			structure := caps.GetStructureAt(i)
			media, err := structure.GetString("media")
			if err != nil || media == "" {
				continue
			}
			if media == targetMedia {
				targetCaps = append(targetCaps, caps.Copy())
				break
			}
		}
	}

	offerCaps := make([]*gst.Caps, 0, len(targetCaps))
	dynamicPt := uint8(96)
	for _, caps := range targetCaps {
		for i := range caps.GetSize() {
			structure := caps.GetStructureAt(i)
			encoding, err := structure.GetString("encoding-name")
			if err != nil || encoding == "" {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to get encoding-name value from caps structure\nerr=%v", err))
				continue
			}
			media, err := structure.GetString("media")
			if err != nil || media == "" {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to get media value from caps structure\nerr=%v", err))
				continue
			}

			info := rtp.PayloadInfoForName(media, encoding)
			if info == nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("No payload info found\nmedia=%s\nencoding=%s", media, encoding))
				continue
			}
			pt := info.PayloadType()
			if pt >= 96 {
				pt = dynamicPt
				dynamicPt++
			}
			if err := structure.SetInt("payload", int(pt)); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set payload type on caps structure\nerr=%v", err))
				continue
			}
			offerCaps = append(offerCaps, caps.Copy().Fixate())
		}
	}

	if len(offerCaps) == 0 {
		return nil, fmt.Errorf("no offer caps found for track source %d", kind)
	}

	// Map each offered payload type to its caps for the receive path.
	e.ptMu.Lock()
	for _, caps := range offerCaps {
		for i := range caps.GetSize() {
			pt, err := caps.GetStructureAt(i).GetInt("payload")
			if err != nil || pt < 0 || pt > 127 {
				continue
			}
			e.PtMap[kind][uint8(pt)] = caps.Copy()
		}
	}
	e.ptMu.Unlock()

	for i := range offerCaps {
		offerCaps[i] = mediaCapsOpusFmtp(self, e.normalizeEncodingName(self, kind, offerCaps[i]))
	}

	if ret := gstsdp.MediaSetFromCaps(offerCaps[0], media); ret != gstsdp.SDPResultOk {
		return nil, fmt.Errorf("failed to set media from caps: %v", ret)
	}
	for i := range offerCaps[0].GetSize() - 1 {
		structure := offerCaps[0].GetStructureAt(i + 1)
		if ret := gstsdp.MediaAddMediaFromStructure(structure, media); ret != gstsdp.SDPResultOk {
			return nil, fmt.Errorf("failed to add media from structure: %v", ret)
		}
	}

	for _, caps := range offerCaps[1:] {
		for i := range caps.GetSize() {
			structure := caps.GetStructureAt(i)
			if ret := gstsdp.MediaAddMediaFromStructure(structure, media); ret != gstsdp.SDPResultOk {
				return nil, fmt.Errorf("failed to add media from structure: %v", ret)
			}
		}
	}

	for _, caps := range offerCaps {
		mediaAddTelephoneEventFmtp(self, media, caps)
	}

	if proto == "" {
		proto = "RTP/AVP"
	}
	if ret := media.SetProto(proto); ret != gstsdp.SDPResultOk {
		return nil, fmt.Errorf("failed to set proto on media: %v", ret)
	}

	if ret := media.AddAttribute("rtcp-fb", "* nack pli"); ret != gstsdp.SDPResultOk {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add rtcp-fb attribute to media\nerr=%v", ret))
	}
	if ret := media.AddAttribute("rtcp-fb", "* ccm fir"); ret != gstsdp.SDPResultOk {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add rtcp-fb attribute to media\nerr=%v", ret))
	}
	if ret := media.AddAttribute("rtcp-fb", "* ccm tmmbr"); ret != gstsdp.SDPResultOk {
		self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add rtcp-fb attribute to media\nerr=%v", ret))
	}

	switch kind {
	case livekit.TrackSource_MICROPHONE, livekit.TrackSource_SCREEN_SHARE_AUDIO:
		mediaAddPtime(self, media)
	}

	switch kind {
	case livekit.TrackSource_SCREEN_SHARE, livekit.TrackSource_SCREEN_SHARE_AUDIO:
		if ret := media.AddAttribute("content", "slides"); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add content attribute to media\nerr=%v", ret))
		}
	case livekit.TrackSource_CAMERA:
		if ret := media.AddAttribute("content", "main"); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add content attribute to media\nerr=%v", ret))
		}
	}

	track, err := e.NewTrack(self, idx, kind, proto)
	if err != nil {
		return nil, fmt.Errorf("failed to create track for media %d: %w", idx, err)
	}
	e.trackMu.Lock()
	e.Tracks[kind] = track
	e.trackMu.Unlock()

	port := uint(track.rtpConn.LocalAddr().(*net.UDPAddr).Port)
	if ret := media.SetPortInfo(port, 1); ret != gstsdp.SDPResultOk {
		return nil, fmt.Errorf("failed to set port info on media: %v", ret)
	}

	return media, nil
}

var bareFmtpName = regexp.MustCompile(`^\d+(?:[,-]\d+)*$`)

func mediaCapsFixBareFmtp(caps *gst.Caps) *gst.Caps {
	for i := range caps.GetSize() {
		structure := caps.GetStructureAt(i)
		toRemove := make([]string, 0)
		for key, value := range structure.Values() {
			str, ok := value.(string)
			if !ok || str != "1" {
				continue
			}
			if bareFmtpName.MatchString(key) {
				toRemove = append(toRemove, key)
			}
		}
		for _, key := range toRemove {
			structure.RemoveValue(key)
		}
	}
	return caps
}

var opusFmtpParams = []string{
	"maxplaybackrate",
	"sprop-maxcapturerate",
	"maxaveragebitrate",
	"stereo",
	"sprop-stereo",
	"cbr",
	"useinbandfec",
	"usedtx",
	"ptime",
	"maxptime",
	"minptime",
}

var opusFmtpValues = [][2]string{
	{"useinbandfec", "1"},
	{"stereo", "0"},
	{"sprop-stereo", "0"},
	{"maxplaybackrate", "48000"},
	{"minptime", "10"},
}

func mediaCapsOpusFmtp(self *gst.Bin, caps *gst.Caps) *gst.Caps {
	for i := range caps.GetSize() {
		structure := caps.GetStructureAt(i)
		encoding, err := structure.GetString("encoding-name")
		if err != nil || !strings.EqualFold(encoding, "OPUS") {
			continue
		}
		for _, key := range opusFmtpParams {
			structure.RemoveValue(key)
		}
		for _, kv := range opusFmtpValues {
			if err := structure.SetString(kv[0], kv[1]); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set opus fmtp parameter on caps structure\nkey=%s\nerr=%v", kv[0], err))
			}
		}
	}
	return caps
}

func mediaHasFmtp(media *gstsdp.Media, pt int) bool {
	prefix := strconv.Itoa(pt) + " "
	for i := 0; ; i++ {
		value := media.GetAttributeValN("fmtp", i)
		if value == "" {
			return false
		}
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
}

func mediaAddTelephoneEventFmtp(self *gst.Bin, media *gstsdp.Media, caps *gst.Caps) {
	for i := range caps.GetSize() {
		structure := caps.GetStructureAt(i)
		encoding, err := structure.GetString("encoding-name")
		if err != nil || !strings.EqualFold(encoding, "TELEPHONE-EVENT") {
			continue
		}
		pt, err := structure.GetInt("payload")
		if err != nil || mediaHasFmtp(media, pt) {
			continue
		}
		if ret := media.AddAttribute("fmtp", fmt.Sprintf("%d 0-15", pt)); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add telephone-event fmtp attribute to media\npt=%d\nerr=%v", pt, ret))
		}
	}
}

func mediaAddPtime(self *gst.Bin, media *gstsdp.Media) {
	for _, attr := range [][2]string{{"ptime", "20"}, {"maxptime", "40"}} {
		if ret := media.AddAttribute(attr[0], attr[1]); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add %s attribute to media\nerr=%v", attr[0], ret))
		}
	}
}

func kindToMediaType(kind livekit.TrackSource) string {
	switch kind {
	case livekit.TrackSource_CAMERA, livekit.TrackSource_SCREEN_SHARE:
		return "video"
	case livekit.TrackSource_MICROPHONE, livekit.TrackSource_SCREEN_SHARE_AUDIO:
		return "audio"
	default:
		return "unknown"
	}
}

func mediaCapsRtcpFeedback(self *gst.Bin, caps *gst.Caps) *gst.Caps {
	for i := range caps.GetSize() {
		structure := caps.GetStructureAt(i)
		if !structure.HasField("rtcp-fb-nack-pli") {
			if err := structure.SetBool("rtcp-fb-nack-pli", true); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set rtcp-fb-nack-pli attribute on caps structure\nerr=%v", err))
			}
		}
		if !structure.HasField("rtcp-fb-ccm-fir") {
			if err := structure.SetBool("rtcp-fb-ccm-fir", true); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set rtcp-fb-ccm-fir attribute on caps structure\nerr=%v", err))
			}
		}
		if !structure.HasField("rtcp-fb-ccm-tmmbr") {
			if err := structure.SetBool("rtcp-fb-ccm-tmmbr", true); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set rtcp-fb-ccm-tmmbr attribute on caps structure\nerr=%v", err))
			}
		}
	}
	return caps
}

func sessionBandwidthKbps(msg *gstsdp.Message) int {
	tias, as := 0, 0
	for i := 0; i < msg.BandwidthsLen(); i++ {
		bw := msg.GetBandwidth(i)
		if bw == nil {
			continue
		}
		switch bw.BWType() {
		case "TIAS":
			tias = int(bw.Value() / 1000)
		case "AS":
			as = int(bw.Value())
		}
	}
	if tias > 0 {
		return tias
	}
	return as
}

func mediaBandwidthKbps(media *gstsdp.Media) int {
	tias, as := 0, 0
	for i := 0; i < media.BandwidthsLen(); i++ {
		bw := media.GetBandwidth(i)
		if bw == nil {
			continue
		}
		switch bw.BWType() {
		case "TIAS":
			tias = int(bw.Value() / 1000)
		case "AS":
			as = int(bw.Value())
		}
	}
	if tias > 0 {
		return tias
	}
	return as
}

func (e *SipBin) selectCapsForMedia(self *gst.Bin, media *gstsdp.Media, kind livekit.TrackSource) (*gst.Caps, error) {
	bwKbps := mediaBandwidthKbps(media)
	mediaCaps := make([]*gst.Caps, 0, media.FormatsLen())
	for _, format := range media.Formats() {
		pt, err := strconv.Atoi(format)
		if err != nil {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Invalid format for media\nformat=%s\nmedia=%s\nerr=%v", format, media.GetMedia(), err))
			continue
		}
		caps, err := media.GetCaps(pt)
		if err != nil || caps.GetSize() == 0 {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to get caps for format and payload type\nformat=%s\npt=%d\nerr=%v", format, pt, err))
			continue
		}
		caps.GetStructureAt(0).SetName("application/x-rtp")
		// caps.GetStructureAt(0).RemoveValue("proto") // TODO: properly handle srtp if we want to support it

		switch kind {
		case livekit.TrackSource_CAMERA, livekit.TrackSource_SCREEN_SHARE:
			caps = mediaCapsRtcpFeedback(self, caps)
		}
		caps = mediaCapsFixBareFmtp(caps)

		if bwKbps > 0 && (kind == livekit.TrackSource_CAMERA || kind == livekit.TrackSource_SCREEN_SHARE) {
			if err := caps.GetStructureAt(0).SetString("max-bandwidth", strconv.Itoa(bwKbps)); err != nil {
				self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set max-bandwidth on caps\nerr=%v", err))
			}
		}

		info := rtp.PayloadInfoForPt(uint8(pt))
		if info != nil && info.PayloadType() < 96 {
			encodingName, err := caps.GetStructureAt(0).GetString("encoding-name")
			if err != nil || encodingName != info.EncodingName() {
				if err := caps.GetStructureAt(0).SetString("encoding-name", info.EncodingName()); err != nil {
					self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to set encoding-name attribute on caps\nerr=%v", err))
				}
			}
		}

		e.ptMu.Lock()
		if existing, exist := e.PtMap[kind][uint8(pt)]; exist && existing != nil && !existing.IsEqual(caps) {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Received duplicate caps for payload type\npt=%d\nexisting=%s\nnew=%s", pt, existing.String(), caps.String()))
		}
		e.PtMap[kind][uint8(pt)] = caps
		e.ptMu.Unlock()

		mediaCaps = append(mediaCaps, caps)
	}

	mediaCaps = dropH264Mode0(mediaCaps)
	if len(mediaCaps) == 0 {
		return nil, fmt.Errorf("no caps found for media %s", media.GetMedia())
	}

	res := gst.NewEmptyCaps()
	for _, formatCaps := range e.formats {
		leftover := make([]*gst.Caps, 0, len(mediaCaps))
		for _, caps := range mediaCaps {
			self.Log(CAT, gst.LevelTrace, fmt.Sprintf("Intersecting media caps with format caps\nmedia_caps=%s\nformat_caps=%s", caps.String(), formatCaps.String()))
			icaps := caps.IntersectFull(formatCaps, gst.CapsIntersectFirst)
			if icaps != nil && !icaps.IsEmpty() {
				self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Found compatible caps for media\nsource=%s\ncaps=%s", kind.String(), icaps.String()))
				res.Append(caps.Copy())
			} else {
				leftover = append(leftover, caps)
			}
		}
		mediaCaps = leftover
	}

	if res.IsEmpty() {
		return nil, fmt.Errorf("no compatible caps found for media %s: %s", media.GetMedia(), media.AsText())
	}
	return res, nil
}

func h264PacketizationMode(caps *gst.Caps) (string, bool) {
	st := caps.GetStructureAt(0)
	name, err := st.GetString("encoding-name")
	if err != nil || !strings.EqualFold(name, "H264") {
		return "", false
	}
	mode, err := st.GetString("packetization-mode")
	if err != nil || mode == "" {
		mode = "0"
	}
	return mode, true
}

func dropH264Mode0(mediaCaps []*gst.Caps) []*gst.Caps {
	hasMode1 := false
	for _, caps := range mediaCaps {
		if mode, ok := h264PacketizationMode(caps); ok && mode == "1" {
			hasMode1 = true
			break
		}
	}
	if !hasMode1 {
		return mediaCaps
	}
	out := make([]*gst.Caps, 0, len(mediaCaps))
	for _, caps := range mediaCaps {
		if mode, ok := h264PacketizationMode(caps); ok && mode != "1" {
			continue
		}
		out = append(out, caps)
	}
	return out
}

func (e *SipBin) makeTrackMedia(self *gst.Bin, track *SipTrack, caps *gst.Caps) (*gstsdp.Media, error) {
	if caps == nil {
		caps = track.Caps
	}
	if caps == nil {
		return nil, fmt.Errorf("no caps available for track media")
	}

	caps = mediaCapsOpusFmtp(self, e.normalizeEncodingName(self, track.Kind, caps))

	self.Log(CAT, gst.LevelDebug, fmt.Sprintf("Creating media for track\ntrack=%d\ncaps=%s", track.Idx, caps.String()))

	media, err := gstsdp.NewMedia()
	if err != nil {
		return nil, fmt.Errorf("failed to create SDP media: %w", err)
	}
	if ret := gstsdp.MediaSetFromCaps(caps, media); ret != gstsdp.SDPResultOk {
		return nil, fmt.Errorf("failed to set media from caps: %v", ret)
	}
	for i := range caps.GetSize() - 1 {
		structure := caps.GetStructureAt(i + 1)
		if ret := gstsdp.MediaAddMediaFromStructure(structure, media); ret != gstsdp.SDPResultOk {
			return nil, fmt.Errorf("failed to add media from structure: %v", ret)
		}
	}
	mediaAddTelephoneEventFmtp(self, media, caps)

	if ret := media.SetPortInfo(uint(track.rtpConn.LocalAddr().(*net.UDPAddr).Port), 1); ret != gstsdp.SDPResultOk {
		return nil, fmt.Errorf("failed to set port info on media: %v", ret)
	}
	if ret := media.SetProto(track.Proto); ret != gstsdp.SDPResultOk {
		return nil, fmt.Errorf("failed to set proto on media: %v", ret)
	}

	switch track.Kind {
	case livekit.TrackSource_CAMERA, livekit.TrackSource_SCREEN_SHARE:
		if ret := media.AddAttribute("rtcp-fb", "* nack pli"); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add rtcp-fb attribute to media\nerr=%v", ret))
		}
		if ret := media.AddAttribute("rtcp-fb", "* ccm fir"); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add rtcp-fb attribute to media\nerr=%v", ret))
		}
		if ret := media.AddAttribute("rtcp-fb", "* ccm tmmbr"); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add rtcp-fb attribute to media\nerr=%v", ret))
		}
	}

	if ret := media.AddAttribute("rtcp", strconv.Itoa(track.rtcpConn.LocalAddr().(*net.UDPAddr).Port)); ret != gstsdp.SDPResultOk {
		return nil, fmt.Errorf("failed to add rtcp attribute to media: %v", err)
	}

	switch track.Kind {
	case livekit.TrackSource_MICROPHONE, livekit.TrackSource_SCREEN_SHARE_AUDIO:
		mediaAddPtime(self, media)
	}

	switch track.Kind {
	case livekit.TrackSource_SCREEN_SHARE, livekit.TrackSource_SCREEN_SHARE_AUDIO:
		if ret := media.AddAttribute("content", "slides"); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add content attribute to media\nerr=%v", ret))
		}
	case livekit.TrackSource_CAMERA:
		if ret := media.AddAttribute("content", "main"); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add content attribute to media\nerr=%v", ret))
		}
	}

	if !track.recv && !track.send {
		if ret := media.AddAttribute("inactive", ""); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add inactive attribute to media\nerr=%v", ret))
		}
	} else if track.recv && !track.send {
		if ret := media.AddAttribute("recvonly", ""); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add direction attribute to media\nerr=%v", ret))
		}
	} else if !track.recv && track.send {
		if ret := media.AddAttribute("sendonly", ""); ret != gstsdp.SDPResultOk {
			self.Log(CAT, gst.LevelWarning, fmt.Sprintf("Failed to add direction attribute to media\nerr=%v", ret))
		}
	}

	return media, nil
}
