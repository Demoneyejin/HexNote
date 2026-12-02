//go:build !windows

package mcp

import (
	"os/exec"
	"syscall"
)

// configureDetachedProcess prevents the spawned background HexNote daemon
// from inheriting the MCP stdio pipes or sharing the caller's session.
func configureDetachedProcess(cmd *exec.Cmd) {
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
}
