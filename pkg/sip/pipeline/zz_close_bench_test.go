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

package pipeline

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"
	"github.com/go-gst/go-gst/gst/gstsdp"
	"github.com/livekit/protocol/logger"
	"github.com/stretchr/testify/require"

	"github.com/livekit/sip/pkg/sip/pipeline/elements/apperror"
	"github.com/livekit/sip/pkg/sip/pipeline/threadinfo"
)

func benchSDP(audio, video, extra string) string {
	return strings.Join([]string{
		"v=0",
		"o=- 1 1 IN IP4 127.0.0.1",
		"s=bench",
		"c=IN IP4 127.0.0.1",
		"t=0 0",
		"m=audio " + audio + " RTP/AVP 0 101",
		"a=rtpmap:0 PCMU/8000",
		"a=rtpmap:101 telephone-event/8000",
		"a=fmtp:101 0-15" + extra,
		"m=video " + video + " RTP/AVP 97",
		"a=rtpmap:97 H264/90000",
		"a=fmtp:97 profile-level-id=42e01f;packetization-mode=1",
		"a=content:main" + extra,
		"m=application 40004 UDP/BFCP *",
		"a=floorctrl:c-s",
		"a=confid:1",
		"a=userid:2",
		"a=floorid:1 mstrm:3",
		"a=bfcpver:1",
		"",
	}, "\r\n")
}

var (
	benchOffer        = benchSDP("40000", "40002", "")
	benchHoldOffer    = benchSDP("40000", "40002", "\r\na=inactive")
	benchRemovedOffer = benchSDP("0", "0", "")
)

type benchCall struct {
	p     *Pipeline
	audio int
}

type benchResources struct {
	goroutines int
	threads    int
	fds        int
}

func countEntries(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return -1
	}
	return len(entries)
}

func nativeThreads() int {
	comm, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		return -1
	}
	snap, err := threadinfo.Take()
	if err != nil {
		return -1
	}
	goThreads := strings.TrimSpace(string(comm))
	n := 0
	for name, threads := range snap {
		if name != goThreads {
			n += len(threads)
		}
	}
	return n
}

func benchSnapshot() benchResources {
	for range 3 {
		runtime.GC()
		time.Sleep(100 * time.Millisecond)
	}
	return benchResources{
		goroutines: runtime.NumGoroutine(),
		threads:    nativeThreads(),
		fds:        countEntries("/proc/self/fd"),
	}
}

func answerPorts(t *testing.T, answer string) []int {
	t.Helper()
	msg, err := gstsdp.ParseSDPMessage(answer)
	require.NoError(t, err)
	var ports []int
	for i := range msg.MediasLen() {
		media := msg.Media(i)
		port := int(media.GetPort())
		if port == 0 {
			continue
		}
		ports = append(ports, port)
		if media.GetMedia() != "application" {
			ports = append(ports, port+1)
		}
	}
	return ports
}

func sendDeviceAudio(t *testing.T, port int) {
	t.Helper()
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port})
	require.NoError(t, err)
	defer conn.Close()
	pkt := make([]byte, 12+160)
	pkt[0] = 0x80
	binary.BigEndian.PutUint32(pkt[8:12], 0x11223344)
	for i := range 50 {
		binary.BigEndian.PutUint16(pkt[2:4], uint16(1000+i))
		binary.BigEndian.PutUint32(pkt[4:8], uint32(i*160))
		_, _ = conn.Write(pkt)
		time.Sleep(20 * time.Millisecond)
	}
}

func startBenchCall(t *testing.T, ctx context.Context, name string) (*benchCall, []int) {
	t.Helper()
	p, err := New(ctx, logger.GetLogger(), SipOpt{
		IP:                   "127.0.0.1",
		PortStart:            31000,
		PortEnd:              31999,
		VideoWidth:           640,
		VideoHeight:          360,
		Framerate:            15,
		ScreenshareWidth:     640,
		ScreenshareHeight:    360,
		ScreenshareFramerate: 5,
		Lang:                 "fr",
	}, "bench-"+name)
	require.NoError(t, err)
	require.NoError(t, p.SetState(gst.StateReady))
	answer, err := p.EmitOfferSDP(benchOffer)
	require.NoError(t, err)
	require.NoError(t, p.EmitAckSDP(""))
	require.NoError(t, p.SetState(gst.StatePlaying))
	ports := answerPorts(t, answer)
	require.NotEmpty(t, ports)
	call := &benchCall{p: p, audio: ports[0]}
	sendDeviceAudio(t, call.audio)
	return call, ports
}

