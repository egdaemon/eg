//go:build !linux

package fsx

import (
	"time"
)

func birthtime(path string) time.Time {
	// not implemented generally.
	return time.Time{}
}
