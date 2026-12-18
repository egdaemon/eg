// Package wasipoll lets a wasip1 guest wait for a host socket to become ready without spinning.
//
// The guest cannot use wasi's poll_oneoff for the sockets wasinet hands it: they are raw host fds the
// wasi fd table does not hold, and the Go runtime treats the error wasi reports for them as permanent.
// Instead the guest arms a watch with the host (Poller.Arm) and a single pump goroutine in the guest
// drains the handles of the watches that ended (Poller.Drain), waking the goroutines parked in Wait.
// The host never calls into the guest.
//
// A guest only idles if its embedder supplies a real wazero WithNanosleep, the default is a no-op.
package wasipoll

import "time"

// Frequency is the longest a single Wait parks. A watch cannot be cancelled once the host holds it, so
// Wait returns after Frequency even if the timeout is longer and the caller retries, rereading any deadline
// it holds. A caller without a deadline passes a few multiples of it.
const Frequency = 100 * time.Millisecond

// Event is the readiness a watch waits for.
type Event uint32

const (
	Read  Event = 1
	Write Event = 2
)

// Handle identifies a watch to the guest. The host treats it as an opaque number and queues it exactly
// once per armed watch.
type Handle uintptr
