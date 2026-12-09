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

package sipbin

import (
	"testing"
	"time"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"

	"github.com/livekit/sip/pkg/sip/pipeline/elements/testutils"
)

func goSipBin(t *testing.T, f *sipBinFixture) *SipBin {
	t.Helper()
	e, ok := glib.FromObjectUnsafePrivate(f.sipbin.Unsafe()).(*SipBin)
	if !ok {
		t.Fatal("sipbin element is not a *SipBin")
	}
	return e
}

func TestTransactionPending_ReadDuringTransaction(t *testing.T) {
	defer testutils.AssertNoLeaks(t)

	f := newFixture(t, []*gst.Caps{pcmuCaps(), h264Caps()})
	e := goSipBin(t, f)

	unlock, err := e.transaction.WaitReady()
	if err != nil {
		t.Fatalf("failed to start a transaction: %v", err)
	}
	e.transaction.SetPending(TransactionPendingKindAnswer)

	done := make(chan any, 1)
	go func() {
		val, _ := f.sipbin.GetProperty("transaction-pending")
		done <- val
	}()

	select {
	case val := <-done:
		unlock()
		if val != int(TransactionPendingKindAnswer) {
			t.Errorf("expected transaction-pending=%d (Answer), got %v", TransactionPendingKindAnswer, val)
		}
	case <-time.After(2 * time.Second):
		unlock()
		<-done
		t.Fatal("transaction-pending read blocked by the transaction in progress")
	}

	f.close()
}

func TestTransactionPending_SipBinLockFreeAfterReadDuringTransaction(t *testing.T) {
	defer testutils.AssertNoLeaks(t)

	f := newFixture(t, []*gst.Caps{pcmuCaps(), h264Caps()})
	e := goSipBin(t, f)

	unlock, err := e.transaction.WaitReady()
	if err != nil {
		t.Fatalf("failed to start a transaction: %v", err)
	}

	read := make(chan struct{})
	go func() {
		_, _ = f.sipbin.GetProperty("transaction-pending")
		close(read)
	}()

	locked := make(chan struct{})
	go func() {
		select {
		case <-read:
		case <-time.After(2 * time.Second):
		}
		e.mu.Lock()
		e.mu.Unlock()
		close(locked)
	}()

	select {
	case <-locked:
		unlock()
	case <-time.After(5 * time.Second):
		unlock()
		<-locked
		t.Fatal("sipbin lock held by a transaction-pending read waiting for the transaction in progress")
	}
	<-read

	f.close()
}
