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

package sip

import (
	"bytes"
	"encoding/xml"
	"io"
	"log/slog"
	"strings"

	"github.com/livekit/protocol/logger"
	"github.com/livekit/sipgo/sip"
)

const (
	contentTypeDTMFRelay    = "application/dtmf-relay"
	contentTypeDTMF         = "application/dtmf"
	contentTypeMediaControl = "application/media_control+xml"
)

var infoAcceptHeader = sip.NewHeader("Accept", strings.Join([]string{contentTypeDTMFRelay, contentTypeDTMF, contentTypeMediaControl}, ", "))

func (s *Server) onInfo(log *slog.Logger, req *sip.Request, tx sip.ServerTransaction) {
	tag, err := GetLocalTagUAS(req)
	if err == nil && tag != "" {
		s.cmu.RLock()
		c := s.byLocalTag[tag]
		s.cmu.RUnlock()
		if c != nil {
			var medias *MediaOrchestrator
			if c.mmu.TryLock() {
				medias = c.medias
				c.mmu.Unlock()
			}
			_ = tx.Respond(infoResponse(c.log(), medias, req))
			return
		}
		if s.sipUnhandled != nil && s.sipUnhandled(req, tx) {
			return
		}
	}
	s.log.Infow("INFO for non-existent call", "callID", tag)
	_ = tx.Respond(sip.NewResponseFromRequest(req, sip.StatusCallTransactionDoesNotExists, "Call does not exist", nil))
}

func (c *Client) onInfo(req *sip.Request, tx sip.ServerTransaction) bool {
	tag, _ := GetLocalTagUAS(req)
	c.cmu.Lock()
	call := c.activeCalls[tag]
	c.cmu.Unlock()
	if call == nil {
		return false
	}
	_ = tx.Respond(infoResponse(call.log, call.medias, req))
	return true
}

func infoResponse(log logger.Logger, medias *MediaOrchestrator, req *sip.Request) *sip.Response {
	body := req.Body()
	if len(bytes.TrimSpace(body)) == 0 {
		return sip.NewResponseFromRequest(req, sip.StatusOK, "OK", nil)
	}
	contentType := infoContentType(req)
	switch contentType {
	case contentTypeDTMFRelay, contentTypeDTMF:
		var (
			number int
			ok     bool
		)
		if contentType == contentTypeDTMFRelay {
			number, ok = parseDTMFRelay(body)
		} else {
			number, ok = dtmfSignalNumber(string(body))
		}
		if !ok {
			log.Infow("Ignoring INFO with an unsupported DTMF signal", "contentType", contentType)
			break
		}
		log.Infow("Received DTMF via SIP INFO", "contentType", contentType)
		if medias != nil {
			medias.InfoDTMF(number)
		}
	case contentTypeMediaControl:
		if !hasPictureFastUpdate(body) {
			log.Infow("Ignoring INFO media control without picture fast update")
			break
		}
		log.Infow("Received picture fast update via SIP INFO")
		if medias != nil {
			medias.ForceKeyframeToDevice()
		}
	default:
		log.Infow("Rejecting INFO with an unsupported content type", "contentType", contentType)
		r := sip.NewResponseFromRequest(req, sip.StatusUnsupportedMediaType, "Unsupported Media Type", nil)
		r.AppendHeader(sip.HeaderClone(infoAcceptHeader))
		return r
	}
	return sip.NewResponseFromRequest(req, sip.StatusOK, "OK", nil)
}

func infoContentType(req *sip.Request) string {
	h := req.ContentType()
	if h == nil {
		return ""
	}
	v, _, _ := strings.Cut(h.Value(), ";")
	return strings.ToLower(strings.TrimSpace(v))
}

func parseDTMFRelay(body []byte) (int, bool) {
	for _, line := range strings.Split(string(body), "\n") {
		key, value, found := strings.Cut(line, "=")
		if !found || !strings.EqualFold(strings.TrimSpace(key), "Signal") {
			continue
		}
		return dtmfSignalNumber(value)
	}
	return 0, false
}

func dtmfSignalNumber(signal string) (int, bool) {
	switch s := strings.TrimSpace(signal); s {
	case "*", "10":
		return 10, true
	case "#", "11":
		return 11, true
	default:
		if len(s) == 1 && s[0] >= '0' && s[0] <= '9' {
			return int(s[0] - '0'), true
		}
		return 0, false
	}
}

func hasPictureFastUpdate(body []byte) bool {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if el, ok := tok.(xml.StartElement); ok && el.Name.Local == "picture_fast_update" {
			return true
		}
	}
}
