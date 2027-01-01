package mxc

import (
	"errors"
	"syscall"
)

// rootGone reports whether the root process has exited and been reaped.
func rootGone(pid uint32) bool {
	return errors.Is(syscall.Kill(int(pid), 0), syscall.ESRCH)
}
