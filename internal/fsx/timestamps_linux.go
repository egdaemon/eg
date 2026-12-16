//go:build linux

package fsx

import (
	"time"

	"github.com/egdaemon/eg/internal/debugx"
	"golang.org/x/sys/unix"
)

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

	return time.Unix(stx.Btime.Sec, int64(stx.Btime.Nsec))
}
