//go:build !darwin

package mxc

// rootGone is only needed for Seatbelt. Elsewhere a failed wait stays failed.
func rootGone(uint32) bool { return false }
