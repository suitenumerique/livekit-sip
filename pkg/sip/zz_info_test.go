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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/livekit/protocol/logger"
	"github.com/livekit/sipgo/sip"

	"github.com/livekit/sip/pkg/sip/pipeline"
)

func TestParseDTMFRelay(t *testing.T) {
	for _, tc := range []struct {
		body   string
		number int
		ok     bool
	}{
		{"Signal=5\r\nDuration=160\r\n", 5, true},
		{"Signal= 0\nDuration=100\n", 0, true},
		{"signal=*\r\nduration=250", 10, true},
		{"Signal=#\r\nDuration=250", 11, true},
		{"Signal=10\r\nDuration=250", 10, true},
		{"Signal=11\r\nDuration=250", 11, true},
		{"Duration=160\r\nSignal=9\r\n", 9, true},
		{"Signal=A\r\nDuration=160", 0, false},
		{"Signal=\r\nDuration=160", 0, false},
		{"Duration=160", 0, false},
		{"garbage", 0, false},
	} {
		number, ok := parseDTMFRelay([]byte(tc.body))
		require.Equal(t, tc.ok, ok, "body %q", tc.body)
		require.Equal(t, tc.number, number, "body %q", tc.body)
	}
}

func TestDTMFSignalNumber(t *testing.T) {
	for _, tc := range []struct {
		body   string
		number int
		ok     bool
	}{
		{"7", 7, true},
		{"7\r\n", 7, true},
		{"*", 10, true},
		{"#", 11, true},
		{"D", 0, false},
		{"12", 0, false},
		{"", 0, false},
	} {
		number, ok := dtmfSignalNumber(tc.body)
		require.Equal(t, tc.ok, ok, "body %q", tc.body)
		require.Equal(t, tc.number, number, "body %q", tc.body)
	}
}

func TestHasPictureFastUpdate(t *testing.T) {
	require.True(t, hasPictureFastUpdate([]byte(`<?xml version="1.0" encoding="utf-8" ?>
<media_control>
  <vc_primitive>
    <to_encoder>
      <picture_fast_update/>
    </to_encoder>
  </vc_primitive>
</media_control>`)))
	require.True(t, hasPictureFastUpdate([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?><media_control><vc_primitive><to_encoder><picture_fast_update></picture_fast_update></to_encoder><stream_id>2</stream_id></vc_primitive></media_control>`)))
	require.False(t, hasPictureFastUpdate([]byte(`<media_control><general_error>unsupported</general_error></media_control>`)))
	require.False(t, hasPictureFastUpdate([]byte(`picture_fast_update`)))
	require.False(t, hasPictureFastUpdate([]byte(`<media_control><vc_primitive>`)))
}

func TestInfoResponse(t *testing.T) {
	log := logger.NewTestLogger(t)
	newInfo := func(contentType, body string) *sip.Request {
		req := sip.NewRequest(sip.INFO, sip.Uri{Scheme: "sip", User: "test", Host: "127.0.0.1"})
		callID := sip.CallIDHeader("info-test")
		req.AppendHeader(&callID)
		req.AppendHeader(&sip.CSeqHeader{SeqNo: 2, MethodName: sip.INFO})
		if contentType != "" {
			req.AppendHeader(sip.NewHeader("Content-Type", contentType))
		}
		req.SetBody([]byte(body))
		return req
	}

	for _, tc := range []struct {
		contentType string
		body        string
		code        sip.StatusCode
	}{
		{"", "", sip.StatusOK},
		{"application/dtmf-relay", "Signal=5\r\nDuration=160\r\n", sip.StatusOK},
		{"Application/DTMF-Relay; charset=utf-8", "Signal=#\r\n", sip.StatusOK},
		{"application/dtmf-relay", "Signal=A\r\n", sip.StatusOK},
		{"application/dtmf", "3", sip.StatusOK},
		{"application/media_control+xml", "<media_control><vc_primitive><to_encoder><picture_fast_update/></to_encoder></vc_primitive></media_control>", sip.StatusOK},
		{"application/media_control+xml", "<media_control/>", sip.StatusOK},
		{"text/plain", "hello", sip.StatusUnsupportedMediaType},
		{"", "Signal=5", sip.StatusUnsupportedMediaType},
	} {
		resp := infoResponse(log, nil, newInfo(tc.contentType, tc.body))
		require.Equal(t, tc.code, resp.StatusCode, "content type %q body %q", tc.contentType, tc.body)
		if tc.code == sip.StatusUnsupportedMediaType {
			require.NotNil(t, resp.GetHeader("Accept"))
		}
	}
}

func TestInfoDialogs(t *testing.T) {
	st := NewServiceTest(t, nil)
	call, _ := st.CreateInboundCall(t)

	req := call.NewRequest(sip.INFO)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
	req.SetBody([]byte("Signal=5\r\nDuration=160\r\n"))
	resp := st.TestUA.TransactionRequest(t, req, true)
	require.Equal(t, sip.StatusOK, resp.StatusCode, "INFO in a known dialog")

	unknown := newTestCall(st.TestUA, true)
	resp = st.TestUA.TransactionRequest(t, unknown.NewRequest(sip.INFO), true)
	require.Equal(t, sip.StatusCallTransactionDoesNotExists, resp.StatusCode, "INFO in an unknown dialog")

	outside := newTestCall(st.TestUA, false)
	resp = st.TestUA.TransactionRequest(t, outside.NewRequest(sip.INFO), true)
	require.Equal(t, sip.StatusCallTransactionDoesNotExists, resp.StatusCode, "INFO outside a dialog")
}

func TestDTMFPairs(t *testing.T) {
	t0 := time.Now()
	ev := func(nb, method int, ms int) pipeline.DTMFEvent {
		return pipeline.DTMFEvent{Number: nb, Method: method, At: t0.Add(time.Duration(ms) * time.Millisecond)}
	}
	const rtp, inband, info = 1, 2, dtmfMethodInfo
	run := func(events ...pipeline.DTMFEvent) []int {
		var (
			accepted []int
			last     pipeline.DTMFEvent
			pairs    dtmfPairs
		)
		for _, e := range events {
			if pairs.drop(&last, e) {
				continue
			}
			if _, dup := duplicateDTMF(last, e); dup {
				continue
			}
			accepted = append(accepted, e.Number)
			last = e
			pairs.add(e)
		}
		return accepted
	}

	require.Equal(t, []int{5, 5}, run(
		ev(5, rtp, 0), ev(5, rtp, 28), ev(5, rtp, 58), ev(5, info, 150),
		ev(5, rtp, 400), ev(5, info, 520),
	), "RFC 4733 first, then INFO")
	require.Equal(t, []int{1}, run(
		ev(1, info, 0), ev(1, rtp, 80), ev(1, rtp, 108), ev(1, rtp, 138),
	), "INFO first, then RFC 4733 repeats")
	require.Equal(t, []int{5, 5, 5}, run(
		ev(5, info, 0), ev(5, info, 250), ev(5, info, 500),
	), "INFO only")
	require.Equal(t, []int{1, 2}, run(
		ev(1, rtp, 0), ev(2, rtp, 150), ev(1, info, 200), ev(2, info, 350),
	), "interleaved keys")
	require.Equal(t, []int{3}, run(
		ev(3, inband, 0), ev(3, info, 120),
	), "inband then INFO")
	require.Equal(t, []int{7, 7}, run(
		ev(7, rtp, 0), ev(7, info, 600),
	), "INFO later than the window")
	require.Equal(t, []int{4, 4}, run(
		ev(4, rtp, 0), ev(4, rtp, 300),
	), "RFC 4733 only")
}
