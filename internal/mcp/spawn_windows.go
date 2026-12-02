//go:build windows

package mcp

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

// configureDetachedProcess prevents the spawned background HexNote daemon
// from inheriting the MCP stdio pipes or flashing a console window on Windows.
func configureDetachedProcess(cmd *exec.Cmd) {
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}
