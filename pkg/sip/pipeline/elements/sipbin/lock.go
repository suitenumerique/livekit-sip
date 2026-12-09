package sipbin

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrTransactionClosed = fmt.Errorf("transaction closed")
	ErrTransactionBusy   = fmt.Errorf("transaction busy")
)

type TransactionPendingKind int

const (
	TransactionPendingKindNone TransactionPendingKind = iota
	TransactionPendingKindAck
	TransactionPendingKindAnswer
)

func NewSipTransaction() *SipTransaction {
	t := &SipTransaction{done: make(chan struct{})}
	t.cond = sync.NewCond(&t.mu)
	t.pending.Store(int32(TransactionPendingKindNone))
	return t
}

type SipTransaction struct {
	mu      sync.Mutex
	cond    *sync.Cond
	active  bool
	pending atomic.Int32
	closed  bool
	done    chan struct{}
}

func (t *SipTransaction) WaitReady() (unlock func(), err error) {
	return t.waitReady(time.Time{})
}

// WaitReadyTimeout is WaitReady with a deadline: returns ErrTransactionBusy if
// the transaction is still active after d.
func (t *SipTransaction) WaitReadyTimeout(d time.Duration) (unlock func(), err error) {
	return t.waitReady(time.Now().Add(d))
}

func (t *SipTransaction) waitReady(deadline time.Time) (unlock func(), err error) {
	if !deadline.IsZero() {
		// Wake waiters at the deadline.
		timer := time.AfterFunc(time.Until(deadline), func() {
			t.mu.Lock()
			t.cond.Broadcast()
			t.mu.Unlock()
		})
		defer timer.Stop()
	}

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, ErrTransactionClosed
	}
	for t.active {
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			t.mu.Unlock()
			return nil, ErrTransactionBusy
		}
		t.cond.Wait()
		if t.closed {
			t.mu.Unlock()
			return nil, ErrTransactionClosed
		}
	}
	t.active = true
	t.pending.Store(int32(TransactionPendingKindNone))
	return func() {
		if t.Pending() == TransactionPendingKindNone {
			t.active = false
			t.cond.Broadcast()
		}
		t.mu.Unlock()
	}, nil
}

func (t *SipTransaction) SetPending(kind TransactionPendingKind) {
	// do we need to handle ack timeout here?
	t.pending.Store(int32(kind))
}

func (t *SipTransaction) Pending() TransactionPendingKind {
	return TransactionPendingKind(t.pending.Load())
}

func (t *SipTransaction) Ack(kind TransactionPendingKind) (unlock func(), err error) {
	t.mu.Lock()

	if pending := t.Pending(); pending != kind {
		t.mu.Unlock()
		return nil, fmt.Errorf("transaction pending kind mismatch: got %v, expected %v", pending, kind)
	}

	t.active = true
	t.pending.Store(int32(TransactionPendingKindNone))
	return func() {
		if t.Pending() == TransactionPendingKindNone {
			t.active = false
			t.cond.Broadcast()
		}
		t.mu.Unlock()
	}, nil
}

// TakeOverIfPending resets a transaction whose pending == kind to idle,
// returning true if it did.
func (t *SipTransaction) TakeOverIfPending(kind TransactionPendingKind) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.Pending() != kind {
		return false
	}
	t.active = false
	t.pending.Store(int32(TransactionPendingKindNone))
	t.cond.Broadcast()
	return true
}

func (t *SipTransaction) ReleaseIfPending(kind TransactionPendingKind, current func() bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.Pending() != kind || !current() {
		return false
	}
	t.active = false
	t.pending.Store(int32(TransactionPendingKindNone))
	t.cond.Broadcast()
	return true
}

func (t *SipTransaction) Close() {
	t.mu.Lock()
	if !t.closed && t.done != nil {
		close(t.done)
	}
	t.closed = true
	t.cond.Broadcast()
	t.mu.Unlock()
}

func (t *SipTransaction) Closed() <-chan struct{} {
	return t.done
}
