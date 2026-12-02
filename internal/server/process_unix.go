//go:build !windows

package server

import (
	"os"
	"syscall"
)

// IsProcessAlive reports whether the process with the given PID is currently running on Unix.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return true
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
