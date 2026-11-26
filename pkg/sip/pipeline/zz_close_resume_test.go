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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-gst/go-gst/gst"
	"github.com/stretchr/testify/require"
)

// TestCloseResumingAfterEarlyCleanup holds the streaming thread behind the SIP
// bin output so that Close times out on the SIP bin step and runs the early
// cleanup, which resets the chains. The thread is released once the cleanup
// returns, and Close must finish the remaining steps.
func TestCloseResumingAfterEarlyCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("runs through every close timeout, about 30 s")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	call, _ := startBenchCall(t, ctx, "resume-after-cleanup")
	p := call.p

	var armed atomic.Bool
	var enteredOnce sync.Once
	entered := make(chan struct{})
	release := make(chan struct{})
	srcPads, err := p.SipIo.SipBin.GetSrcPads()
	require.NoError(t, err)
	var pads []*gst.Pad
	for _, pad := range srcPads {
		if strings.HasPrefix(pad.GetName(), "recv_rtp_src_") {
			pads = append(pads, pad)
		}
	}
	require.NotEmpty(t, pads)
	for _, pad := range pads {
		pad.AddProbe(gst.PadProbeTypeBuffer, func(*gst.Pad, *gst.PadProbeInfo) gst.PadProbeReturn {
			if armed.Load() {
				enteredOnce.Do(func() { close(entered) })
				<-release
			}
			return gst.PadProbeOK
		})
	}

	cleanup := p.cleanup
	p.cleanup = func() error {
		err := cleanup()
		close(release)
		return err
	}

	armed.Store(true)
	sendMoreDeviceAudio(t, call.audio)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no device audio reached the SIP bin output")
	}

	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(time.Minute):
		t.Fatal("Close did not return")
	}
}

// sendMoreDeviceAudio continues the device audio stream sent by startBenchCall.
func sendMoreDeviceAudio(t *testing.T, port int) {
	t.Helper()
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port})
	require.NoError(t, err)
	defer conn.Close()
	pkt := make([]byte, 12+160)
	pkt[0] = 0x80
	binary.BigEndian.PutUint32(pkt[8:12], 0x11223344)
	for i := 50; i < 100; i++ {
		binary.BigEndian.PutUint16(pkt[2:4], uint16(1000+i))
		binary.BigEndian.PutUint32(pkt[4:8], uint32(i*160))
		_, _ = conn.Write(pkt)
		time.Sleep(20 * time.Millisecond)
	}
}

func promptFd(t *testing.T) int {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "prompt")
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	return int(f.Fd())
}

func TestPlayAudioAfterChainsClosed(t *testing.T) {
	pl, err := gst.NewPipeline("play-after-cleanup")
	require.NoError(t, err)
	p := &Pipeline{pipeline: pl}

	err = p.PlayAudio(context.Background(), promptFd(t))
	require.ErrorIs(t, err, ErrPipelineClosed)
}

func TestPlayAudioOnClosingPipeline(t *testing.T) {
	pl, err := gst.NewPipeline("play-while-closing")
	require.NoError(t, err)
	controller, err := gst.NewElement("fakesink")
	require.NoError(t, err)
	p := &Pipeline{pipeline: pl, IOManager: &IOManager{LivekitController: controller}}
	p.closed.Break()

	err = p.PlayAudio(context.Background(), promptFd(t))
	require.ErrorIs(t, err, ErrPipelineClosed)
}
