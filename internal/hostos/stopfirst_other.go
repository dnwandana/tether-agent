//go:build !linux

package hostos

// StopFirst does nothing, because only Linux has the score.
func StopFirst(pid int) {}
