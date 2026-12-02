//go:build windows

package server

import (
	"os"
	"syscall"
)

const (
	processQueryLimitedInformation = 0x1000
	stillActiveExitCode            = 259
)

// IsProcessAlive reports whether the process with the given PID is currently running on Windows.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return true
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		// ACCESS_DENIED means the process exists under another privilege level
		if err == syscall.ERROR_ACCESS_DENIED {
			return true
		}
		return false
	}
	defer syscall.CloseHandle(h)

	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	return exitCode == stillActiveExitCode
}
