package mxc

import (
	"errors"
	"syscall"
)

// canRecover is set where a failed wait can still turn out to be a timeout.
const canRecover = true

// rootGone reports whether the root process has exited and been reaped.
func rootGone(pid uint32) bool {
	return errors.Is(syscall.Kill(int(pid), 0), syscall.ESRCH)
}
