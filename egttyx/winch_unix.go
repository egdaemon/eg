//go:build unix

package egttyx

import (
	"os"
	"syscall"
)

func sigwinch() (os.Signal, bool) {
	return syscall.SIGWINCH, true
}
