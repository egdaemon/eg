//go:build linux

package fsx

import (
	"time"

	"github.com/egdaemon/eg/internal/debugx"
	"golang.org/x/sys/unix"
)

// birthtime is when path was created, zero when the filesystem doesn't record it.
func birthtime(path string) time.Time {
	var stx unix.Statx_t
	err := unix.Statx(
		unix.AT_FDCWD,
		path,
		unix.AT_STATX_SYNC_AS_STAT,
		unix.STATX_BTIME,
		&stx,
	)
	if err != nil {
		debugx.Println("failed to retrieve birth time", err)
		return time.Time{}
	}

	// without the bit the kernel leaves btime zeroed, which would read as 1970.
	if stx.Mask&unix.STATX_BTIME == 0 {
		return time.Time{}
	}

	return time.Unix(stx.Btime.Sec, int64(stx.Btime.Nsec))
}
