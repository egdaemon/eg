//go:build !wasip1 && darwin

package wasipoll

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// pipe opens a non-blocking, close on exec pipe. darwin lacks pipe2, so the flags are set once it is open,
// under the fork lock as os.Pipe does, so no child forked in between inherits it.
func pipe(p []int) (err error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	if err = unix.Pipe(p); err != nil {
		return err
	}

	unix.CloseOnExec(p[0])
	unix.CloseOnExec(p[1])

	if err = unix.SetNonblock(p[0], true); err != nil {
		unix.Close(p[0])
		unix.Close(p[1])
		return err
	}

	if err = unix.SetNonblock(p[1], true); err != nil {
		unix.Close(p[0])
		unix.Close(p[1])
		return err
	}

	return nil
}
