//go:build !wasip1 && linux

package wasipoll

import "golang.org/x/sys/unix"

// pipe opens a non-blocking, close on exec pipe.
func pipe(p []int) error {
	return unix.Pipe2(p, unix.O_NONBLOCK|unix.O_CLOEXEC)
}
