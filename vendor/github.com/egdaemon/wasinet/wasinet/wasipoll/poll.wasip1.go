//go:build wasip1

package wasipoll

import (
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// poll_oneoff reports whether fd is ready for ev right now (*ready != 0). When it is not ready and
// timeoutns > 0 the host arms a watch tagged p that expires after timeoutns: the host later queues p
// exactly once, when fd becomes ready, the timeout expires, or fd is closed. timeoutns <= 0 only checks.
//
//go:wasmimport wasinet_v0 poll_oneoff
//go:noescape
func poll_oneoff(timeoutns int64, p Handle, fd int32, ev uint32, ready unsafe.Pointer) syscall.Errno

// poll_drain copies up to max queued handles into buf and returns how many it wrote.
//
//go:wasmimport wasinet_v0 poll_drain
//go:noescape
func poll_drain(buf unsafe.Pointer, max uint32) uint32

// waiter is what a goroutine parks on. Its address is the handle the host holds. The host guarantees an
// armed watch ends in exactly one queued handle, and Wait does not return while its watch is armed, so
// the waiter stays referenced by its frame until the host and the pump are done with the address.
type waiter struct {
	mu    sync.Mutex
	c     sync.Cond
	fired bool // guarded by mu
}

//go:noinline
func newWaiter() *waiter { // the returned pointer escapes: heap allocated, so never moved.
	w := new(waiter)
	w.c.L = &w.mu
	return w
}

var (
	pumponce sync.Once
	armed    atomic.Int64
	kick     = make(chan struct{}, 1)
)

// pump is the only goroutine that talks to the host about readiness. It parks on a channel while no
// waiter is armed (so an idle guest only wakes for its own timers) and ticks every 1ms while any is.
func pump() {
	// the host writes handles as 4 bytes each, a Handle is 8 in guest memory (GOARCH=wasm has 64 bit pointers).
	var buf [128]uint32

	for {
		if armed.Load() == 0 {
			<-kick
		}

		time.Sleep(time.Millisecond)

		for {
			n := poll_drain(unsafe.Pointer(&buf[0]), uint32(len(buf)))
			for _, h := range buf[:n] {
				w := (*waiter)(unsafe.Pointer(uintptr(h))) //nolint:govet // h is the address of a live heap waiter.
				w.mu.Lock()                                // the waiter holds this until it is inside Wait: no lost wake, and it cannot return before we unlock.
				w.fired = true
				w.c.Broadcast()
				w.mu.Unlock()
				armed.Add(-1)
			}

			if int(n) < len(buf) {
				break
			}
		}
	}
}

func ready(fd int, ev Event) (bool, error) {
	var r uint32
	if errno := poll_oneoff(0, 0, int32(fd), uint32(ev), unsafe.Pointer(&r)); errno != 0 {
		return false, errno
	}

	return r != 0, nil
}

// Wait parks the calling goroutine until fd is ready for ev, or timeout passes
// (os.ErrDeadlineExceeded). The timeout is required: zero or less returns nil only when fd is ready right
// now. A watch cannot be cancelled once the host holds it, so a single wait is at most Frequency: when only
// that elapsed Wait returns nil, which like readiness means the caller retries its syscall (and rereads any
// deadline it holds, one that moved while parked is noticed within Frequency).
func Wait(timeout time.Duration, fd int, ev Event) error {
	pumponce.Do(func() { go pump() })

	if timeout <= 0 {
		ok, err := ready(fd, ev)
		if err != nil {
			return err
		}
		if !ok {
			return os.ErrDeadlineExceeded
		}
		return nil
	}

	w := newWaiter()
	w.mu.Lock() // held from arming until Wait releases it, the pump cannot fire before we are parked.
	defer w.mu.Unlock()

	armed.Add(1)
	select {
	case kick <- struct{}{}:
	default:
	}

	slice := min(timeout, Frequency)
	start := time.Now()

	var r uint32
	if errno := poll_oneoff(int64(slice), Handle(unsafe.Pointer(w)), int32(fd), uint32(ev), unsafe.Pointer(&r)); errno != 0 {
		armed.Add(-1)
		return errno
	}

	if r != 0 { // nothing was armed.
		armed.Add(-1)
		return nil
	}

	for !w.fired {
		w.c.Wait()
	}

	// woken by readiness, or by the host's expiry of the slice: only the second needs a check.
	if time.Since(start) < slice {
		return nil
	}

	ok, err := ready(fd, ev)
	if err != nil {
		return err
	}
	if !ok && slice == timeout {
		return os.ErrDeadlineExceeded
	}

	return nil
}