func runBenchCall(t *testing.T, name string, end func(*testing.T, *benchCall)) ([]*glib.WeakRef, []int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	call, ports := startBenchCall(t, ctx, name)
	elems, err := call.p.Pipeline().GetElementsRecursive()
	require.NoError(t, err)
	refs := []*glib.WeakRef{glib.WeakRefInit(call.p.Pipeline())}
	for _, e := range elems {
		refs = append(refs, glib.WeakRefInit(e))
	}
	elems = nil

	end(t, call)
	require.Eventually(t, call.p.closeDone.IsBroken, time.Minute, 50*time.Millisecond, "%s: pipeline close did not finish", name)
	return refs, ports
}

func endBye(t *testing.T, c *benchCall) {
	require.NoError(t, c.p.Close())
}

func endHoldResume(t *testing.T, c *benchCall) {
	_, err := c.p.EmitOfferSDP(benchHoldOffer)
	require.NoError(t, err)
	require.NoError(t, c.p.EmitAckSDP(""))
	_, err = c.p.EmitOfferSDP("")
	require.NoError(t, err)
	require.NoError(t, c.p.EmitAckSDP(benchOffer))
	sendDeviceAudio(t, c.audio)
	require.NoError(t, c.p.Close())
}

func endMediaRemoved(t *testing.T, c *benchCall) {
	_, err := c.p.EmitOfferSDP(benchRemovedOffer)
	require.NoError(t, err)
	require.NoError(t, c.p.EmitAckSDP(""))
	require.NoError(t, c.p.Close())
}

func endOfferAborted(t *testing.T, c *benchCall) {
	_, err := c.p.EmitCreateOfferSDP()
	require.NoError(t, err)
	require.NoError(t, c.p.EmitOfferAborted())
	require.NoError(t, c.p.Close())
}

func endFatalError(t *testing.T, c *benchCall) {
	c.p.SipIo.SipBin.ErrorMessage(apperror.AppErrorDomain, apperror.AppFatalError, "bench fatal error", "")
}

func endRoomJoinFailed(t *testing.T, c *benchCall) {
	require.Error(t, c.p.ConnectRoom("ws://127.0.0.1:1", "bench-token", nil))
	require.NoError(t, c.p.Close())
}

func TestCloseReleasesEverything(t *testing.T) {
	rounds, _ := strconv.Atoi(os.Getenv("LKSIP_CLOSE_BENCH_ROUNDS"))
	if rounds <= 0 {
		t.Skip("LKSIP_CLOSE_BENCH_ROUNDS not set")
	}
	endings := []struct {
		name string
		end  func(*testing.T, *benchCall)
	}{
		{"bye", endBye},
		{"hold-resume", endHoldResume},
		{"media-removed", endMediaRemoved},
		{"offer-aborted", endOfferAborted},
		{"fatal-error", endFatalError},
		{"room-join-failed", endRoomJoinFailed},
	}

	runBenchCall(t, "warmup", endBye)
	base := benchSnapshot()
	parkedBefore := ParkedPipelines()
	t.Logf("baseline: %+v", base)

	var refs []*glib.WeakRef
	var ports []int
	for round := range rounds {
		for _, ending := range endings {
			r, p := runBenchCall(t, ending.name+"-"+strconv.Itoa(round), ending.end)
			refs = append(refs, r...)
			ports = append(ports, p...)
		}
	}

	var last benchResources
	alive := func() int {
		n := 0
		for _, ref := range refs {
			if ref.Get() != nil {
				n++
			}
		}
		return n
	}
	held := func() []int {
		var out []int
		for _, port := range ports {
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port})
			if err != nil {
				out = append(out, port)
				continue
			}
			conn.Close()
		}
		return out
	}
	require.Eventually(t, func() bool {
		last = benchSnapshot()
		return last.goroutines <= base.goroutines+2 &&
			last.fds <= base.fds &&
			last.threads <= base.threads+4 &&
			alive() == 0 &&
			len(held()) == 0
	}, time.Minute, time.Second, "resources not released: baseline %+v, now %+v, elements alive %d, ports held %v", base, last, alive(), held())
	t.Logf("after %d calls: %+v", rounds*len(endings), last)
	require.Equal(t, parkedBefore, ParkedPipelines(), "pipelines parked")
}
