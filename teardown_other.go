//go:build !darwin

package mxc

// Only Seatbelt needs the recovery. Elsewhere a failed wait stays failed.
const canRecover = false

func rootGone(uint32) bool { return false }
