//go:build !wasip1

package wasipoll

import (
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Wait on a native build has no host poller to ask: it yields briefly and lets the caller retry its
// syscall, until the timeout passes.
func Wait(timeout time.Duration, fd int, ev Event) error {
	if timeout <= 0 {
		return os.ErrDeadlineExceeded
	}

	time.Sleep(time.Millisecond)
	return nil
}

// Poller is the host half. It owns every armed watch of one guest module. A watch ends exactly once,
// queued as its handle, when the fd is ready, the fd was closed, or the timeout expired. The goroutine
// that watches only runs while at least one watch is armed.
type Poller struct {
	mu      sync.Mutex
	watches []watch
	queued  []Handle
	closed  bool
	running bool
	wake    int // write end of the running goroutine's wake pipe.
}

type watch struct {
	fd       int
	events   int16
	h        Handle
	deadline time.Time
}

func New() *Poller {
	return &Poller{}
}

// Arm reports whether fd is ready for ev now, in which case nothing is armed. Otherwise, and only when
// timeout > 0, it arms a watch that queues h once. A timeout is required to arm: a watch the guest
// waits on must always end.
func (t *Poller) Arm(timeout time.Duration, fd int, ev Event, h Handle) (ready bool, err error) {
	var events int16 = unix.POLLIN
	if ev == Write {
		events = unix.POLLOUT
	}

	pfd := []unix.PollFd{{Fd: int32(fd), Events: events}}
	for {
		_, err = unix.Poll(pfd, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false, err
		}
		break
	}

	if pfd[0].Revents&unix.POLLNVAL != 0 {
		return false, unix.EBADF
	}

	if pfd[0].Revents != 0 {
		return true, nil
	}

	if timeout <= 0 {
		return false, nil
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	if t.closed {
		return false, net.ErrClosed
	}

	t.watches = append(t.watches, watch{fd: fd, events: events, h: h, deadline: time.Now().Add(timeout)})
	if t.running {
		unix.Write(t.wake, []byte{0})
		return false, nil
	}

	var pipe [2]int
	if err = unix.Pipe2(pipe[:], unix.O_NONBLOCK|unix.O_CLOEXEC); err != nil {
		t.watches = t.watches[:len(t.watches)-1]
		return false, err
	}

	t.running, t.wake = true, pipe[1]
	go t.run(pipe[0])
	return false, nil
}

// Drain removes and returns up to max queued handles.
func (t *Poller) Drain(max int) []Handle {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := min(max, len(t.queued))
	hs := append([]Handle(nil), t.queued[:n]...)
	t.queued = append(t.queued[:0], t.queued[n:]...)
	return hs
}

// Closed ends every watch on fd. Call it when the host closes fd, so waiters wake at once rather than at
// their timeout (a closed fd is also noticed by the watcher, but its number can be reused first).
func (t *Poller) Closed(fd int) {
	t.mu.Lock()
	defer t.mu.Unlock()

	keep := t.watches[:0]
	for _, w := range t.watches {
		if w.fd == fd {
			t.queued = append(t.queued, w.h)
			continue
		}
		keep = append(keep, w)
	}
	t.watches = keep
}

// Close ends every watch, so no waiter is stranded, and refuses further arming.
func (t *Poller) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.closed = true
	for _, w := range t.watches {
		t.queued = append(t.queued, w.h)
	}
	t.watches = nil
	if t.running {
		unix.Write(t.wake, []byte{0})
	}
}

func (t *Poller) run(rd int) {
	var scratch [64]byte
	for {
		t.mu.Lock()
		if len(t.watches) == 0 {
			unix.Close(rd)
			unix.Close(t.wake)
			t.running = false
			t.mu.Unlock()
			return
		}

		// Arm, Closed and Close change t.watches while unlocked, so what was polled is a copy.
		snap := append([]watch(nil), t.watches...)
		pfds := make([]unix.PollFd, 0, len(snap)+1)
		pfds = append(pfds, unix.PollFd{Fd: int32(rd), Events: unix.POLLIN})
		earliest := snap[0].deadline
		for _, w := range snap {
			pfds = append(pfds, unix.PollFd{Fd: int32(w.fd), Events: w.events})
			if w.deadline.Before(earliest) {
				earliest = w.deadline
			}
		}
		t.mu.Unlock()

		ms := max(int((time.Until(earliest)+time.Millisecond-1)/time.Millisecond), 0)

		failed := false
		if _, err := unix.Poll(pfds, ms); err != nil && err != unix.EINTR {
			failed = true // end every watch so no waiter is stranded.
		}

		unix.Read(rd, scratch[:])

		// closed fds report POLLNVAL, which also ends the watch.
		done := make(map[Handle]bool, len(snap))
		for i, w := range snap {
			done[w.h] = failed || pfds[i+1].Revents != 0
		}

		t.mu.Lock()
		now := time.Now()
		keep := t.watches[:0]
		for _, w := range t.watches {
			if done[w.h] || !now.Before(w.deadline) {
				t.queued = append(t.queued, w.h)
				continue
			}
			keep = append(keep, w)
		}
		t.watches = keep
		t.mu.Unlock()
	}
}
